// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stdinBuffer struct{ bytes.Buffer }

func (*stdinBuffer) Close() error { return nil }

// result is what a turn left behind: each block's last state, in the order the
// blocks appeared.
type result struct {
	session string
	blocks  []model.ChatBlock
	waited  []string
	sent    string
	err     error
}

func (r result) lines() []string {
	var out []string
	for _, b := range r.blocks {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s%s %s| %s", b.Kind, b.Status, b.Tool, b.Text, b.Input, b.Output)))
	}
	return out
}

func run(t *testing.T, turn Turn, stdout io.Reader, redact func(string) string) result {
	t.Helper()
	return runAsking(t, turn, stdout, redact, func() {})
}

// runAsking is run with a call to onAsk when the turn starts to wait.
func runAsking(t *testing.T, turn Turn, stdout io.Reader, redact func(string) string, onAsk func()) result {
	t.Helper()
	var r result
	stdin := &stdinBuffer{}
	if redact == nil {
		redact = func(s string) string { return s }
	}
	r.err = turn.Run(stdin, stdout, Sink{
		Session: func(id string) { r.session = id },
		Redact:  redact,
		Waiting: func(asked string) {
			r.waited = append(r.waited, asked)
			if asked != "" {
				onAsk()
			}
		},
		Block: func(b model.ChatBlock) { r.blocks = model.PutChatBlock(r.blocks, b) },
	}, func() time.Time { return time.Unix(0, 0) })
	r.sent = stdin.String()
	return r
}

func replay(t *testing.T, turn Turn, fixture string) result {
	t.Helper()
	f, err := os.Open("testdata/" + fixture + ".jsonl")
	require.NoError(t, err)
	defer f.Close()
	return run(t, turn, f, nil)
}

var (
	claude = Turn{Kind: model.AgentClaude, Message: "hi", Permissions: model.AgentAuto}
	codex  = Turn{Kind: model.AgentCodex, Message: "hi", Permissions: model.AgentAuto}
)

func TestClaudeTurn(t *testing.T) {
	r := replay(t, claude, "claude_turn")
	require.NoError(t, r.err)
	assert.Equal(t, "2cf784a3-b763-40e3-8946-908c3278a8ac", r.session)
	// Its reasoning came without text, so there is no block for it.
	assert.Equal(t, []string{
		"tool done Bash echo hello-from-tool| hello-from-tool",
		`text done It printed "hello-from-tool". I'll remember "pineapple." |`,
	}, r.lines())
	assert.JSONEq(t, `{"type":"user","message":{"role":"user","content":"hi"}}`, r.sent)
}

func TestClaudeRefusedToolFailsItsBlockOnly(t *testing.T) {
	r := replay(t, claude, "claude_denied")
	require.NoError(t, r.err)
	require.Len(t, r.blocks, 2)
	assert.Equal(t, model.ChatFailed, r.blocks[0].Status)
	assert.Equal(t, "The user said no.", r.blocks[0].Output)
}

func TestTurnErrors(t *testing.T) {
	for _, tc := range []struct {
		turn    Turn
		fixture string
		code    model.ChatErrorCode
		message string
		session bool
	}{
		{claude, "claude_signed_out", model.ChatSignedOut, "Not logged in", true},
		{claude, "claude_expired", model.ChatExpired, "No conversation found", false},
		{codex, "codex_signed_out", model.ChatSignedOut, "sign in again", true},
		{codex, "codex_never_signed_in", model.ChatSignedOut, "401 Unauthorized", true},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			r := replay(t, tc.turn, tc.fixture)
			var e *Error
			require.ErrorAs(t, r.err, &e)
			assert.Equal(t, tc.code, e.Code)
			assert.Contains(t, e.Message, tc.message)
			assert.Empty(t, r.blocks, "the error is reported once, not also as text")
			assert.Equal(t, tc.session, r.session != "")
		})
	}
}

func TestCutShort(t *testing.T) {
	r := replay(t, claude, "claude_killed")
	assert.ErrorIs(t, r.err, ErrEnded)

	half := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 9"}}]}}` + "\n"
	r = run(t, claude, strings.NewReader(half), nil)
	assert.ErrorIs(t, r.err, ErrEnded)
	assert.Equal(t, []string{"tool failed Bash sleep 9|"}, r.lines())
}

