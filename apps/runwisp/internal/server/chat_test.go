// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// A late answer counts as a run of the task only when it finishes the task's
// own work: a backup that failed still has no backup after its agent did well.
func TestLateAnswerFinishes(t *testing.T) {
	command := func(status model.ChatBlockStatus) model.ChatBlock {
		return model.ChatBlock{Kind: model.ChatCommand, Status: status}
	}
	for _, tc := range []struct {
		name   string
		reason model.EndReason
		before model.ChatBlock
		reply  *string
		want   bool
	}{
		{"nobody answered", model.ReasonNeedsInput, command(model.ChatDone), nil, true},
		{"an exit code the task accepts", model.ReasonNeedsInput, command(model.ChatFailed), nil, true},
		{"cut off by a crash", model.ReasonCrashed, command(model.ChatDone), nil, true},
		{"the command failed", model.ReasonFailed, command(model.ChatFailed), nil, false},
		{"the chat moved on", model.ReasonNeedsInput, model.ChatBlock{Kind: model.ChatPrompt}, new("hm"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &model.Run{EndReason: &tc.reason, Message: tc.reply}
			blocks := []model.ChatBlock{tc.before, {Kind: model.ChatTool, Tool: "Bash", Input: "ls", Call: "c", Status: model.ChatWaiting}}
			got := lateAnswer(run, blocks, 1, model.ChatAllow)
			assert.Equal(t, tc.want, got.Finishes)
			assert.Equal(t, "c", got.Call)
		})
	}
}

// A live turn's question can be answered whatever the task says now: the run
// goes on under the definition it started with. Once it ended, a reply that
// manual_trigger refuses is reported.
func TestReplyBlockedLeavesALiveQuestionOpen(t *testing.T) {
	srv := &Server{}
	session := "s"
	task := &model.Task{Name: "cron-only", ManualTrigger: false, Agent: &model.AgentSpec{Kind: model.AgentClaude}}
	live := ChatTurn{Run: model.Run{Status: model.PhaseRunning, AgentSession: &session}}
	assert.Empty(t, srv.replyBlocked(context.Background(), task, live))
	assert.Empty(t, srv.replyBlocked(context.Background(), nil, live), "a reload took the agent away mid-turn")

	ended := ChatTurn{Run: model.Run{Status: model.PhaseEnded, AgentSession: &session}}
	assert.Contains(t, srv.replyBlocked(context.Background(), task, ended), "manual_trigger")

	srv.opts.NoAuth = true
	assert.Contains(t, srv.replyBlocked(context.Background(), task, live), "RUNWISP_AUTH=off",
		"over the network, an answer is refused as well")
}
