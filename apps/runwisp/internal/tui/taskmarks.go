// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// lastRuns is each task's last outcome, for the sidebar marks. The task-state poll
// replaces it with the server's lastRun; live run events refresh it in between.
// ponytail: a poll answer can land just after a newer live event and briefly
// roll that task back; the next poll (infoPollInterval) settles it.
type lastRuns map[string]model.Run

// observe applies a run event the way the server picks lastRun: only a run that
// started or failed counts, and only when at least as new. ULID order is creation
// order.
func (l lastRuns) observe(run model.Run) {
	if run.Message != nil || (run.StartedAt == nil && !run.IsFailure) {
		return
	}
	if prev, ok := l[run.TaskName]; ok && prev.ID > run.ID {
		return
	}
	l[run.TaskName] = run
}

// taskMarks uses the web overview's precedence: an agent waiting for an answer,
// running, a failed last run, a stopped service, a paused schedule.
func (m *Model) taskMarks() map[string]uikit.TaskMark {
	marks := make(map[string]uikit.TaskMark, len(m.info.Tasks))
	for _, t := range m.info.Tasks {
		last, seen := m.lastRuns[t.Name]
		switch {
		case m.dashboard.Waiting(t.Name):
			marks[t.Name] = uikit.MarkWaiting
		case m.taskUsage(t.Name) != nil || (seen && last.Status == model.PhaseRunning):
			marks[t.Name] = uikit.MarkRunning
		case seen && last.IsFailure:
			marks[t.Name] = uikit.MarkFailed
		case m.info.StoppedServices[t.Name]:
			marks[t.Name] = uikit.MarkStopped
		case m.isPaused(t.Name):
			marks[t.Name] = uikit.MarkPaused
		}
	}
	return marks
}