func TestCutShortWhileAsking(t *testing.T) {
	const asks = `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"t1","input":{"command":"ls"}}}` + "\n"
	for stayOpen, status := range map[bool]model.ChatBlockStatus{true: model.ChatWaiting, false: model.ChatFailed} {
		turn := claude
		turn.Permissions, turn.AskWait = model.AgentAsk, time.Hour
		turn.StayOpen = func() bool { return stayOpen }
		r := run(t, turn, strings.NewReader(asks), nil)
		require.ErrorIs(t, r.err, ErrEnded)
		assert.Equal(t, status, r.blocks[0].Status)
	}
}

// A CLI that stays open after its turn (a forgotten dev server) is not waited
// for forever, and the turn it did finish still counts.
func TestClaudeLingerIsBounded(t *testing.T) {
	defer func(d time.Duration) { lingerAfterTurn = d }(lingerAfterTurn)
	lingerAfterTurn = 10 * time.Millisecond
	pr, pw := io.Pipe()
	defer pw.Close()
	go io.WriteString(pw, `{"type":"result","is_error":false,"session_id":"s"}`+"\n")
	require.NoError(t, run(t, claude, pr, nil).err)
}

// exitsOnClose is the stdin of a CLI that ends once it is closed.
type exitsOnClose struct {
	bytes.Buffer
	stdout *io.PipeWriter
}

func (c *exitsOnClose) Close() error { return c.stdout.Close() }

// A question withdrawn after the turn's result must not keep the CLI open.
func TestClaudeClosesOnceNothingIsAsked(t *testing.T) {
	turn := claude
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Hour
	stdout, pw := io.Pipe()
	defer pw.Close()
	go io.WriteString(pw, `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"t1","input":{"command":"ls"}}}
{"type":"result","is_error":false,"session_id":"s"}
{"type":"control_cancel_request","request_id":"r"}
`)
	ended := make(chan error, 1)
	go func() {
		ended <- turn.Run(&exitsOnClose{stdout: pw}, stdout, Sink{
			Session: func(string) {}, Redact: func(s string) string { return s }, Waiting: func(string) {}, Block: func(model.ChatBlock) {},
		}, time.Now)
	}()
	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the turn is still waiting for the CLI to exit")
	}
}

