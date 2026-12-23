// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"errors"
	"fmt"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

var (
	// ErrChatBusy refuses a reply while the agent works: its session can only be
	// continued once the last turn is over.
	ErrChatBusy = errors.New("the agent is still working; wait for it to finish or stop it first")
	ErrNoChat   = errors.New("this run has no agent chat to reply to")
)

// Reply continues the agent chat whose last turn was prev. It starts at once as
// its own run, which runs only the agent: the task's command, overlap policy and
// concurrency limit don't apply.
func (m *defaultTaskManager) Reply(prev *model.Run, reply model.ChatReply, triggeredBy model.TriggeredBy) (*model.Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.isShutdown.Load() {
		return nil, ErrShuttingDown
	}
	ts, exists := m.tasks[prev.TaskName]
	if !exists {
		return nil, fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, prev.TaskName)
	}
	// Busy first: a turn that has just started has no session yet.
	for _, ar := range ts.active {
		if ar.Run.ID == prev.ID || (ar.Run.ChatID != nil && prev.ChatID != nil && *ar.Run.ChatID == *prev.ChatID) {
			return nil, ErrChatBusy
		}
	}
	if ts.task.Agent == nil || prev.ChatID == nil || prev.AgentSession == nil {
		return nil, ErrNoChat
	}
	run := &model.Run{
		ID:           ulid.Make().String(),
		TaskName:     prev.TaskName,
		Status:       model.PhasePending,
		TriggeredBy:  triggeredBy,
		CreatedAt:    m.clock(),
		Params:       prev.Params,
		ChatID:       prev.ChatID,
		AgentSession: prev.AgentSession,
		Reply:        &reply,
	}
	// Message marks talk about a run, which neither fails nor fixes the task.
	if !reply.Finishes {
		run.Message = &reply.Message
	}
	m.persistence.PersistNew(run)
	m.publishRun(events.EventRunCreated, run, "")
	snapshot := run.Copy()
	m.startRun(ts.task, run)
	return snapshot, nil
}

// registerAgentSession records that an agent works in the run. session is empty
// until the CLI names it. Called from the executor goroutine.
func (m *defaultTaskManager) registerAgentSession(runID, session string) {
	run := m.updateActiveRun(runID, func(run *model.Run) {
		if run.ChatID == nil {
			run.ChatID = &runID
		}
		if session != "" {
			run.AgentSession = &session
		}
	})
	if run != nil {
		m.eventBus.Publish(events.EventRunUpdated, events.RunEvent{Run: run})
	}
}

// registerAgentWaiting records that the agent waits for a person and alerts them
// at once, since the wait is short. asked is empty when it goes on.
func (m *defaultTaskManager) registerAgentWaiting(runID, asked string) {
	run := m.updateActiveRun(runID, func(run *model.Run) {
		run.WaitingSince = nil
		if asked != "" {
			run.WaitingSince = new(m.clock())
		}
	})
	if run == nil {
		return
	}
	m.eventBus.Publish(events.EventRunUpdated, events.RunEvent{Run: run})
	if asked != "" {
		m.eventBus.Publish(events.EventRunNeedsInput, events.RunEvent{Run: run, Error: asked})
	}
}

// updateActiveRun changes and saves a run in flight. It returns a copy, or nil
// when the run isn't active.
func (m *defaultTaskManager) updateActiveRun(runID string, change func(*model.Run)) *model.Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	ar := m.activeRunLocked(runID)
	if ar == nil {
		return nil
	}
	change(ar.Run)
	m.persistence.PersistExisting(ar.Run)
	return ar.Run.Copy()
}
