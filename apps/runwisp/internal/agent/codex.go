// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

// codexMessage is one JSON-RPC line from `codex app-server`: a response (ID, no
// Method), a request to us (both) or a notification (Method only).
type codexMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params codexParams     `json:"params"`
	Result struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type codexParams struct {
	ThreadID string     `json:"threadId"`
	ItemID   string     `json:"itemId"`
	Delta    string     `json:"delta"`
	Item     *codexItem `json:"item"`

	// approval requests
	Command    string `json:"command"`
	Cwd        string `json:"cwd"`
	Reason     string `json:"reason"`
	Kind       string `json:"kind"`
	ApprovalID string `json:"approvalId"` // set when it asks for more than to start the command
	GrantRoot  string `json:"grantRoot"`
	Network    *struct {
		Host     string `json:"host"`
		Protocol string `json:"protocol"`
	} `json:"networkApprovalContext"`

	Turn struct {
		Status string `json:"status"`
		Error  *struct {
			Message string          `json:"message"`
			Info    json.RawMessage `json:"codexErrorInfo"`
		} `json:"error"`
	} `json:"turn"`
}

func (p codexParams) itemID() string {
	if p.Item != nil {
		return p.Item.ID
	}
	return p.ItemID
}

// codexItem is the union of the item types shown in full. Any other type
// becomes a step with only its name.
type codexItem struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Status string `json:"status"`

	Text    string   `json:"text"`    // agentMessage, plan
	Summary []string `json:"summary"` // reasoning

	// commandExecution
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregatedOutput"`
	ExitCode         *int   `json:"exitCode"`
	CommandActions   []struct {
		Command string `json:"command"`
	} `json:"commandActions"`

	// fileChange
	Changes []codexChange `json:"changes"`

	// mcpToolCall
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    *struct {
		Content json.RawMessage `json:"content"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`

	Query string `json:"query"` // webSearch
}

// codexChange is one file of a fileChange. Kind matters to whoever allows it:
// adding and deleting a file have the same diff, its whole content.
type codexChange struct {
	Path string `json:"path"`
	Kind struct {
		Type     string `json:"type"`
		MovePath string `json:"move_path"`
	} `json:"kind"`
	Diff string `json:"diff"`
}

func (c codexChange) describe() string {
	what := c.Path
	if c.Kind.Type == "add" || c.Kind.Type == "delete" {
		what = c.Kind.Type + " " + what
	}
	if c.Kind.MovePath != "" {
		what += " -> " + c.Kind.MovePath
	}
	return what
}

func (item codexItem) call() string {
	if item.Type == "fileChange" && len(item.Changes) > 0 {
		changes, _ := json.Marshal(item.Changes)
		return string(changes)
	}
	return item.Command
}

var codexErrors = map[string]model.ChatErrorCode{
	"unauthorized":                   model.ChatSignedOut,
	"usageLimitExceeded":             model.ChatUsageLimit,
	"rateLimitExceeded":              model.ChatUsageLimit,
	"sessionBudgetExceeded":          model.ChatUsageLimit,
	"apiKeySpendLimitExceeded":       model.ChatUsageLimit,
	"projectSpendLimitExceeded":      model.ChatUsageLimit,
	"organizationSpendLimitExceeded": model.ChatUsageLimit,
}

// One turn's request IDs, answered in this order.
const (
	codexInitialize = "1"
	codexThread     = "2"
	codexTurn       = "3"
)

func codexRequest(id, method string, params any) map[string]any {
	return map[string]any{"id": json.RawMessage(id), "method": method, "params": params}
}

func codexThreadParams(t Turn) (method string, params map[string]any) {
	params = map[string]any{"approvalPolicy": "never", "sandbox": "workspace-write"}
	switch t.Permissions {
	case model.AgentBypass:
		params["sandbox"] = "danger-full-access"
	case model.AgentDeny:
	case model.AgentAsk:
		params["approvalPolicy"] = "on-request"
		params["approvalsReviewer"] = "user"
	default:
		params["approvalPolicy"] = "on-request"
		params["approvalsReviewer"] = "auto_review"
	}
	if t.Model != "" {
		params["model"] = t.Model
	}
	if t.Session == "" {
		return "thread/start", params
	}
	params["threadId"] = t.Session
	params["excludeTurns"] = true
	return "thread/resume", params
}

