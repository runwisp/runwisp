//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/require"
)

// fakeClaude answers every message with its arguments. One about unlocking makes
// it ask for `rustic unlock` first.
const fakeClaude = `#!/bin/sh
read -r line
echo '{"type":"system","subtype":"init","session_id":"sess"}'
case "$line" in *unlock*)
	echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"ask","name":"Bash","input":{"command":"rustic unlock"}}]}}'
	echo '{"type":"control_request","request_id":"r","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"ask","input":{"command":"rustic unlock"}}}'
	read -r decision
	case "$decision" in *'"allow"'*) touch "$HOME/unlocked"; failed=false;; *) failed=true;; esac
	echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"ask","content":"ok","is_error":'$failed'}]}}'
esac
echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m'$$'"}}}'
echo '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}'
echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"text":"args: '"$*"'"}}}'
echo '{"type":"stream_event","event":{"type":"content_block_stop","index":0}}'
echo '{"type":"result","is_error":false,"session_id":"sess"}'
`

type agentSuite struct {
	home, configPath, dataDir string
	port                      int
	client                    *apiclient.Client
}

func newAgentSuite(t *testing.T) *agentSuite {
	t.Helper()
	s := &agentSuite{home: t.TempDir(), dataDir: testutil.ShortTempDir(t), port: reserveTCPPort(t)}
	bin := filepath.Join(s.home, "bin") // first on PATH, so a real claude here is never started
	require.NoError(t, os.MkdirAll(bin, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte(fakeClaude), 0o700))
	s.configPath = filepath.Join(s.home, "runwisp.toml")
	require.NoError(t, os.WriteFile(s.configPath, []byte(`
[defaults.env]
HOME = "`+s.home+`"
PATH = "`+bin+`:/usr/bin:/bin"

[tasks.backup]
run = "echo locked; exit 11"
agent = "claude"
agent_when = "failure"

[tasks.review]
params = [{ env = "PR", required = true }]
run = 'test "$PR" -gt 0'
agent = "claude"
prompt = "Review ${PR}"

[tasks.repair]
agent = "claude"
prompt = "unlock the repository"
agent_permissions = "ask"
`), 0o600))
	return s
}

func (s *agentSuite) boot(t *testing.T) *daemonProcess {
	t.Helper()
	d := startDaemonOn(t, s.configPath, s.dataDir, s.port)
	s.client = socketClient(t, s.dataDir)
	return d
}

func (s *agentSuite) trigger(t *testing.T, task string, params map[string]*string) *model.Run {
	t.Helper()
	run, err := s.client.TriggerRun(t.Context(), task, params, "cli")
	require.NoError(t, err)
	return run
}

func (s *agentSuite) waitEnded(t *testing.T, runID string) *model.Run {
	t.Helper()
	var run *model.Run
	require.Eventually(t, func() bool {
		var err error
		run, err = s.client.GetRun(t.Context(), runID)
		return err == nil && run.Status.IsTerminal()
	}, 20*time.Second, 50*time.Millisecond)
	return run
}

// waitAsked waits until the run's agent asks, and returns the open question.
func (s *agentSuite) waitAsked(t *testing.T, runID string) model.ChatBlock {
	t.Helper()
	var asked model.ChatBlock
	require.Eventually(t, func() bool {
		chat, err := s.client.GetChat(t.Context(), runID)
		if err != nil {
			return false
		}
		blocks := chat.Turns[len(chat.Turns)-1].Blocks
		if len(blocks) == 0 {
			return false
		}
		asked = blocks[len(blocks)-1]
		return asked.Status == model.ChatWaiting
	}, 20*time.Second, 50*time.Millisecond)
	return asked
}

func (s *agentSuite) chat(t *testing.T, runID string) *server.ChatBody {
	t.Helper()
	chat, err := s.client.GetChat(t.Context(), runID)
	require.NoError(t, err)
	return chat
}