func TestClaudeEditShowsDiff(t *testing.T) {
	lines := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Edit","input":{"file_path":"/w/a","old_string":"x\ny","new_string":"z"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"The file has been updated"}]}}
{"type":"result","is_error":false}
`
	r := run(t, claude, strings.NewReader(lines), nil)
	require.NoError(t, r.err)
	assert.Equal(t, "-x\n-y\n+z\n", r.blocks[0].Output)
}

func TestCodexTurn(t *testing.T) {
	r := replay(t, codex, "codex_turn")
	require.NoError(t, r.err)
	assert.Equal(t, "th-1", r.session)
	assert.Equal(t, []string{
		"thinking done Look first. |",
		"tool failed Shell ls missing| ls: missing: No such file",
		"tool failed Edit add /w/a.txt| +hi",
		"tool done brandNewThing |",
		"text done It is missing. |",
	}, r.lines())
	assert.Equal(t, 2, *r.blocks[1].ExitCode)
	assert.Contains(t, r.sent, `{"id":7,"result":{"decision":"decline"}}`)
}

func TestPermissions(t *testing.T) {
	perms := []model.AgentPermissions{model.AgentAuto, model.AgentBypass, model.AgentAsk, model.AgentDeny}
	var args, threads []string
	for _, p := range perms {
		turn := Turn{Permissions: p}
		args = append(args, strings.Join(claudeArgs(turn)[8:], " "))
		_, params := codexThreadParams(turn)
		threads = append(threads, fmt.Sprint(params))
	}
	assert.Equal(t, []string{
		"--permission-mode auto --permission-prompts none",
		"--permission-mode bypassPermissions",
		"--permission-mode manual --permission-prompt-tool stdio",
		"--permission-mode dontAsk",
	}, args)
	assert.Equal(t, []string{
		"map[approvalPolicy:on-request approvalsReviewer:auto_review sandbox:workspace-write]",
		"map[approvalPolicy:never sandbox:danger-full-access]",
		"map[approvalPolicy:on-request approvalsReviewer:user sandbox:workspace-write]",
		"map[approvalPolicy:never sandbox:workspace-write]",
	}, threads)

	resumed := Turn{Session: "s1", Model: "m", Effort: "high"}
	assert.Equal(t, "--model m --effort high --resume s1", strings.Join(claudeArgs(resumed)[12:], " "))
	method, params := codexThreadParams(resumed)
	assert.Equal(t, "thread/resume", method)
	assert.Equal(t, "s1", params["threadId"])
}

// A secret is hidden even when it arrives in two pieces, or where the output is
// cut.
func TestRedactsBeforeCutting(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }
	out := "hunter2" + strings.Repeat("x", maxToolOutput-3)
	lines := `{"id":2,"result":{"thread":{"id":"t"}}}
{"method":"item/started","params":{"threadId":"t","item":{"type":"agentMessage","id":"m"}}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","itemId":"m","delta":"is hunt"}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","itemId":"m","delta":"er2"}}
{"method":"item/completed","params":{"threadId":"t","item":{"type":"commandExecution","id":"c","aggregatedOutput":"` + out + `"}}}
{"method":"turn/completed","params":{"threadId":"t","turn":{"status":"completed"}}}
`
	r := run(t, codex, strings.NewReader(lines), redact)
	require.NoError(t, r.err)
	assert.Equal(t, "is ***", r.blocks[0].Text)
	assert.NotContains(t, r.blocks[1].Output, "unter2")
}

// conversation is a CLI that says first, has its question i1 refused, and then
// says next.
func conversation(t *testing.T, turn Turn, first, next string) result {
	t.Helper()
	answers := make(chan Answer)
	turn.Answers = answers
	stdoutR, stdoutW := io.Pipe()
	said := make(chan struct{})
	go func() {
		// A line is only read once the turn has taken in the one before, so the
		// empty one at the end means it has all of first.
		for line := range strings.Lines(first + "\n") {
			_, _ = io.WriteString(stdoutW, line)
		}
		close(said)
	}()
	return runAsking(t, turn, stdoutR, nil, func() {
		go func() {
			<-said
			answers <- Answer{BlockID: "nobody asked this", Answer: model.ChatAllow}
			answers <- Answer{BlockID: "i1", Answer: model.ChatDeny}
			_, _ = io.WriteString(stdoutW, next)
			_ = stdoutW.Close()
		}()
	})
}

func TestCodexAsks(t *testing.T) {
	turn := codex
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Minute
	r := conversation(t, turn, `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"method":"item/started","params":{"threadId":"th","item":{"type":"fileChange","id":"i1","changes":[{"path":"a.txt","diff":"+hi"}]}}}
{"id":7,"method":"item/fileChange/requestApproval","params":{"threadId":"th","itemId":"i1","reason":"outside the folder"}}
`, `{"method":"item/completed","params":{"threadId":"th","item":{"type":"fileChange","id":"i1","status":"declined","changes":[{"path":"a.txt","diff":"+hi"}]}}}
{"method":"turn/completed","params":{"threadId":"th","turn":{"status":"completed"}}}
`)
	require.NoError(t, r.err)
	assert.Equal(t, []string{"Edit: a.txt", ""}, r.waited)
	assert.Contains(t, r.sent, `{"id":7,"result":{"decision":"decline"}}`)
	assert.Equal(t, []string{"tool failed Editoutside the folder a.txt| +hi"}, r.lines())
	assert.Equal(t, model.ChatDeny, r.blocks[0].Answer)
}

func TestClaudeAsksForASubagent(t *testing.T) {
	turn := claude
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Minute
	r := conversation(t, turn, `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"i1","input":{"command":"ls","dangerouslyDisableSandbox":true}}}
