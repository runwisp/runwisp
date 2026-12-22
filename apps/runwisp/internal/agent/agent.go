// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package agent speaks the protocols of the Claude Code and Codex CLIs. It
// turns one exchange with an agent into chat blocks; starting and stopping the
// CLI's process is the executor's job. It never touches the CLI's login: the
// CLI uses the one its own user signed in with.
package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Turn is one exchange: a message to the agent and everything it does until it
// stops on its own.
type Turn struct {
	Kind    model.AgentKind
	Message string
	// Session continues an earlier chat; empty starts a new one.
	Session     string
	Model       string
	Effort      string
	Permissions model.AgentPermissions

	// Answers brings a person's answers to the turn's questions, and AskWait is
	// how long one stays open before the turn ends with ErrNeedsInput.
	Answers <-chan Answer
	AskWait time.Duration
	// Granted are the calls that need no question, as ChatBlock.Call; one mapped
	// to false is allowed only once.
	Granted map[string]bool
}

// Sink receives a turn's progress. All funcs are called from the goroutine
// that runs the turn.
type Sink struct {
	// Session reports the CLI's ID for the chat, once it is known.
	Session func(id string)
	// Block reports a block's current content, replacing any earlier one with
	// the same ID.
	Block func(model.ChatBlock)
	// Waiting reports that the turn stopped to ask a person about a tool call,
	// and with "" that it goes on.
	Waiting func(asked string)
	// Redact hides secrets in text from the agent, before it is cut or joined.
	Redact func(string) string
}

