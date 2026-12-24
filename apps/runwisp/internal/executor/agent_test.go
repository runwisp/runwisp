// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAnswer is a fake claude that saves what it was sent and how it was
// called, then answers in two pieces.
const fakeAnswer = `
read -r line; printf '%s' "$line" > "$OUT/message"; echo "$@" > "$OUT/args"
echo '{"type":"system","subtype":"init","session_id":"sess-1"}'
echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m"}},"session_id":"sess-1"}'
echo '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}'
echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"text":"The disk "}}}'
echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"text":"is full."}}}'
echo '{"type":"stream_event","event":{"type":"content_block_stop","index":0}}'
echo '{"type":"result","is_error":false,"session_id":"sess-1"}'
`

type agentFixture struct {
	t        *testing.T
	exec     *RoutingExecutor
	out      string
	logDir   string
	run      *model.Run
	sessions []string
	asked    []string
	hooks    AgentHooks
}

// newAgentFixture puts a fake claude with this script on the task's PATH.
func newAgentFixture(t *testing.T, task *model.Task, script string) *agentFixture {
	t.Helper()
	f := &agentFixture{t: t, out: t.TempDir(), logDir: t.TempDir()}
	if script != "" {
		require.NoError(t, os.WriteFile(filepath.Join(f.out, "claude"), []byte("#!/bin/sh\n"+script), 0o755))
	}
	task.Name = "t"
	if task.Agent == nil {
		task.Agent = &model.AgentSpec{Kind: model.AgentClaude, Prompt: "why?", When: model.AgentAlways}
	}
	if task.Run == "" {
		task.ExecutionDef = &model.AgentExecution{}
	}
	task.Env = map[string]string{"PATH": f.out + ":/usr/bin:/bin", "HOME": f.out, "OUT": f.out}
	f.exec = New(Options{LogDir: f.logDir, EventBus: events.NewEventBus()})
	f.hooks = AgentHooks{
		Session: func(_, session string) { f.sessions = append(f.sessions, session) },
		Waiting: func(_, asked string) { f.asked = append(f.asked, asked) },

		ShuttingDown: func() bool { return false },
	}
	f.exec.SetAgentHooks(f.hooks)
	f.run = &model.Run{ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseRunning, CreatedAt: time.Now()}
	return f
}

func (f *agentFixture) execute(task *model.Task) *ExecuteResult {
	return f.exec.Execute(context.Background(), task, f.run)
}

func (f *agentFixture) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.out, name))
	return string(b)
}

func (f *agentFixture) logPath() string {
	return logutil.ResolveRunLogPath(f.logDir, "t", f.run.ID, f.run.CreatedAt)
}

func (f *agentFixture) log() string {
	lines, _, _, err := logutil.ReadLineRange(f.logPath(), 0, 1000)
	require.NoError(f.t, err)
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.Text + "\n")
	}
	return b.String()
}

func TestAgentOnly(t *testing.T) {
	task := &model.Task{
		Parameters: []model.TaskParam{{Kind: model.ParamEnv, Key: "PR"}},
		Agent:      &model.AgentSpec{Kind: model.AgentClaude, Prompt: "review ${PR}"},
	}
	f := newAgentFixture(t, task, fakeAnswer)
	f.run.Params = map[string]string{"PR": "12; rm -rf /"}
	result := f.execute(task)

	assert.Equal(t, model.ReasonSuccess, result.EndReason())
	assert.Equal(t, 0, result.ExitCode)
	assert.Contains(t, f.read("message"), `"content":"review 12; rm -rf /"`)
	assert.NotContains(t, f.read("args"), "rm -rf", "the prompt stays off the command line")
	assert.Equal(t, []string{"", "sess-1"}, f.sessions)
	assert.Equal(t, "> review 12; rm -rf /\nThe disk is full.\n", f.log())

	blocks := logutil.ReadChat(f.logPath())
	require.Len(t, blocks, 2)
	assert.Equal(t, "The disk is full.", blocks[1].Text)
	assert.Equal(t, model.ChatDone, blocks[1].Status)
	_, live := f.exec.LiveChat(f.run.ID)
	assert.False(t, live)
}

