// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
)

const (
	turn1    = "01KCTEST000000000000000001"
	turn2    = "01KCTEST000000000000000002"
	turn3    = "01KCTEST000000000000000003"
	plainRun = "01KCTEST000000000000000004" // no agent worked in it
)

// fakeAgentChats is an executor whose agent works in at most one run.
type fakeAgentChats struct {
	runID    string
	blocks   []model.ChatBlock
	takes    bool // whether the agent still waits for an answer
	answered model.ChatAnswer
}

func (f *fakeAgentChats) LiveChat(runID string) ([]model.ChatBlock, bool) {
	return f.blocks, f.runID != "" && runID == f.runID
}

func (f *fakeAgentChats) AnswerChat(_ context.Context, _, _ string, answer model.ChatAnswer) bool {
	if f.takes {
		f.answered = answer
	}
	return f.takes
}

type chatFixture struct {
	srv    *Server
	runner *mockTaskRunner
	chats  *fakeAgentChats
	runs   []model.Run
}

// setupChat serves a chat of two ended turns, turn1 and turn2, and plainRun.
func setupChat(t *testing.T, mutate func(*Options)) *chatFixture {
	t.Helper()
	f := &chatFixture{runner: new(mockTaskRunner), chats: &fakeAgentChats{}}
	srv, repo, _, _ := setupServerWithOpts(t, func(o *Options) {
		o.TaskManager = f.runner
		o.AgentChats = f.chats
		o.Tasks = runtime.NewTaskRegistry(map[string]*model.Task{
			"triage": {Name: "triage", ManualTrigger: true, Agent: &model.AgentSpec{Kind: model.AgentClaude}},
		})
		if mutate != nil {
			mutate(o)
		}
	})
	f.srv = srv
	created := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{turn1, turn2} {
		f.runs = append(f.runs, model.Run{ID: id, TaskName: "triage", Status: model.PhaseEnded, CreatedAt: created,
			ChatID: new(turn1), AgentSession: new("session")})
	}
	repo.On("GetRun", mock.Anything, turn1).Return(&f.runs[0], nil).Maybe()
	repo.On("GetRun", mock.Anything, turn2).Return(&f.runs[1], nil).Maybe()
	repo.On("GetRun", mock.Anything, plainRun).Return(&model.Run{ID: plainRun, TaskName: "triage"}, nil).Maybe()
	repo.On("ChatRuns", mock.Anything, turn1).Return(f.runs, nil).Maybe()
	return f
}

// record writes blocks to a run's file, as the executor leaves them.
func (f *chatFixture) record(t *testing.T, run model.Run, blocks ...model.ChatBlock) {
	t.Helper()
	var data []byte
	for _, block := range blocks {
		record, err := logutil.ChatRecord(block)
		require.NoError(t, err)
		data = append(data, record...)
	}
	path := logutil.MetaPath(logutil.ResolveRunLogPath(f.srv.logDir, run.TaskName, run.ID, run.CreatedAt))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func (f *chatFixture) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/runs/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if !f.srv.noAuth {
		addAuth(req, f.srv)
	}
	w := httptest.NewRecorder()
	f.srv.router.ServeHTTP(w, req)
	return w
}

func TestGetChat(t *testing.T) {
	f := setupChat(t, nil)
	f.record(t, f.runs[0], model.ChatBlock{ID: "1", Kind: model.ChatText, Status: model.ChatRunning, Text: "cut off"})
	f.record(t, f.runs[1], model.ChatBlock{ID: "1", Kind: model.ChatError, Status: model.ChatFailed, Code: model.ChatSignedOut})

	w := f.do(http.MethodGet, turn1+"/chat", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body ChatBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Turns, 2)
	assert.Equal(t, model.AgentClaude, body.Agent)
	assert.Equal(t, model.ChatFailed, body.Turns[0].Blocks[0].Status, "a block that never ended failed with its run")
	assert.Contains(t, body.SignInCommand, "claude auth login")
	assert.Empty(t, body.ReplyBlocked)

	assert.Equal(t, http.StatusNotFound, f.do(http.MethodGet, plainRun+"/chat", "").Code)
}