// Error is a turn the agent could not finish.
type Error struct {
	Code    model.ChatErrorCode // empty when the cause is not a known one
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrEnded reports a CLI that exited before its turn was over. The reason, if
// it gave one, is on its stderr.
var ErrEnded = errors.New("the agent exited before it finished")

// maxToolOutput caps what a block keeps of one tool's output. The agent saw all
// of it; the block is for a person to check what happened.
const maxToolOutput = 16 * 1024

// lingerAfterTurn is how long a CLI may stay open without a word after its turn
// is over. Claude Code waits for commands it left in the background and goes
// on when they finish, so it gets some time, but not forever.
//
// A var so tests can shrink it.
var lingerAfterTurn = 10 * time.Minute

// Args is the CLI's argument list for the turn. The message is not in it: it
// goes over stdin.
func (t Turn) Args() []string {
	if t.Kind == model.AgentCodex {
		return []string{"app-server"}
	}
	return claudeArgs(t)
}

// Run drives a started CLI through the turn. It returns nil once the agent has
// finished, an *Error when it could not, ErrEnded when the CLI went away, and
// ErrNeedsInput when it asked something and got no answer.
// The caller ends the process afterwards, whatever Run returned.
func (t Turn) Run(stdin io.WriteCloser, stdout io.Reader, sink Sink, now func() time.Time) error {
	blocks := &blocks{sink: sink, now: now, open: map[string]model.ChatBlock{}}
	var err error
	if t.Kind == model.AgentCodex {
		err = runCodex(t, stdin, stdout, blocks)
	} else {
		err = runClaude(t, stdin, stdout, blocks)
	}
	if errors.Is(err, ErrNeedsInput) {
		blocks.keepWaiting()
	}
	blocks.closeAll()
	return err
}

// blocks tracks the blocks of a turn that are still running.
type blocks struct {
	sink  Sink
	now   func() time.Time
	open  map[string]model.ChatBlock
	order []string
}

// update applies change to the block with this ID, creating it first if it is
// new, and reports it. A block that change left running or waiting stays open.
func (b *blocks) update(id string, kind model.ChatBlockKind, change func(*model.ChatBlock)) {
	block, ok := b.open[id]
	if !ok {
		block = model.ChatBlock{ID: id, Kind: kind, Status: model.ChatRunning, StartedAt: b.now()}
		b.order = append(b.order, id)
	}
	change(&block)
	block.Text, block.Input = b.sink.Redact(block.Text), b.sink.Redact(block.Input)
	block.Output = b.sink.Redact(block.Output)
	if block.Status != model.ChatWaiting { // a person has to see all of what they allow
		block.Output = clip(block.Output)
	}
	if block.Status == model.ChatRunning || block.Status == model.ChatWaiting {
		b.open[id] = block
	} else {
		block.EndedAt = new(b.now())
		delete(b.open, id)
	}
	if block.Kind != model.ChatTool && strings.TrimSpace(block.Text) == "" {
		return // an agent that keeps its reasoning to itself still announces it
	}
	b.sink.Block(block)
}

// keepWaiting leaves the unanswered questions as they are, for a late answer.
func (b *blocks) keepWaiting() {
	maps.DeleteFunc(b.open, func(_ string, bl model.ChatBlock) bool { return bl.Status == model.ChatWaiting })
}

// closeAll ends what the turn left running, which only happens when it was cut
// short.
func (b *blocks) closeAll() {
	for _, id := range b.order {
		if block, ok := b.open[id]; ok {
			b.update(id, block.Kind, func(bl *model.ChatBlock) { bl.Status = model.ChatFailed })
		}
	}
}

// clip cuts a tool's output to maxToolOutput, keeping its end: that is where a
// command says how it went.
func clip(s string) string {
	if len(s) <= maxToolOutput {
		return s
	}
	cut := len(s) - maxToolOutput
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return "[earlier output cut]\n" + s[cut:]
}

// readLines delivers the CLI's JSON lines on a channel that closes when its
// output ends, so a reader can also wait on a timer. A line that isn't JSON (a
// warning printed to the wrong stream) is skipped. The goroutine ends with the
// output, which the caller brings about by ending the process.
func readLines(r io.Reader, done <-chan struct{}) <-chan json.RawMessage {
	out := make(chan json.RawMessage)
	go func() {
		defer close(out)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadBytes('\n')
			if json.Valid(line) {
				select {
				case out <- line:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

// send writes one JSON line to the CLI.
func send(w io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("%w: %w", ErrEnded, err)
	}
	return nil
}

// inputKeys are the arguments that say by themselves what a tool call does, in
// the order they are looked for.
var inputKeys = []string{"command", "file_path", "notebook_path", "pattern", "url", "query", "description", "prompt"}

// describeInput is a tool call's arguments as one readable string: the command,
// file or query when it has one, otherwise all of it as JSON.
func describeInput(raw json.RawMessage) string {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) == nil {
		for _, key := range inputKeys {
			var s string
			if json.Unmarshal(args[key], &s) == nil && s != "" {
				return s
			}
		}
		if len(args) == 0 {
			return ""
		}
	}
	return string(raw)
}

// describeCall is describeInput for a call a person has to judge: an argument
// the short form would leave out means all of them are shown. Only of Claude's
// own tools is it known which ones don't matter: a limit, a remark, a switch
// that is off. An edit's changes are shown next to it.
func describeCall(tool string, raw json.RawMessage) string {
	var args map[string]any
	if json.Unmarshal(raw, &args) != nil {
		return string(raw)
	}
	var shown []string
	switch {
	case tool == "Bash":
		shown = []string{"command", "timeout", "description"}
	case (tool == "Edit" || tool == "Write") && claudeEdit(raw) != "":
		shown = []string{"file_path", "old_string", "new_string", "content"}
	case len(args) > 1:
		return string(raw)
	}
	for key, value := range args {
		if shown != nil && value != false && !slices.Contains(shown, key) {
			return string(raw)
		}
	}
	return describeInput(raw)
}

// partsText is the text of a tool result, which is a string or a list of parts.
func partsText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var texts []string
	for _, p := range parts {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		} else {
			texts = append(texts, "["+p.Type+"]")
		}
	}
	return strings.Join(texts, "\n")
}