func TestAgentExplainsFailedCommand(t *testing.T) {
	task := &model.Task{
		Run:     `echo "locked by $TOKEN"; exit 3`,
		Secrets: map[string]string{"TOKEN": "hunter2"},
		Agent:   &model.AgentSpec{Kind: model.AgentClaude, Prompt: "why?", When: model.AgentOnFailure},
	}
	f := newAgentFixture(t, task, fakeAnswer)
	result := f.execute(task)

	assert.Equal(t, model.ReasonFailed, result.EndReason(), "an explanation doesn't fix the backup")
	assert.Equal(t, 3, result.ExitCode)
	msg := f.read("message")
	assert.Contains(t, msg, "Exit code: 3")
	assert.Contains(t, msg, "locked by [redacted]")
	assert.NotContains(t, msg, "hunter2")
	blocks := logutil.ReadChat(f.logPath())
	require.Len(t, blocks, 3)
	assert.Equal(t, model.ChatCommand, blocks[0].Kind)
	assert.Equal(t, 3, *blocks[0].ExitCode)
	assert.Equal(t, "why?", blocks[1].Text)
	assert.Contains(t, blocks[1].Input, "Exit code: 3")
}

// The default data dir is relative to the daemon's folder, not the task's.
func TestAgentIsGivenAnAbsoluteLogPath(t *testing.T) {
	task := &model.Task{Run: "seq 1 20000"}
	f := newAgentFixture(t, task, fakeAnswer)
	t.Chdir(f.logDir)
	f.exec.logDir = "."
	f.execute(task)
	assert.Contains(t, f.read("message"), "all of it is in "+f.logPath())
}

func TestAgentStartsOnlyWhenAsked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  string
		when    model.AgentWhen
		retries int
		reason  model.EndReason
		started bool
	}{
		{"validator passed", "exit 0", model.AgentOnSuccess, 0, model.ReasonSuccess, true},
		{"validator said no", "exit 1", model.AgentOnSuccess, 0, model.ReasonFailed, false},
		{"healthy", "exit 0", model.AgentOnFailure, 0, model.ReasonSuccess, false},
		{"will be retried", "exit 1", model.AgentOnFailure, 1, model.ReasonFailed, false},
		{"timed out", "sleep 5", model.AgentAlways, 0, model.ReasonTimeout, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &model.Task{
				Run: tc.script, RetryAttempts: tc.retries,
				Agent: &model.AgentSpec{Kind: model.AgentClaude, Prompt: "why?", When: tc.when},
			}
			if tc.reason == model.ReasonTimeout {
				task.Timeout = new(100 * time.Millisecond)
			}
			f := newAgentFixture(t, task, fakeAnswer)
			assert.Equal(t, tc.reason, f.execute(task).EndReason())
			assert.Equal(t, tc.started, f.read("message") != "")
			assert.Equal(t, tc.started, len(f.sessions) > 0)
		})
	}
}

func TestAgentFailureFailsTheRun(t *testing.T) {
	signedOut := `read -r line
echo '{"type":"assistant","error":"authentication_failed","message":{"content":[]}}'
echo '{"type":"result","is_error":true,"result":"Not logged in"}'; exit 1`
	for _, tc := range []struct {
		name, script, says string
		code               model.ChatErrorCode
	}{
		{"signed out", signedOut, "Not logged in", model.ChatSignedOut},
		{"not installed", "", "not found", model.ChatNotInstalled},
		{"bad option", "echo \"error: unknown option '--x'\" >&2; exit 1", "unknown option '--x'", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &model.Task{Run: "true"}
			f := newAgentFixture(t, task, tc.script)
			assert.Equal(t, model.ReasonAgentFailed, f.execute(task).EndReason())
			blocks := logutil.ReadChat(f.logPath())
			last := blocks[len(blocks)-1]
			assert.Equal(t, model.ChatError, last.Kind)
			assert.Equal(t, tc.code, last.Code)
			assert.Contains(t, last.Text, tc.says)
			assert.Contains(t, f.log(), "claude failed: ")
		})
	}
}

func TestReplyResumesWithoutTheCommand(t *testing.T) {
	task := &model.Task{Run: `touch "$OUT/command-ran"`}
	f := newAgentFixture(t, task, fakeAnswer)
	f.run.ChatID, f.run.Message, f.run.AgentSession = new("first"), new("is it safe?"), new("sess-0")
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
	assert.NoFileExists(t, filepath.Join(f.out, "command-ran"))
	assert.Contains(t, f.read("message"), `"content":"is it safe?"`)
	assert.Contains(t, f.read("args"), "--resume sess-0")
}