// runCodex runs the turn. Closing stdin afterwards ends the server.
func runCodex(t Turn, stdin io.WriteCloser, stdout io.Reader, b *blocks) error {
	defer stdin.Close()
	err := send(stdin, codexRequest(codexInitialize, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "runwisp", "title": "RunWisp", "version": version.Version},
	}))
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	lines := readLines(stdout, done)
	c := codexSession{turn: t, blocks: b, asks: newAsks(t, b), stdin: stdin, calls: map[string]string{}}
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return ErrEnded
			}
			if completed, err := c.handle(line); completed || err != nil {
				return err
			}
		case ans := <-t.Answers:
			if err := c.asks.answer(ans); err != nil {
				return err
			}
		case <-c.asks.overdue:
			return ErrNeedsInput
		}
	}
}

type codexSession struct {
	turn   Turn
	blocks *blocks
	asks   *asks
	stdin  io.Writer
	thread string // "" until the server has opened it
	// calls is what each announced item would do, by item ID. Unlike the block's
	// copy it is not cut.
	calls map[string]string
}

// handle takes one line in. completed means it ended the turn, with err when it
// didn't end well.
func (c *codexSession) handle(line json.RawMessage) (completed bool, err error) {
	var msg codexMessage
	if json.Unmarshal(line, &msg) != nil {
		// A request whose params aren't what we read still needs its answer.
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(line, &req) == nil && req.ID != nil && req.Method != "" {
			return false, refuseCodex(c.stdin, req.ID)
		}
		return false, nil
	}
	switch {
	case msg.Method != "" && msg.ID != nil:
		return false, c.approval(msg)
	case msg.Method != "":
		if _, asked := c.blocks.open[msg.Params.itemID()]; msg.Params.ThreadID != c.thread && !asked {
			return false, nil // a subagent's thread, or one the server reports on its own
		}
		if msg.Method == "turn/completed" && msg.Params.ThreadID == c.thread {
			return true, codexOutcome(msg)
		}
		if item := msg.Params.Item; item != nil {
			c.calls[item.ID] = item.call()
		}
		c.blocks.codexNotification(msg)
		return false, nil
	case msg.Error != nil:
		return false, codexRequestError(msg)
	case string(msg.ID) == codexInitialize:
		return false, c.openThread()
	case string(msg.ID) == codexThread:
		return false, c.startTurn(msg.Result.Thread.ID)
	}
	return false, nil
}

func (c *codexSession) openThread() error {
	if err := send(c.stdin, map[string]any{"method": "initialized"}); err != nil {
		return err
	}
	method, params := codexThreadParams(c.turn)
	return send(c.stdin, codexRequest(codexThread, method, params))
}

func (c *codexSession) startTurn(thread string) error {
	c.thread = thread
	c.blocks.sink.Session(thread)
	params := map[string]any{
		"threadId": thread,
		"input":    []any{map[string]any{"type": "text", "text": c.turn.Message, "text_elements": []any{}}},
	}
	if c.turn.Effort != "" {
		params["effort"] = c.turn.Effort
	}
	return send(c.stdin, codexRequest(codexTurn, "turn/start", params))
}

// scope says where a call would run and what extra access it would get, as
// comment lines below it.
func (p codexParams) scope() string {
	var s string
	if p.Cwd != "" {
		s += "\n# in " + p.Cwd
	}
	if p.Network != nil {
		s += "\n# network access to " + p.Network.Host + " (" + p.Network.Protocol + ")"
	}
	if p.GrantRoot != "" {
		s += "\n# and any other edit in " + p.GrantRoot
	}
	return s
}

// approval puts a command or an edit to a person. Every other request is
// refused, since an open one would hang the turn. So are a subagent's edit and
// input for a running command: the request doesn't say what is changed or typed.
func (c *codexSession) approval(msg codexMessage) error {
	p := msg.Params
	respond := func(allow bool) error {
		decision := "decline"
		if allow {
			decision = "accept"
		}
		return send(c.stdin, map[string]any{"id": msg.ID, "result": map[string]any{"decision": decision}})
	}
	tool := ""
	switch msg.Method {
	case "item/commandExecution/requestApproval":
		tool = "Shell"
	case "item/fileChange/requestApproval":
		tool = "Edit"
	default:
		return refuseCodex(c.stdin, msg.ID)
	}
	what := cmp.Or(p.Command, c.calls[p.ItemID])
	if what == "" || p.Kind == "writeStdin" {
		return respond(false)
	}
	input := cmp.Or(p.Command, c.blocks.open[p.ItemID].Input) + p.scope()
	// The reason isn't part of the call: Codex words it differently each time.
	call := callID(tool, json.RawMessage(what+"\x00"+p.scope()+"\x00"+strconv.FormatBool(p.ApprovalID != "")))
	if tool == "Shell" && p.Reason != "" {
		input += "\n# reason: " + strings.Join(strings.Fields(p.Reason), " ")
	}
	return c.asks.ask(p.ItemID, call, func(bl *model.ChatBlock) {
		edit := codexItem{Type: "fileChange"}
		if tool == "Edit" && json.Unmarshal([]byte(what), &edit.Changes) == nil {
			edit.show(bl) // whole: the block so far may be cut
		}
		bl.Tool, bl.Input, bl.Text = tool, input, p.Reason
	}, respond)
}