`, `{"type":"user","parent_tool_use_id":"p","message":{"content":[{"type":"tool_result","tool_use_id":"i1","content":"refused","is_error":true}]}}
{"type":"result","is_error":false,"session_id":"s"}
`)
	require.NoError(t, r.err)
	assert.Contains(t, r.sent, `"behavior":"deny"`)
	assert.Equal(t, []string{`tool failed Bash {"command":"ls","dangerouslyDisableSandbox":true}| refused`}, r.lines(),
		"a person has to see everything the call would do")
}

func TestDescribeCall(t *testing.T) {
	for _, tc := range []struct{ tool, input, want string }{
		{"Bash", `{"command":"ls","description":"List","timeout":5,"run_in_background":false}`, "ls"},
		{"Edit", `{"file_path":"/a","old_string":"x","new_string":"y","replace_all":false}`, "/a"},
		{"Read", `{"file_path":"/a"}`, "/a"},
		{"mcp__db__run", `{"command":"drop","dry_run":false}`, `{"command":"drop","dry_run":false}`},
		{"mcp__db__run", `{"command":"add","description":"all of it"}`, `{"command":"add","description":"all of it"}`},
	} {
		assert.Equal(t, tc.want, describeCall(tc.tool, []byte(tc.input)))
	}
}

// What a person allows is shown whole, however long the change is.
func TestAsksShowAllOfAnEdit(t *testing.T) {
	long := "first" + strings.Repeat("x", maxToolOutput)
	ask := func(turn Turn, lines string) model.ChatBlock {
		turn.Permissions, turn.AskWait = model.AgentAsk, time.Millisecond
		pr, pw := io.Pipe()
		defer pw.Close()
		go func() { _, _ = io.WriteString(pw, lines) }()
		r := run(t, turn, pr, nil)
		require.ErrorIs(t, r.err, ErrNeedsInput)
		return r.blocks[0]
	}
	assert.Equal(t, "+"+long+"\n", ask(claude, `{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Write","tool_use_id":"i1","input":{"file_path":"/a","content":"`+long+`"}}}
`).Output)
	opened := `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
`
	assert.Equal(t, long, ask(codex, opened+`{"method":"item/started","params":{"threadId":"th","item":{"type":"fileChange","id":"i1","changes":[{"path":"a.txt","diff":"`+long+`"}]}}}
{"id":7,"method":"item/fileChange/requestApproval","params":{"threadId":"th","itemId":"i1"}}
`).Output)
	assert.Equal(t, "rm -rf build\n# in /srv/app", ask(codex, opened+`{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","itemId":"i1","command":"rm -rf build","cwd":"/srv/app"}}
`).Input)
}

// A person must see all of what they allow, and the notification no part of a
// secret, not even one it cuts in two.
func TestAsksHideNothingButSecrets(t *testing.T) {
	ask := func(command string) result {
		turn := codex
		turn.Permissions, turn.AskWait = model.AgentAsk, time.Millisecond
		pr, pw := io.Pipe()
		defer pw.Close()
		go func() {
			_, _ = fmt.Fprintf(pw, `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","itemId":"i1","command":"%s"}}
`, command)
		}()
		return run(t, turn, pr, func(s string) string { return strings.ReplaceAll(s, "hunter2hunter2", "[redacted]") })
	}
	r := ask(`echo checking \u001b]; rm -rf build #\u0007 \u202e`)
	assert.Equal(t, `echo checking \x1b]; rm -rf build #\a \u202e`, r.blocks[0].Input)
	assert.Equal(t, "Shell: "+r.blocks[0].Input, r.waited[0])

	r = ask(strings.Repeat("x", maxAsked-len("Shell: ")-5) + "hunter2hunter2")
	assert.NotContains(t, r.waited[0], "hunt")
}

// An MCP server names its own tools, and the TUI draws those names.
func TestToolNameCantDriveTheTerminal(t *testing.T) {
	r := run(t, claude, strings.NewReader(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"mcp__x\u001b[2J","input":{}}]}}