// Only the TOML may start a Claude Code command: "/config" would write to the
// operator's own settings.
func TestRequestTextIsNoAgentCommand(t *testing.T) {
	for _, tc := range []struct {
		name, prompt, reply, value, sent string
	}{
		{name: "reply", reply: " /config verbose=true", sent: "My message:  /config verbose=true"},
		{name: "byte order mark", reply: "\ufeff /model opus", sent: "My message: \ufeff /model opus"},
		{name: "param", prompt: "${ASK}", value: "/model opus", sent: "My message: /model opus"},
		{name: "skill in the TOML", prompt: "/review ${ASK}", value: "main", sent: "/review main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &model.Task{Agent: &model.AgentSpec{Kind: model.AgentClaude, Prompt: tc.prompt, When: model.AgentAlways}}
			f := newAgentFixture(t, task, fakeAnswer)
			if tc.reply != "" {
				f.run.ChatID, f.run.Message, f.run.AgentSession = new("first"), &tc.reply, new("sess-0")
			} else {
				task.Parameters = []model.TaskParam{{Kind: model.ParamEnv, Key: "ASK"}}
				f.run.Params = map[string]string{"ASK": tc.value}
			}
			assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
			assert.Contains(t, f.read("message"), `"content":"`+tc.sent+`"`)
		})
	}
}

// An MCP server or dev server the CLI leaves behind must not stay in memory.
func TestAgentLeavesNothingRunning(t *testing.T) {
	task := &model.Task{}
	f := newAgentFixture(t, task, `sleep 300 >/dev/null 2>&1 & echo $! > "$OUT/pid"`+fakeAnswer)
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
	pid, err := strconv.Atoi(strings.TrimSpace(f.read("pid")))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 5*time.Second, 10*time.Millisecond)
}

func TestAgentTimesOutAndStops(t *testing.T) {
	hang := `read -r line; echo '{"type":"system","subtype":"init","session_id":"s"}'; exec sleep 300`
	task := &model.Task{Timeout: new(200 * time.Millisecond)}
	f := newAgentFixture(t, task, hang)
	assert.Equal(t, model.ReasonTimeout, f.execute(task).EndReason())

	f = newAgentFixture(t, &model.Task{}, hang)
	ctx, cancel := context.WithCancel(context.Background())
	f.hooks.Session = func(_, session string) {
		if session != "" {
			cancel()
		}
	}
	f.exec.SetAgentHooks(f.hooks)
	result := f.exec.Execute(ctx, &model.Task{Name: "t", Agent: task.Agent, Env: task.Env, ExecutionDef: task.ExecutionDef}, f.run)
	assert.Equal(t, model.ReasonStopped, result.EndReason())
}

// slowBuild is a container backend whose image takes a while to build.
type slowBuild struct{ build time.Duration }

func (b slowBuild) Start(context.Context, *model.Task, *model.Run, model.ExecutionDef) (*Process, error) {
	time.Sleep(b.build)
	return &Process{Wait: func() (int, error) { return 0, nil }}, nil
}

// A container's timeout starts once it runs, and an agent after it doesn't
// change that or pay for the build.
func TestAgentTimeoutSkipsTheContainerBuild(t *testing.T) {
	t.Parallel()
	// Wide enough that a busy machine can still start the fake agent in time.
	timeout := 5 * time.Second
	task := &model.Task{Run: "true", Timeout: &timeout}
	f := newAgentFixture(t, task, fakeAnswer)
	task.ExecutionDef = &model.ContainerExecution{Script: "true", BaseImage: "alpine"}
	f.exec = New(Options{LogDir: f.logDir, EventBus: events.NewEventBus(), Docker: slowBuild{timeout + 500*time.Millisecond}})
	f.exec.SetAgentHooks(f.hooks)
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
	assert.Contains(t, f.read("message"), `"content":"why?`)
}

// A noisy command that hits log_max_size must not cost the agent's answer.
func TestChatSurvivesLogRotation(t *testing.T) {
	task := &model.Task{Run: "seq 1 2000", LogMaxSize: 2000}
	f := newAgentFixture(t, task, fakeAnswer)
	f.execute(task)
	assert.Len(t, logutil.ReadChat(f.logPath()), 3)
	assert.Contains(t, f.read("message"), "2000")

	w, err := NewLogWriter(LogWriterOpts{LogPath: filepath.Join(t.TempDir(), "x.log"), MaxSize: 100})
	require.NoError(t, err)
	w.WriteChatBlock(model.ChatBlock{ID: "a", Text: "kept"})
	for range 50 {
		_, _ = w.WriteLineEvent("some output that fills the log", logutil.StreamStdout)
	}
	require.NoError(t, w.Close())
	assert.Equal(t, "kept", logutil.ReadChat(w.mainPath)[0].Text)
}

func TestOutputTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	require.NoError(t, os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o600))
	for _, tc := range []struct {
		max  int
		tail string
		cut  bool
	}{
		{100, "one\ntwo\nthree", false},
		{11, "two\nthree", true},
		{3, "ree", true},
	} {
		tail, cut := outputTail(path, tc.max)
		assert.Equal(t, tc.tail, tail, tc.max)
		assert.Equal(t, tc.cut, cut, tc.max)
	}
	tail, _ := outputTail(path+".missing", 10)
	assert.Empty(t, tail)
}

func TestAgentSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &agentSlots{limit: 1}
		release, ok := s.acquire(t.Context(), func(int) { t.Error("a slot was free") })
		require.True(t, ok)

		got := make(chan string, 3)
		wait := func(ctx context.Context, name string) {
			if r, ok := s.acquire(ctx, func(int) {}); ok {
				got <- name
				defer r()
				<-t.Context().Done()
			}
		}
		gone, leave := context.WithCancel(t.Context())
		go wait(gone, "gone")
		synctest.Wait()
		go wait(t.Context(), "second")
		synctest.Wait()
		go wait(t.Context(), "third")
		synctest.Wait()
		leave()
		synctest.Wait()
		assert.Empty(t, got)

		release()
		synctest.Wait()
		require.Len(t, got, 1)
		assert.Equal(t, "second", <-got, "in the order they asked")

		s.setLimit(2)
		synctest.Wait()
		assert.Equal(t, "third", <-got, "a raised limit starts the next one")
	})
}

// fakeAsk is a fake claude that asks before it runs a command and saves what it
// was told.
const fakeAsk = `
read -r line; printf '%s' "$line" > "$OUT/message"
echo '{"type":"system","subtype":"init","session_id":"sess-1"}'
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"rustic unlock"}}]}}'
echo '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"t1","input":{"command":"rustic unlock","description":"unlock it"}}}'
read -r line || exit 0
printf '%s' "$line" > "$OUT/decision"
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"unlocked"}]}}'
echo '{"type":"result","is_error":false,"session_id":"sess-1"}'
`

func askTask() *model.Task {
	return &model.Task{Agent: &model.AgentSpec{Kind: model.AgentClaude, Prompt: "fix it", Permissions: model.AgentAsk}}
}

func TestAgentAsksAPerson(t *testing.T) {
	task := askTask()
	f := newAgentFixture(t, task, fakeAsk)
	f.hooks.Waiting = func(runID, asked string) {
		f.asked = append(f.asked, asked)
		if asked == "" {
			return
		}
		go func() {
			blocks, live := f.exec.LiveChat(runID)
			assert.True(t, live)
			assert.Equal(t, model.ChatWaiting, blocks[len(blocks)-1].Status)
			assert.True(t, f.exec.AnswerChat(context.Background(), runID, "t1", model.ChatAllowInChat))
		}()
	}
	f.exec.SetAgentHooks(f.hooks)
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())

	assert.Equal(t, []string{"Bash: rustic unlock", ""}, f.asked)
	assert.Contains(t, f.read("decision"), `"behavior":"allow"`)
	assert.Contains(t, f.log(), "? Asks for approval: Bash  rustic unlock")
	blocks := logutil.ReadChat(f.logPath())
	last := blocks[len(blocks)-1]
	assert.Equal(t, model.ChatDone, last.Status)
	assert.Equal(t, "unlocked", last.Output)
	assert.Equal(t, model.ChatAllowInChat, last.Answer)
	assert.False(t, f.exec.AnswerChat(context.Background(), f.run.ID, "t1", model.ChatDeny), "the turn is over")

	// The chat's next turn makes the same call, which needs no question now.
	f.asked = nil
	f.hooks.Waiting = func(_, asked string) { f.asked = append(f.asked, asked) }
	f.exec.SetAgentHooks(f.hooks)
	f.run.ChatID, f.run.Reply = new("first"), &model.ChatReply{Message: "again", Granted: model.GrantedCalls(blocks)}
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
	assert.Empty(t, f.asked)
}