func TestReplyBlocked(t *testing.T) {
	srv := &Server{}
	agent := &model.Task{ManualTrigger: true, Agent: &model.AgentSpec{Kind: model.AgentClaude}}
	ended := model.Run{Status: model.PhaseEnded}
	assert.Contains(t, srv.replyBlocked(t.Context(), nil, ChatTurn{Run: ended}), "no longer runs an agent")
	assert.Contains(t, srv.replyBlocked(t.Context(), agent, ChatTurn{Run: ended}), "never started")
	expired := ChatTurn{Run: ended, Blocks: []model.ChatBlock{{Kind: model.ChatError, Code: model.ChatExpired}}}
	assert.Contains(t, srv.replyBlocked(t.Context(), agent, expired), "expired")
}

func TestSignInCommand(t *testing.T) {
	host := func() (string, error) { return "box", nil }
	noHost := func() (string, error) { return "", errors.New("no hostname") }
	for _, tc := range []struct {
		name            string
		kind            model.AgentKind
		user            string
		here, container bool
		euid            int
		hostname        func() (string, error)
		want            string
	}{
		{"as the daemon's account, here", model.AgentClaude, "", true, false, 0, host, "claude auth login"},
		{"a root daemon elsewhere", model.AgentCodex, "", false, false, 0, host, "sudo -iu root codex login"},
		{"a user of its own", model.AgentClaude, "bob", true, false, 1000, host, "sudo -iu bob claude auth login"},
		{"in a container", model.AgentCodex, "", false, true, 0, host, "docker exec -it box codex login --device-auth"},
		{"in a container, as a user", model.AgentClaude, "bob", false, true, 0, noHost, "docker exec -it -u bob <container> claude auth login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &model.Task{RunUser: tc.user, Agent: &model.AgentSpec{Kind: tc.kind}}
			assert.Equal(t, tc.want, signInCommand(task, tc.here, tc.container, tc.euid, tc.hostname))
		})
	}
}

func TestReplyHTTP(t *testing.T) {
	f := setupChat(t, nil)
	f.record(t, f.runs[0], model.ChatBlock{ID: "1", Kind: model.ChatTool, Status: model.ChatDone, Call: "ls", Answer: model.ChatAllowInChat})
	want := model.ChatReply{Message: "go on", Granted: []string{"ls"}}
	f.runner.On("Reply", mock.MatchedBy(func(r *model.Run) bool { return r.ID == turn2 }), want, model.TriggeredByUI).
		Return(&model.Run{ID: turn3, TaskName: "triage"}, nil).Once()

	w := f.do(http.MethodPost, turn1+"/reply?via=ui", `{"message":"go on"}`)
	require.Less(t, w.Code, 300, w.Body.String())
	assert.Contains(t, w.Body.String(), turn3)
	f.runner.AssertExpectations(t)

	assert.Equal(t, http.StatusUnprocessableEntity, f.do(http.MethodPost, turn1+"/reply", `{"message":"  "}`).Code)
	assert.Equal(t, http.StatusNotFound, f.do(http.MethodPost, plainRun+"/reply", `{"message":"hi"}`).Code)

	f.runner.On("Reply", mock.Anything, mock.Anything, model.TriggeredByAPI).Return(nil, errors.New("boom")).Once()
	assert.Equal(t, http.StatusInternalServerError, f.do(http.MethodPost, turn1+"/reply", `{"message":"hi"}`).Code)
}

// With auth off, anyone who can reach the daemon could steer the agent.
func TestReplyAndAnswerRefusedWithoutAuth(t *testing.T) {
	const answer = `{"blockId":"q","answer":"allow"}`
	f := setupChat(t, func(o *Options) { o.NoAuth = true })
	assert.Equal(t, http.StatusForbidden, f.do(http.MethodPost, turn1+"/reply", `{"message":"hi"}`).Code)
	assert.Equal(t, http.StatusForbidden, f.do(http.MethodPost, turn2+"/answer", answer).Code)

	f = setupChat(t, func(o *Options) { o.NoAuth, o.AllowAgentReplies = true, true })
	assert.Equal(t, http.StatusConflict, f.do(http.MethodPost, turn2+"/answer", answer).Code, "allowed, but nothing was asked")
}