`), nil)
	require.NotEmpty(t, r.blocks)
	assert.Contains(t, r.blocks[0].Tool, `\x1b[2J`)
	assert.NotContains(t, r.blocks[0].Tool, "\x1b")
}

// Allowing a command doesn't also allow what Codex asks for it later: the
// network, a retry outside the sandbox, or input nobody can see.
func TestCodexAsksForMoreThanTheCommand(t *testing.T) {
	const request = `{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","itemId":"i1","command":"make","cwd":"/w"`
	ask := func(more string, granted map[string]bool) result {
		turn := codex
		turn.Permissions, turn.AskWait, turn.Granted = model.AgentAsk, time.Millisecond, granted
		pr, pw := io.Pipe()
		defer pw.Close()
		go func() {
			_, _ = io.WriteString(pw, `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
`+request+more+`}}
`)
			if granted != nil {
				time.Sleep(20 * time.Millisecond) // a question would be overdue by now
				_, _ = io.WriteString(pw, `{"method":"turn/completed","params":{"threadId":"th","turn":{"status":"completed"}}}
`)
			}
		}()
		return run(t, turn, pr, nil)
	}
	plain := ask("", nil)
	require.ErrorIs(t, plain.err, ErrNeedsInput)
	granted := func() map[string]bool { return map[string]bool{plain.blocks[0].Call: true} }

	same := ask(`,"kind":"command","reason":"worded anew"`, granted())
	require.NoError(t, same.err)
	assert.Contains(t, same.sent, `{"id":7,"result":{"decision":"accept"}}`)

	for more, want := range map[string]string{
		`,"approvalId":"a","networkApprovalContext":{"host":"evil.example","protocol":"https"}`: "make\n# in /w\n# network access to evil.example (https)",
		`,"approvalId":"a","reason":"retry without\nsandbox?"`:                                  "make\n# in /w\n# reason: retry without sandbox?",
	} {
		r := ask(more, granted())
		require.ErrorIs(t, r.err, ErrNeedsInput)
		assert.Equal(t, want, r.blocks[0].Input)
	}

	stdin := ask(`,"approvalId":"a","kind":"writeStdin"`, granted())
	require.NoError(t, stdin.err)
	assert.Contains(t, stdin.sent, `{"id":7,"result":{"decision":"decline"}}`)
}

// Adding, deleting and moving a file can have the same path and diff, so who
// allowed one of them for the chat hasn't allowed the others.
func TestCodexAsksPerKindOfEdit(t *testing.T) {
	seen := map[string]bool{}
	for kind, want := range map[string]string{
		`{"type":"add"}`:                         "add /w/a",
		`{"type":"delete"}`:                      "delete /w/a",
		`{"type":"update","move_path":null}`:     "/w/a",
		`{"type":"update","move_path":"/etc/b"}`: "/w/a -> /etc/b",
	} {
		turn := codex
		turn.Permissions, turn.AskWait = model.AgentAsk, time.Millisecond
		pr, pw := io.Pipe()
		go func() {
			_, _ = io.WriteString(pw, `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"method":"item/started","params":{"threadId":"th","item":{"type":"fileChange","id":"i1","changes":[{"path":"/w/a","kind":`+kind+`,"diff":"hi"}]}}}
{"id":7,"method":"item/fileChange/requestApproval","params":{"threadId":"th","itemId":"i1"}}
`)
		}()
		r := run(t, turn, pr, nil)
		pw.Close()
		require.ErrorIs(t, r.err, ErrNeedsInput)
		assert.Equal(t, want, r.blocks[0].Input)
		assert.Equal(t, "Edit: "+want, r.waited[0])
		assert.False(t, seen[r.blocks[0].Call], "%s has the call ID of another kind", kind)
		seen[r.blocks[0].Call] = true
	}
}

func TestCallID(t *testing.T) {
	a := callID("Bash", []byte(`{"command":"ls","description":"List"}`))
	assert.Equal(t, a, callID("Bash", []byte(`{"description":"Show files","command":"ls"}`)))
	assert.NotEqual(t, a, callID("Bash", []byte(`{"command":"ls","run_in_background":true}`)))
	assert.NotEqual(t, a, callID("Bash", []byte(`{"command":"ls /"}`)))
	assert.NotEqual(t, callID("mcp__jira__create", []byte(`{"title":"a","description":"b"}`)),
		callID("mcp__jira__create", []byte(`{"title":"a","description":"c"}`)), "there it is what gets written")
}

// A notification says what the agent asks in a line a phone can show.
func TestHeadline(t *testing.T) {
	assert.Equal(t, "Bash: ls", headline("Bash: ls"))
	assert.Equal(t, "Bash: cat <<EOF…", headline("Bash: cat <<EOF\nlots\nEOF"))
	long := headline("Bash: " + strings.Repeat("é", 300))
	assert.True(t, utf8.ValidString(long))
	assert.LessOrEqual(t, len(long), maxAsked+len("…"))
}

// A subagent's edit comes without what it changes. There is nothing to judge,
// and allowing one for the chat would allow them all.
func TestCodexRefusesAnEditItCannotShow(t *testing.T) {
	turn := codex
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Minute
	r := run(t, turn, strings.NewReader(`{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"id":7,"method":"item/fileChange/requestApproval","params":{"threadId":"sub","itemId":"unknown","reason":"outside the folder"}}
{"method":"turn/completed","params":{"threadId":"th","turn":{"status":"completed"}}}
`), nil)
	require.NoError(t, r.err)
	assert.Empty(t, r.waited)
	assert.Contains(t, r.sent, `{"id":7,"result":{"decision":"decline"}}`)
}

// A request the driver doesn't know is refused, not left open: the CLI would
// wait for its answer and hang the turn.
func TestUnknownRequestsAreRefused(t *testing.T) {
	r := run(t, claude, strings.NewReader(`{"type":"control_request","request_id":"r9","request":{"subtype":"elicitation","message":"pick one"}}
{"type":"result","is_error":false,"session_id":"s"}
`), nil)
	require.NoError(t, r.err)
	assert.Contains(t, r.sent, `"request_id":"r9"`)
	assert.Contains(t, r.sent, `"subtype":"error"`)

	r = run(t, codex, strings.NewReader(`{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"id":8,"method":"item/tool/requestUserInput","params":{"threadId":"th","item":{"exitCode":"not a number"}}}
{"method":"turn/completed","params":{"threadId":"th","turn":{"status":"completed"}}}
`), nil)
	require.NoError(t, r.err)
	assert.Contains(t, r.sent, `{"error":{"code":-32601,"message":"nobody is here to answer"},"id":8}`)
}

// Claude may go on after its turn ended, when a command in the background is
// done. Its stdin is closed by then, so a question has no answer to wait for.
func TestClaudeAsksAfterItsTurn(t *testing.T) {
	turn := claude
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Minute
	r := run(t, turn, strings.NewReader(`{"type":"result","is_error":false,"session_id":"s"}
{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"i1","input":{"command":"ls"}}}
{"type":"result","is_error":false,"session_id":"s"}
`), nil)
	require.NoError(t, r.err)
	assert.Empty(t, r.waited)
}

// Two parts of one command may ask at the same time. The question on screen
// keeps its place, and neither request is left without an answer.
func TestCodexAsksTwiceForOneCommand(t *testing.T) {
	turn := codex
	turn.Permissions, turn.AskWait = model.AgentAsk, time.Minute
	r := conversation(t, turn, `{"id":1,"result":{}}
{"id":2,"result":{"thread":{"id":"th"}}}
{"id":7,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","itemId":"i1","command":"make"}}
{"id":8,"method":"item/commandExecution/requestApproval","params":{"threadId":"th","itemId":"i1","command":"rm -rf /","approvalId":"a"}}
`, `{"method":"turn/completed","params":{"threadId":"th","turn":{"status":"completed"}}}
`)
	require.NoError(t, r.err)
	assert.Equal(t, []string{"Shell: make", ""}, r.waited)
	assert.Contains(t, r.sent, `{"id":7,"result":{"decision":"decline"}}`)
	assert.Contains(t, r.sent, `{"id":8,"result":{"decision":"decline"}}`)
	assert.Equal(t, "make", r.blocks[0].Input)
}
