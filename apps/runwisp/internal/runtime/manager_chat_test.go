// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// A reply to a chat whose agent has only just started is refused as busy: its
// CLI hasn't named its session yet, which doesn't mean there is no chat.
func TestReplyToATurnThatJustStartedIsBusy(t *testing.T) {
	jm, _, _ := newTestManager(t)
	jm.UpsertTask(&model.Task{Name: "ask", ExecutionDef: &model.AgentExecution{}, Agent: &model.AgentSpec{Kind: model.AgentClaude, Prompt: "hi"}})
	chat := "01CHAT"
	first := &model.Run{ID: chat, TaskName: "ask", ChatID: &chat}

	jm.mu.Lock()
	jm.tasks["ask"].active = append(jm.tasks["ask"].active, &ActiveRun{Run: first})
	jm.mu.Unlock()
	_, err := jm.Reply(first, model.ChatReply{Message: "and?"}, model.TriggeredByUI)
	assert.ErrorIs(t, err, ErrChatBusy)

	jm.mu.Lock()
	jm.tasks["ask"].active = nil
	jm.mu.Unlock()
	_, err = jm.Reply(first, model.ChatReply{Message: "and?"}, model.TriggeredByUI)
	assert.ErrorIs(t, err, ErrNoChat, "once it ended without a session, there is nothing to continue")
}
