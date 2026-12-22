// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func claudeArgs(t Turn) []string {
	args := []string{
		"-p", "--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--include-partial-messages",
		// A question with choices has no place to be answered; without this tool
		// the agent asks in its text, and a reply answers it.
		"--disallowedTools=AskUserQuestion",
	}
	switch t.Permissions {
	case model.AgentBypass:
		args = append(args, "--permission-mode", "bypassPermissions")
	case model.AgentDeny:
		args = append(args, "--permission-mode", "dontAsk")
	case model.AgentAsk:
		args = append(args, "--permission-mode", "manual", "--permission-prompt-tool", "stdio")
	default:
		args = append(args, "--permission-mode", "auto", "--permission-prompts", "none")
	}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "--effort", t.Effort)
	}
	if t.Session != "" {
		args = append(args, "--resume", t.Session)
	}
	return args
}

// claudeEvent is the part of a stream-json line RunWisp reads. Everything else,
// and every type not handled below, is ignored.
type claudeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	// ParentToolUseID is set on what a subagent does; its own tool call already
	// stands for all of it.
	ParentToolUseID *string `json:"parent_tool_use_id"`

	// stream_event
	Event struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		ContentBlock struct {
			Type string `json:"type"`
		} `json:"content_block"`
		Delta struct {
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	} `json:"event"`

	// assistant and user
	Error   string `json:"error"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	// result
	IsError bool     `json:"is_error"`
	Result  string   `json:"result"`
	Errors  []string `json:"errors"`

	// control_request and control_cancel_request
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype   string          `json:"subtype"`
		ToolName  string          `json:"tool_name"`
		ToolUseID string          `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
	} `json:"request"`
}

type claudeContent struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// claudeErrors maps the CLI's error names to the ones a person can act on.
var claudeErrors = map[string]model.ChatErrorCode{
	"authentication_failed": model.ChatSignedOut,
	"rate_limit":            model.ChatUsageLimit,
	"billing_error":         model.ChatUsageLimit,
}

// runClaude sends the message and reads events until the CLI exits. A result
// ends the turn, but the CLI may go on after one, when a command it left in the
// background finishes: the last result is the one that counts.
func runClaude(t Turn, stdin io.WriteCloser, stdout io.Reader, b *blocks) error {
	defer stdin.Close()
	err := send(stdin, map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": t.Message},
	})
	if err != nil {
		return err
	}

	done := make(chan struct{})
	defer close(done)
	lines := readLines(stdout, done)
	c := claudeTurn{blocks: b, asks: newAsks(t, b), asked: map[string]string{}, stdin: stdin, result: ErrEnded}
	for {
		// Counted from the CLI's last word, and only once its turn is over.
		var overdue <-chan time.Time
		if c.ended {
			overdue = time.After(lingerAfterTurn)
		}
		select {
		case line, ok := <-lines:
			if !ok {
				return c.result
			}
			if err := c.handle(line); err != nil {
				return err
			}
		case ans := <-t.Answers:
			if err := c.asks.answer(ans); err != nil {
				return err
			}
		case <-c.asks.overdue:
			return ErrNeedsInput
		case <-overdue:
			return c.result
		}
	}
}

// claudeTurn folds the CLI's events into blocks.
type claudeTurn struct {
	blocks *blocks
	asks   *asks
	// asked maps the CLI's request IDs to the blocks that wait on them.
	asked map[string]string
	stdin io.WriteCloser
	// closed: stdin is, so nothing can be answered any more.
	closed bool
	// session and message are the IDs last announced; message prefixes the IDs of
	// its content blocks, which are only numbered.
	session, message string
	errorName        string
	ended            bool
	result           error
}

func (c *claudeTurn) handle(line json.RawMessage) error {
	var ev claudeEvent
	if json.Unmarshal(line, &ev) != nil {
		return nil
	}
	if ev.ParentToolUseID != nil {
		if ev.Type == "user" {
			c.toolResults(ev) // of a call that had to be allowed first
		}
		return nil
	}
	switch ev.Type {
	case "control_request":
		return c.permission(ev)
	case "control_cancel_request":
		c.asks.withdrawn(c.asked[ev.RequestID])
	case "stream_event":
		c.ended = false
		c.stream(ev)
	case "assistant":
		c.ended = false
		c.errorName = ev.Error
		c.toolCalls(ev)
	case "user":
		c.toolResults(ev)
	case "result":
		c.ended = true
		if len(c.asks.waiting) == 0 {
			c.closed = true
			c.stdin.Close() // it exits once its background work is done
		}
		c.result = c.outcome(ev)
		// A chat that can't be resumed echoes the ID it was asked for.
		if ev.IsError && ev.Result == "" {
			return nil
		}
	}
	if ev.SessionID != "" && ev.SessionID != c.session {
		c.session = ev.SessionID
		c.blocks.sink.Session(ev.SessionID)
	}
	return nil
}