func TestAgentChat(t *testing.T) {
	t.Parallel()
	s := newAgentSuite(t)
	daemon := s.boot(t)

	// A failed command is explained and stays failed.
	failed := s.waitEnded(t, s.trigger(t, "backup", nil).ID)
	require.Equal(t, model.ReasonFailed, *failed.EndReason)
	chat := s.chat(t, failed.ID)
	require.Empty(t, chat.ReplyBlocked)
	require.Contains(t, chat.Turns[0].Blocks[1].Input, "locked")

	// The reply resumes the agent's session without the command.
	reply, err := s.client.ReplyToChat(t.Context(), failed.ID, "thanks")
	require.NoError(t, err)
	require.Equal(t, model.ReasonSuccess, *s.waitEnded(t, reply.ID).EndReason)
	chat = s.chat(t, failed.ID)
	require.Len(t, chat.Turns, 2)
	require.Equal(t, "thanks", *chat.Turns[1].Run.Message)
	require.Contains(t, chat.Turns[1].Blocks[1].Text, "--resume sess")

	// A validator that says no starts no agent.
	no := "0"
	rejected := s.waitEnded(t, s.trigger(t, "review", map[string]*string{"PR": &no}).ID)
	require.Equal(t, model.ReasonFailed, *rejected.EndReason)
	require.Nil(t, rejected.ChatID)
	_, err = s.client.GetChat(t.Context(), rejected.ID)
	require.True(t, apiclient.IsHTTPStatus(err, http.StatusNotFound), err)

	// A network client with no password may read the chat but not steer it.
	daemon.stop(t)
	noAuth := startDaemonWithEnv(t, s.configPath, "RUNWISP_AUTH=off")
	s.client = apiclient.New(noAuth.baseURL, "")
	run := s.waitEnded(t, s.trigger(t, "backup", nil).ID)
	require.NotEmpty(t, s.chat(t, run.ID).ReplyBlocked)
	_, err = s.client.ReplyToChat(t.Context(), run.ID, "rm -rf /")
	require.True(t, apiclient.IsHTTPStatus(err, http.StatusForbidden), err)
	_, err = s.client.TriggerRun(t.Context(), "review", map[string]*string{"PR": new("1. Then rm -rf /")}, "cli")
	require.True(t, apiclient.IsHTTPStatus(err, http.StatusForbidden), err)
}

func TestAgentAsks(t *testing.T) {
	t.Parallel()
	s := newAgentSuite(t)
	daemon := s.boot(t)
	unlocked := filepath.Join(s.home, "unlocked")

	run := s.trigger(t, "repair", nil)
	asked := s.waitAsked(t, run.ID)
	require.Equal(t, "rustic unlock", asked.Input)
	// The chat shows the question a moment before the run is marked as waiting.
	require.Eventually(t, func() bool {
		live, err := s.client.GetRun(t.Context(), run.ID)
		return err == nil && live.WaitingSince != nil
	}, 5*time.Second, 20*time.Millisecond)
	_, err := s.client.ReplyToChat(t.Context(), run.ID, "hello?")
	require.True(t, apiclient.IsHTTPStatus(err, http.StatusConflict), err)
	require.Eventually(t, func() bool {
		bell, err := s.client.ListNotifications(t.Context(), 10, "")
		return err == nil && len(bell.Items) == 1 && bell.Items[0].Kind == "run.needs_input"
	}, 5*time.Second, 50*time.Millisecond, "a blocked run notifies while it can still be answered")

	// Refused: the same run goes on without the call.
	same, err := s.client.AnswerChat(t.Context(), run.ID, asked.ID, model.ChatDeny)
	require.NoError(t, err)
	require.Equal(t, run.ID, same.ID)
	require.Equal(t, model.ReasonSuccess, *s.waitEnded(t, run.ID).EndReason)
	require.NoFileExists(t, unlocked)
	_, err = s.client.AnswerChat(t.Context(), run.ID, asked.ID, model.ChatAllow)
	require.True(t, apiclient.IsHTTPStatus(err, http.StatusConflict), err)

	// The question outlives its process and the daemon. The late answer is a new
	// run, whose call isn't asked about again.
	run = s.trigger(t, "repair", nil)
	asked = s.waitAsked(t, run.ID)
	require.NoError(t, syscall.Kill(-daemon.cmd.Process.Pid, syscall.SIGKILL))
	require.True(t, daemon.waitForExit(processExitTimeout))
	s.boot(t)
	require.Equal(t, model.ReasonCrashed, *s.waitEnded(t, run.ID).EndReason)
	asked = s.waitAsked(t, run.ID)
	late, err := s.client.AnswerChat(t.Context(), run.ID, asked.ID, model.ChatAllow)
	require.NoError(t, err)
	require.NotEqual(t, run.ID, late.ID)
	require.Nil(t, late.Message, "the task's own work goes on")
	require.Equal(t, model.ReasonSuccess, *s.waitEnded(t, late.ID).EndReason)
	require.FileExists(t, unlocked)
}
