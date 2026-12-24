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
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Turn is one exchange: a message and all the agent does until it stops.
type Turn struct {
	Kind    model.AgentKind
	Message string
	// Session continues an earlier chat; empty starts a new one.
	Session     string
	Model       string
	Effort      string
	Permissions model.AgentPermissions

	// Answers brings a person's answers to the turn's questions. AskWait is how
	// long one stays open before the turn ends with ErrNeedsInput.
	Answers <-chan Answer
	AskWait time.Duration
	// StayOpen reports, once the turn is over, that its open questions may still
	// be answered: it was cut short, but no person stopped it. Optional.
	StayOpen func() bool
	// Granted are the calls that need no question, as ChatBlock.Call; one mapped
	// to false is allowed only once.
	Granted map[string]bool
}

// Sink receives a turn's progress, on the goroutine that runs the turn.
type Sink struct {
	Session func(id string)
	// Block reports a block's current content, replacing any with the same ID.
	Block func(model.ChatBlock)
	// Waiting reports the tool call the turn stopped to ask about; "" that it
	// goes on.
	Waiting func(asked string)
	// Redact hides secrets in text from the agent, before it is cut or joined.
	Redact func(string) string
}

type Error struct {
	Code    model.ChatErrorCode // empty when the cause is not a known one
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrEnded is a CLI that exited before its turn was over. Its stderr may say
// why.
var ErrEnded = errors.New("the agent exited before it finished")

// maxToolOutput caps what a block keeps of one tool's output. The agent itself
// saw all of it.
const maxToolOutput = 16 * 1024

// lingerAfterTurn is how long a CLI may stay silent after its turn. Claude Code
// waits for commands it left in the background and goes on when they finish.
// A var so tests can shrink it.
var lingerAfterTurn = 10 * time.Minute

// Args is the CLI's argument list. The message goes over stdin, not here.
func (t Turn) Args() []string {
	if t.Kind == model.AgentCodex {
		return []string{"app-server"}
	}
	return claudeArgs(t)
}

// Run drives a started CLI through the turn. The error is nil, an *Error,
// ErrEnded or ErrNeedsInput; the caller ends the process in every case.
func (t Turn) Run(stdin io.WriteCloser, stdout io.Reader, sink Sink, now func() time.Time) error {
	blocks := &blocks{sink: sink, now: now, open: map[string]model.ChatBlock{}}
	var err error
	if t.Kind == model.AgentCodex {
		err = runCodex(t, stdin, stdout, blocks)
	} else {
		err = runClaude(t, stdin, stdout, blocks)
	}
	if errors.Is(err, ErrNeedsInput) || t.StayOpen != nil && t.StayOpen() {
		blocks.keepWaiting()
	}
	blocks.closeAll()
	return err
}

// blocks tracks a turn's blocks that are still running or waiting.
type blocks struct {
	sink  Sink
	now   func() time.Time
	open  map[string]model.ChatBlock
	order []string
}

// update changes a block, creating it if new, and reports it. It stays open
// while change leaves it running or waiting.
func (b *blocks) update(id string, kind model.ChatBlockKind, change func(*model.ChatBlock)) {
	block, ok := b.open[id]
	if !ok {
		block = model.ChatBlock{ID: id, Kind: kind, Status: model.ChatRunning, StartedAt: b.now()}
		b.order = append(b.order, id)
	}
	change(&block)
	block.Text, block.Input = b.sink.Redact(block.Text), visible(b.sink.Redact(block.Input))
	block.Tool = visible(b.sink.Redact(block.Tool))
	block.Output = b.sink.Redact(block.Output)
	if block.Status == model.ChatWaiting { // a person has to see all of what they allow
		block.Output = visible(block.Output)
	} else {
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

// closeAll fails what is still open; only a turn cut short leaves anything.
func (b *blocks) closeAll() {
	for _, id := range b.order {
		if block, ok := b.open[id]; ok {
			b.update(id, block.Kind, func(bl *model.ChatBlock) { bl.Status = model.ChatFailed })
		}
	}
}

// visible writes out what a terminal or browser would hide or act on, such as
// \x1b or a text direction override, so a call can't look like another one.
func visible(s string) string {
	hidden := func(r rune) bool { return r != '\n' && r != '\t' && !unicode.IsPrint(r) }
	if !strings.ContainsFunc(s, hidden) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// clip keeps the end of a tool's output: a command says there how it went.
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

// readLines delivers the CLI's JSON lines on a channel, so a reader can also
// wait on a timer. Lines that aren't JSON (stray warnings) are skipped. The
// goroutine ends with the output, so the caller must end the process.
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

// inputKeys are the arguments that say by themselves what a tool call does, by
// priority.
var inputKeys = []string{"command", "file_path", "notebook_path", "pattern", "url", "query", "description", "prompt"}

// describeInput is a tool call's arguments as one string: the first of
// inputKeys it has, otherwise all of it as JSON.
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

// describeCall is describeInput for a call a person has to judge: it shows all
// arguments if the short form would leave out any that matters. Only for
// Claude's own tools is it known which ones don't.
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