func TestAnswerHTTP(t *testing.T) {
	question := model.ChatBlock{ID: "q", Kind: model.ChatTool, Status: model.ChatWaiting, Tool: "Bash", Input: "ls", Call: "c"}

	t.Run("goes to the agent while it waits", func(t *testing.T) {
		f := setupChat(t, nil)
		f.chats.runID, f.chats.blocks, f.chats.takes = turn2, []model.ChatBlock{question}, true
		w := f.do(http.MethodPost, turn2+"/answer", `{"blockId":"q","answer":"deny"}`)
		require.Less(t, w.Code, 300, w.Body.String())
		assert.Equal(t, model.ChatDeny, f.chats.answered)
		f.runner.AssertNotCalled(t, "Reply", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("continues the chat once the agent has gone", func(t *testing.T) {
		f := setupChat(t, nil)
		f.record(t, f.runs[1], question)
		f.runner.On("Reply", mock.Anything, mock.MatchedBy(func(r model.ChatReply) bool {
			return r.Call == "c" && r.Answer == model.ChatDeny && strings.HasPrefix(r.Message, "Not allowed.")
		}), model.TriggeredByAPI).Return(&model.Run{ID: turn3}, nil).Once()
		w := f.do(http.MethodPost, turn2+"/answer", `{"blockId":"q","answer":"deny"}`)
		require.Less(t, w.Code, 300, w.Body.String())
		f.runner.AssertExpectations(t)

		assert.Equal(t, http.StatusConflict, f.do(http.MethodPost, turn2+"/answer", `{"blockId":"other","answer":"allow"}`).Code)
		assert.Equal(t, http.StatusConflict, f.do(http.MethodPost, turn1+"/answer", `{"blockId":"q","answer":"allow"}`).Code,
			"the chat has moved on from turn1")
		assert.Equal(t, http.StatusNotFound, f.do(http.MethodPost, plainRun+"/answer", `{"blockId":"q","answer":"allow"}`).Code)
	})
}

func TestChatStreamOfAnEndedRun(t *testing.T) {
	f := setupChat(t, nil)
	f.record(t, f.runs[0], model.ChatBlock{ID: "1", Kind: model.ChatText, Status: model.ChatDone, Text: "all good"})
	w := f.do(http.MethodGet, turn1+"/chat/stream", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	block, done, found := strings.Cut(w.Body.String(), "event: done")
	assert.True(t, found, done)
	assert.Contains(t, block, "all good")
}

func TestStreamChatFollowsALiveRun(t *testing.T) {
	f := setupChat(t, nil)
	run := &f.runs[1]
	run.Status = model.PhaseRunning
	first, second := model.ChatBlock{ID: "1"}, model.ChatBlock{ID: "2"}
	f.chats.runID, f.chats.blocks = run.ID, []model.ChatBlock{first}

	var got []any
	err := f.srv.streamChat(t.Context(), run.ID, func(v any) error {
		if len(got) == 0 { // the snapshot is out: the rest arrives over the bus
			f.srv.eventBus.Publish(events.EventChatBlock, events.ChatBlockEvent{RunID: turn1, Block: first})
			f.srv.eventBus.Publish(events.EventChatBlock, events.ChatBlockEvent{RunID: run.ID, Block: second})
			f.srv.eventBus.Publish(events.EventRunCompleted, events.RunEvent{Run: run})
		}
		got = append(got, v)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []any{first, second, ChatDoneEvent{}}, got)

	gone := errors.New("viewer left")
	assert.ErrorIs(t, f.srv.streamChat(t.Context(), run.ID, func(any) error { return gone }), gone)
}

// A viewer behind by a whole buffer is cut off instead of missing blocks.
func TestStreamChatCutsOffASlowViewer(t *testing.T) {
	f := setupChat(t, nil)
	overflowed := false
	_, unwatch := f.srv.watchChat(turn1, func() { overflowed = true })
	defer unwatch()
	for range chatStreamBuffer {
		f.srv.eventBus.Publish(events.EventChatBlock, events.ChatBlockEvent{RunID: turn1})
	}
	assert.False(t, overflowed)
	f.srv.eventBus.Publish(events.EventChatBlock, events.ChatBlockEvent{RunID: turn1})
	assert.True(t, overflowed)
}
