// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type PendingRunsResult struct {
	Resumed int
	Queued  int
	Skipped int
	Failed  int
}

// LoadPendingRuns re-queues the runs that were pending when the daemon stopped.
// Service instances are marked failed instead: the supervisor starts fresh ones.
func (m *defaultTaskManager) LoadPendingRuns(runs []model.Run) PendingRunsResult {
	// Runs ended here are published after m.mu is released (see
	// TriggerRunWithOptions).
	var endedRuns []*model.Run
	defer func() {
		for _, r := range endedRuns {
			m.publishTerminal(r, "")
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()

	var result PendingRunsResult
	for _, r := range runs {
		ts, exists := m.tasks[r.TaskName]
		if !exists {
			// Its task is gone. Retention only sweeps ended runs, so a pending row
			// would stay forever.
			m.endUnstarted(nil, &r, model.ReasonSkipped)
			endedRuns = append(endedRuns, &r)
			result.Skipped++
			continue
		}
		if ended := m.resumePendingRun(ts, &r, &result); ended != nil {
			endedRuns = append(endedRuns, ended)
		}
	}
	return result
}

// ResumeRetries must follow the catch-up anchors' snapshot: a retry that is due
// creates its run at once.
func (m *defaultTaskManager) ResumeRetries(runs []model.Run) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range runs {
		// What else decides about a retry was judged when the run ended.
		ts, exists := m.tasks[r.TaskName]
		if !exists || ts.task.Kind.IsService() || r.RetryAttempt >= ts.task.RetryAttempts {
			slog.Info("Dropped a pending retry: the config no longer asks for it", "task", r.TaskName, "run", r.ID)
			m.settleRetry(&r)
			continue
		}
		m.startRetry(ts.task, &r, ts.retryStopChan())
	}
}

// endUnstarted ends and saves a run that never executed; task is nil when it is no
// longer defined. The caller holds m.mu and publishes the terminal event after
// releasing it.
func (m *defaultTaskManager) endUnstarted(task *model.Task, r *model.Run, reason model.EndReason) {
	r.End(task, reason, -1, m.clock())
	m.persistence.PersistExisting(r)
}

// resumePendingRun starts the run, puts it back in the queue, or ends it: a
// service instance, a full queue, no free capacity. It returns the run if it ended
// it, for the caller to publish once m.mu is released.
func (m *defaultTaskManager) resumePendingRun(ts *taskState, r *model.Run, result *PendingRunsResult) *model.Run {
	if ts.task.Kind.IsService() {
		m.endUnstarted(ts.task, r, model.ReasonFailed)
		result.Skipped++
		return r
	}

	if r.IsReply() {
		m.startRun(ts.task, r)
		result.Resumed++
		return nil
	}

	if ts.task.OnOverlap == model.PolicyQueue {
		return m.requeuePendingRun(ts, r, result)
	}
	return m.restartOrFailPendingRun(ts, r, result)
}

func (m *defaultTaskManager) requeuePendingRun(ts *taskState, r *model.Run, result *PendingRunsResult) *model.Run {
	if len(ts.queue) >= ts.task.MaxQueuedValue() {
		m.endUnstarted(ts.task, r, model.ReasonQueueFull)
		result.Failed++
		return r
	}
	ts.queue = append(ts.queue, r)
	ts.cond.Signal()
	result.Queued++
	return nil
}

func (m *defaultTaskManager) restartOrFailPendingRun(ts *taskState, r *model.Run, result *PendingRunsResult) *model.Run {
	concurrencyLimit := ts.task.MaxConcurrentValue()
	if ts.running() < concurrencyLimit {
		m.startRun(ts.task, r)
		result.Resumed++
		return nil
	}
	m.endUnstarted(ts.task, r, model.ReasonFailed)
	result.Failed++
	return r
}