// After a crash while an allowed call runs, the question must not read back as
// open: answering it again would do the call twice.
func TestAnswerIsStoredBeforeTheCallEnds(t *testing.T) {
	task := askTask()
	f := newAgentFixture(t, task, "")
	require.NoError(t, os.MkdirAll(filepath.Dir(f.logPath()), 0o755))
	writer, err := NewLogWriter(LogWriterOpts{LogPath: f.logPath()})
	require.NoError(t, err)
	defer writer.Close()
	chat := f.exec.openChat(task, f.run, writer)
	defer chat.close()
	block := model.ChatBlock{ID: "t1", Kind: model.ChatTool, Status: model.ChatWaiting, Call: "c"}
	chat.put(block)
	block.Status, block.Answer = model.ChatRunning, model.ChatAllowInChat
	chat.put(block)

	blocks := logutil.ReadChat(f.logPath())
	require.Len(t, blocks, 1)
	assert.Equal(t, model.ChatRunning, blocks[0].Status)
	assert.Equal(t, []string{"c"}, model.GrantedCalls(blocks))
}

// An unanswered question must not keep the agent's process, and must still be
// there to answer later.
func TestUnansweredQuestionEndsTheRun(t *testing.T) {
	task := askTask()
	f := newAgentFixture(t, task, fakeAsk)
	f.exec.askWait = 50 * time.Millisecond
	result := f.execute(task)
	assert.Equal(t, model.ReasonNeedsInput, result.EndReason())
	assert.Empty(t, f.read("decision"))
	blocks := logutil.ReadChat(f.logPath())
	last := blocks[len(blocks)-1]
	assert.Equal(t, model.ChatWaiting, last.Status)

	// Allowing it late lets that one call through, once.
	f.run.ChatID = new("first")
	f.run.Reply = &model.ChatReply{Message: "Allowed.", Answer: model.ChatAllow, Call: last.Call}
	assert.Equal(t, model.ReasonSuccess, f.execute(task).EndReason())
	assert.Contains(t, f.read("decision"), `"behavior":"allow"`)

	f.run.Reply = &model.ChatReply{Message: "No.", Answer: model.ChatDeny, Call: last.Call}
	assert.Equal(t, model.ReasonNeedsInput, f.execute(task).EndReason(), "a refused call is asked about again")
}

// A question can be answered late unless a person stopped the run: that was
// their answer.
func TestQuestionOutlivesATimeoutAndAShutdown(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout  time.Duration
		shutdown bool
		status   model.ChatBlockStatus
	}{
		"timeout":  {timeout: 300 * time.Millisecond, status: model.ChatWaiting},
		"shutdown": {shutdown: true, status: model.ChatWaiting},
		"stopped":  {status: model.ChatFailed},
	} {
		t.Run(name, func(t *testing.T) {
			task := askTask()
			if tc.timeout > 0 {
				task.Timeout = &tc.timeout
			}
			f := newAgentFixture(t, task, fakeAsk)
			ctx, cancel := task.WithTimeout(context.Background())
			defer cancel()
			f.hooks.ShuttingDown = func() bool { return tc.shutdown }
			f.hooks.Waiting = func(_, asked string) {
				if asked != "" && tc.timeout == 0 {
					cancel()
				}
			}
			f.exec.SetAgentHooks(f.hooks)
			f.exec.Execute(ctx, task, f.run)
			blocks := logutil.ReadChat(f.logPath())
			assert.Equal(t, tc.status, blocks[len(blocks)-1].Status)
		})
	}
}

// failures = ["-failed"] hides the command's exit code, never a dead agent.
func TestAgentFailureShowsOverAnAcceptedExitCode(t *testing.T) {
	task := &model.Task{Run: "exit 1", Failures: model.FailureMatcher{Reasons: map[model.EndReason]struct{}{model.ReasonAgentFailed: {}}}}
	f := newAgentFixture(t, task, "")
	assert.Equal(t, model.ReasonAgentFailed, f.execute(task).EndReason())

	task.Failures = model.FailureMatcher{}
	f = newAgentFixture(t, task, "")
	assert.Equal(t, model.ReasonFailed, f.execute(task).EndReason(), "a failed command is the news")
}

// The agent was taken off the task while a reply waited for the next boot.
func TestReplyNeverRunsTheCommand(t *testing.T) {
	task := &model.Task{Run: `touch "$OUT/command-ran"`}
	f := newAgentFixture(t, task, "")
	task.Agent = nil
	f.run.ChatID, f.run.Message = new("first"), new("is it safe?")
	assert.Equal(t, model.ReasonSkipped, f.execute(task).EndReason())
	assert.NoFileExists(t, filepath.Join(f.out, "command-ran"))
	assert.Contains(t, f.log(), "no longer runs an agent")
}