// permission puts a tool call to a person. A subagent's call has no block of its
// own yet, so the question becomes one.
func (c *claudeTurn) permission(ev claudeEvent) error {
	req := ev.Request
	if c.closed {
		return nil // with stdin closed, the CLI refuses the call itself
	}
	if req.Subtype != "can_use_tool" {
		// Nothing here answers it, and one left open would hang the turn.
		return send(c.stdin, map[string]any{
			"type":     "control_response",
			"response": map[string]any{"subtype": "error", "request_id": ev.RequestID, "error": "nobody is here to answer"},
		})
	}
	c.asked[ev.RequestID] = req.ToolUseID
	show := func(bl *model.ChatBlock) {
		bl.Tool, bl.Input, bl.Output = req.ToolName, describeCall(req.ToolName, req.Input), claudeEdit(req.Input)
	}
	return c.asks.ask(req.ToolUseID, callID(req.ToolName, req.Input), show, func(allow bool) error {
		decision := map[string]any{"behavior": "deny", "message": "The user doesn't allow this. Go on without it if you can."}
		if allow {
			decision = map[string]any{"behavior": "allow", "updatedInput": req.Input}
		}
		return send(c.stdin, map[string]any{
			"type":     "control_response",
			"response": map[string]any{"subtype": "success", "request_id": ev.RequestID, "response": decision},
		})
	})
}

func (c *claudeTurn) stream(ev claudeEvent) {
	e := ev.Event
	id := fmt.Sprintf("%s-%d", c.message, e.Index)
	switch e.Type {
	case "message_start":
		c.message = e.Message.ID
	case "content_block_start":
		switch e.ContentBlock.Type {
		case "text":
			c.blocks.update(id, model.ChatText, func(*model.ChatBlock) {})
		case "thinking":
			c.blocks.update(id, model.ChatThinking, func(*model.ChatBlock) {})
		}
	case "content_block_delta":
		if text := e.Delta.Text + e.Delta.Thinking; text != "" {
			if open, ok := c.blocks.open[id]; ok {
				c.blocks.update(id, open.Kind, func(bl *model.ChatBlock) { bl.Text += text })
			}
		}
	case "content_block_stop":
		if open, ok := c.blocks.open[id]; ok {
			c.blocks.update(id, open.Kind, func(bl *model.ChatBlock) { bl.Status = model.ChatDone })
		}
	}
}

// toolCalls opens a block per tool the message calls. Its text was streamed
// already; a message with an error only repeats what the result says.
func (c *claudeTurn) toolCalls(ev claudeEvent) {
	for _, part := range claudeParts(ev.Message.Content) {
		if part.Type != "tool_use" {
			continue
		}
		c.blocks.update(part.ID, model.ChatTool, func(bl *model.ChatBlock) {
			bl.Tool = part.Name
			bl.Input = describeInput(part.Input)
			bl.Output = claudeEdit(part.Input)
		})
	}
}

func (c *claudeTurn) toolResults(ev claudeEvent) {
	for _, part := range claudeParts(ev.Message.Content) {
		if part.Type != "tool_result" {
			continue
		}
		if _, ok := c.blocks.open[part.ToolUseID]; !ok {
			continue
		}
		c.blocks.update(part.ToolUseID, model.ChatTool, func(bl *model.ChatBlock) {
			bl.Status = model.ChatDone
			if part.IsError {
				bl.Status = model.ChatFailed
			}
			// An edit's block already shows what changed, which beats "file updated".
			if bl.Output == "" || part.IsError {
				bl.Output = partsText(part.Content)
			}
		})
	}
}

func (c *claudeTurn) outcome(ev claudeEvent) error {
	if !ev.IsError {
		return nil
	}
	msg := ev.Result
	if msg == "" {
		msg = strings.Join(ev.Errors, "\n")
	}
	if msg == "" {
		msg = "Claude Code ended the turn with an error"
	}
	code := claudeErrors[c.errorName]
	if strings.HasPrefix(msg, "No conversation found") {
		code = model.ChatExpired
	}
	return &Error{Code: code, Message: msg}
}

// claudeParts is a message's content as a list; a plain string has no parts
// RunWisp shows.
func claudeParts(raw json.RawMessage) []claudeContent {
	var parts []claudeContent
	_ = json.Unmarshal(raw, &parts)
	return parts
}

// claudeEdit shows what an edit or a new file changes, as diff lines. Empty for
// every other tool.
func claudeEdit(input json.RawMessage) string {
	var edit struct {
		FilePath  string  `json:"file_path"`
		OldString string  `json:"old_string"`
		NewString *string `json:"new_string"`
		Content   *string `json:"content"`
	}
	if json.Unmarshal(input, &edit) != nil || edit.FilePath == "" {
		return ""
	}
	switch {
	case edit.NewString != nil:
		return diffLines("-", edit.OldString) + diffLines("+", *edit.NewString)
	case edit.Content != nil:
		return diffLines("+", *edit.Content)
	default:
		return ""
	}
}

func diffLines(sign, text string) string {
	if text == "" {
		return ""
	}
	var out strings.Builder
	for line := range strings.Lines(text) {
		out.WriteString(sign + strings.TrimSuffix(line, "\n") + "\n")
	}
	return out.String()
}