// refuseCodex answers a request nothing here can; left open it hangs the turn.
func refuseCodex(stdin io.Writer, id json.RawMessage) error {
	return send(stdin, map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "nobody is here to answer"}})
}

func codexRequestError(msg codexMessage) error {
	e := &Error{Message: msg.Error.Message}
	if strings.HasPrefix(e.Message, "no rollout found") {
		e.Code = model.ChatExpired
	}
	return e
}

func codexOutcome(msg codexMessage) error {
	turn := msg.Params.Turn
	if turn.Status == "completed" {
		return nil
	}
	if turn.Error == nil {
		return &Error{Message: "Codex ended the turn: " + turn.Status}
	}
	return &Error{Code: codexErrorCode(turn.Error.Info), Message: turn.Error.Message}
}

// codexErrorCode reads a cause: a name, or an object such as
// {"httpConnectionFailed": {"httpStatusCode": 401}}, which is what a Codex that
// was never signed in reports.
func codexErrorCode(info json.RawMessage) model.ChatErrorCode {
	var name string
	if json.Unmarshal(info, &name) == nil {
		return codexErrors[name]
	}
	var causes map[string]struct {
		Status int `json:"httpStatusCode"`
	}
	_ = json.Unmarshal(info, &causes)
	for _, cause := range causes {
		if cause.Status == http.StatusUnauthorized {
			return model.ChatSignedOut
		}
	}
	return ""
}

func (b *blocks) codexNotification(msg codexMessage) {
	p := msg.Params
	add := func(change func(*model.ChatBlock)) {
		if open, ok := b.open[p.ItemID]; ok {
			b.update(p.ItemID, open.Kind, change)
		}
	}
	switch msg.Method {
	case "item/started", "item/completed":
		if p.Item != nil {
			b.codexItem(*p.Item, msg.Method == "item/completed")
		}
	case "item/agentMessage/delta", "item/reasoning/summaryTextDelta":
		add(func(bl *model.ChatBlock) { bl.Text += p.Delta })
	case "item/reasoning/summaryPartAdded":
		add(func(bl *model.ChatBlock) {
			if bl.Text != "" {
				bl.Text += "\n\n"
			}
		})
	case "item/commandExecution/outputDelta":
		add(func(bl *model.ChatBlock) { bl.Output += p.Delta })
	}
}

func (b *blocks) codexItem(item codexItem, completed bool) {
	kind := model.ChatTool
	switch item.Type {
	case "userMessage", "hookPrompt":
		return
	case "agentMessage", "plan":
		kind = model.ChatText
	case "reasoning":
		kind = model.ChatThinking
	}
	b.update(item.ID, kind, func(bl *model.ChatBlock) {
		if completed {
			bl.Status = model.ChatDone
			if item.Status == "failed" || item.Status == "declined" {
				bl.Status = model.ChatFailed
			}
		}
		item.show(bl)
	})
}

func (item codexItem) show(bl *model.ChatBlock) {
	switch item.Type {
	case "agentMessage", "plan":
		bl.Text = item.Text
	case "reasoning":
		bl.Text = strings.Join(item.Summary, "\n\n")
	case "commandExecution":
		bl.Tool, bl.Input, bl.ExitCode = "Shell", item.Command, item.ExitCode
		if len(item.CommandActions) == 1 {
			bl.Input = item.CommandActions[0].Command // without the `sh -lc` around it
		}
		if item.AggregatedOutput != "" {
			bl.Output = item.AggregatedOutput
		}
	case "fileChange":
		var paths, diffs []string
		for _, c := range item.Changes {
			paths, diffs = append(paths, c.describe()), append(diffs, c.Diff)
		}
		bl.Tool, bl.Input, bl.Output = "Edit", strings.Join(paths, ", "), strings.Join(diffs, "\n")
	case "mcpToolCall":
		bl.Tool, bl.Input = item.Server+"."+item.Tool, describeInput(item.Arguments)
		switch {
		case item.Error != nil:
			bl.Output = item.Error.Message
		case item.Result != nil:
			bl.Output = partsText(item.Result.Content)
		}
	case "webSearch":
		bl.Tool, bl.Input = "WebSearch", item.Query
	default:
		bl.Tool, bl.Input = item.Type, item.Tool
	}
}
