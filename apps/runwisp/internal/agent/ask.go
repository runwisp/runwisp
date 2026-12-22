// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// ErrNeedsInput reports a turn that stopped because nobody answered what the
// agent asked. Its session can be continued with the answer.
var ErrNeedsInput = errors.New("nobody answered the agent's question")

// Answer is a person's answer to the waiting block with this ID.
type Answer struct {
	BlockID string
	Answer  model.ChatAnswer
}

// asks holds the calls of a turn that wait for a person.
type asks struct {
	blocks *blocks
	wait   time.Duration
	// allowed is whether the task lets the agent ask. Otherwise none is expected,
	// and waiting on one would hang the turn, so it is refused.
	allowed bool
	// granted are the calls that need no question, by callID. One mapped to
	// false is allowed only once.
	granted map[string]bool
	// waiting tells the CLI the answer, by the ID of the waiting block.
	waiting map[string]func(allow bool) error
	// overdue fires when a question waited too long; nil while none is open.
	overdue <-chan time.Time
}

func newAsks(t Turn, b *blocks) *asks {
	granted := t.Granted
	if granted == nil {
		granted = map[string]bool{}
	}
	return &asks{blocks: b, wait: t.AskWait, allowed: t.Permissions == model.AgentAsk, granted: granted, waiting: map[string]func(bool) error{}}
}

// ask puts the call of an open tool block to a person, unless the answer is
// clear. call says exactly what would run.
func (a *asks) ask(blockID, call string, show func(*model.ChatBlock), respond func(allow bool) error) error {
	if !a.allowed {
		return respond(false)
	}
	if inChat, ok := a.granted[call]; ok {
		if !inChat {
			delete(a.granted, call)
		}
		return respond(true)
	}
	if _, open := a.waiting[blockID]; open {
		return respond(false) // a block shows one question; replacing it would leave the first unanswered
	}
	a.waiting[blockID] = respond
	var asked string
	a.blocks.update(blockID, model.ChatTool, func(bl *model.ChatBlock) {
		show(bl)
		bl.Status, bl.Call = model.ChatWaiting, call
		asked = headline(bl.Tool + ": " + bl.Input)
	})
	if len(a.waiting) == 1 {
		a.overdue = time.After(a.wait)
		a.blocks.sink.Waiting(asked)
	}
	return nil
}

// answer passes a person's answer on. One for a question that isn't open any
// more is ignored.
func (a *asks) answer(ans Answer) error {
	respond, ok := a.waiting[ans.BlockID]
	if !ok {
		return nil
	}
	a.drop(ans.BlockID)
	a.blocks.update(ans.BlockID, model.ChatTool, func(bl *model.ChatBlock) {
		bl.Status, bl.Answer = model.ChatRunning, ans.Answer
		if ans.Answer == model.ChatAllowInChat {
			a.granted[bl.Call] = true
		}
	})
	return respond(ans.Answer != model.ChatDeny)
}

// withdrawn closes a question the CLI no longer asks.
func (a *asks) withdrawn(blockID string) {
	if _, ok := a.waiting[blockID]; ok {
		a.drop(blockID)
		a.blocks.update(blockID, model.ChatTool, func(bl *model.ChatBlock) { bl.Status = model.ChatFailed })
	}
}

func (a *asks) drop(blockID string) {
	delete(a.waiting, blockID)
	a.overdue = nil
	if len(a.waiting) > 0 {
		a.overdue = time.After(a.wait) // a person is here
	} else {
		a.blocks.sink.Waiting("")
	}
}

// maxAsked caps what a notification says the agent asks: the tightest channel,
// Pushover, has 1024 characters for the whole message. The chat shows the call
// in full.
const maxAsked = 200

// headline is the first line of a call, cut to maxAsked.
func headline(s string) string {
	s, _, more := strings.Cut(s, "\n")
	if len(s) > maxAsked {
		s = strings.ToValidUTF8(s[:maxAsked], "")
		more = true
	}
	if more {
		s = strings.TrimSpace(s) + "…"
	}
	return s
}

// callID identifies a tool call by what it does. What Claude remarks about a
// command is left out, since it words that differently each time; in any other
// tool a description may be what the call is about.
func callID(tool string, input json.RawMessage) string {
	var args map[string]any
	if json.Unmarshal(input, &args) == nil {
		if tool == "Bash" {
			delete(args, "description")
		}
		input, _ = json.Marshal(args) // sorts the keys
	}
	sum := sha256.Sum256(append([]byte(tool+"\x00"), input...))
	return hex.EncodeToString(sum[:])
}
