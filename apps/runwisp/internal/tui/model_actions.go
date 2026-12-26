// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"maps"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
)

// activateHeader is a click on an exec view header item, or Enter on it.
func (m *Model) activateHeader(item execlist.HeaderFocusItem) tea.Cmd {
	switch item {
	case execlist.HeaderFocusBack:
		m.closeExecView()
	case execlist.HeaderFocusAction:
		return m.runExecAction(m.execView.Action())
	case execlist.HeaderFocusDelete:
		return m.deleteCurrentRun()
	case execlist.HeaderFocusStarted, execlist.HeaderFocusDuration, execlist.HeaderFocusID:
		return m.copyExecField(item)
	case execlist.HeaderFocusParams:
		m.showRunParams()
	case execlist.HeaderFocusView:
		m.toggleChatLog()
	}
	return nil
}

func (m *Model) runExecAction(action execlist.Action) tea.Cmd {
	switch action {
	case execlist.ActionStop:
		return m.confirmStop()
	case execlist.ActionStopService:
		return m.confirmStopService(m.resolveTaskName())
	case execlist.ActionRetry:
		return m.retryRun()
	case execlist.ActionRestartService:
		return m.confirmRestartService(m.resolveTaskName())
	}
	return nil
}

// triggerRun asks before running a task. Services go through restart, which kills
// running instances; parameterized tasks open the param form, whose submit is the
// confirmation.
func (m *Model) triggerRun(taskName string) tea.Cmd {
	if taskName == "" {
		return nil
	}
	if m.isService(taskName) {
		return m.confirmRestartService(taskName)
	}
	if task := m.taskDisplayByName(taskName); task != nil && len(task.Parameters) > 0 {
		streams := m.streams
		m.dialogs.Show(dlgParamForm, NewParamFormDialog(taskName, task.Parameters, func(params map[string]*string) tea.Cmd {
			return streams.TriggerRun(taskName, params, false)
		}))
		return nil
	}
	return m.showConfirmDialog(
		"Run Task",
		fmt.Sprintf("Run '%s' now?", taskName),
		m.streams.TriggerRun(taskName, nil, false),
	)
}

func (m *Model) confirmRestartService(taskName string) tea.Cmd {
	if taskName == "" {
		return nil
	}
	if m.info.StoppedServices[taskName] {
		return m.showConfirmDialog(
			"Start Service",
			fmt.Sprintf("Start service\n'%s'?", taskName),
			m.streams.RestartService(taskName),
		)
	}
	instances := m.execList.Instances(taskName)
	var prompt string
	if instances > 1 {
		prompt = fmt.Sprintf("Cancel and restart all %d instances of\n'%s'?", instances, taskName)
	} else {
		prompt = fmt.Sprintf("Cancel and restart\n'%s'?", taskName)
	}
	return m.showDangerConfirm(
		"Restart Service",
		prompt,
		m.streams.RestartService(taskName),
	)
}

func (m *Model) confirmStopService(taskName string) tea.Cmd {
	if taskName == "" {
		return nil
	}
	return m.showDangerConfirm(
		"Stop Service",
		fmt.Sprintf("Stop service\n'%s'?\nIt stays stopped until you start it\nagain or the daemon restarts.", taskName),
		m.streams.StopService(taskName),
	)
}

func (m *Model) confirmStop() tea.Cmd {
	run := m.currentRun()
	if run == nil || run.Status != model.PhaseRunning {
		return nil
	}
	return m.showDangerConfirm(
		"Stop Run",
		fmt.Sprintf("Stop the running execution of\n'%s'?", run.TaskName),
		m.streams.StopRun(run.ID, run.TaskName),
	)
}

// deleteCurrentRun deletes at once, as a soft delete can be undone from the toast.
// It uses the bulk/delete selector like the Web UI, so both share one delete
// path.
func (m *Model) deleteCurrentRun() tea.Cmd {
	run := m.currentRun()
	if run == nil || m.execView == nil || !m.execView.CanDelete() {
		return nil
	}
	return m.streams.DeleteRun(run.ID, run.TaskName)
}

func (m *Model) retryRun() tea.Cmd {
	run := m.currentRun()
	if run == nil || !run.IsRetryable() {
		return nil
	}
	taskName := run.TaskName
	// Omitted params stay omitted, rather than picking up their default again.
	var params map[string]*string
	if task := m.taskDisplayByName(taskName); task != nil {
		params = model.SuppliedFromResolved(task.Parameters, run.Params)
	}
	return m.showConfirmDialog(
		"Retry Run",
		fmt.Sprintf("Retry '%s'?", taskName),
		m.streams.TriggerRun(taskName, params, true),
	)
}

func (m Model) handleTriggerRun(msg uikit.TriggerRunMsg) (tea.Model, tea.Cmd) {
	action := "Triggered run for"
	if msg.Retry {
		action = "Retried run for"
	}
	m.logActionResult(action, msg.TaskName, msg.Err)
	if msg.Err != nil {
		// Concurrency limit or another error: close the exec view.
		if m.execView != nil {
			m.closeExecView()
		}
		return m, m.dialogs.FlashError("Run failed: "+msg.Err.Error(), flashLong)
	}
	if msg.Run != nil {
		verb := "Started run for " + msg.TaskName
		if msg.Retry {
			verb = "Retried run for " + msg.TaskName
		}
		return m, tea.Batch(m.openExecView(msg.Run), m.dialogs.Flash(verb, flashResult))
	}
	return m, nil
}

func (m *Model) handleStopRun(msg uikit.StopRunMsg) tea.Cmd {
	m.logActionResult("Stopped run for", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m.dialogs.FlashError("Stop failed: "+msg.Err.Error(), flashLong)
	}
	return nil
}

func (m Model) handleDeleteRun(msg uikit.DeleteRunMsg) (tea.Model, tea.Cmd) {
	m.logActionResult("Deleted run for", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Delete failed: "+msg.Err.Error(), flashLong)
	}
	if m.currentRun() != nil && m.execView.Run.ID == msg.RunID {
		m.closeExecView()
	}
	fetch := m.fetchExecWindow()
	undo := m.streams.RestoreRuns(model.RunSelector{IDs: []string{msg.RunID}})
	return m, tea.Batch(fetch, m.dialogs.FlashUndo("Deleted run", undo, flashLong))
}

func (m Model) handleBulkAction(msg uikit.BulkActionMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		return m, m.dialogs.FlashError(msg.Action+" failed: "+msg.Err.Error(), flashLong)
	}
	cmds := []tea.Cmd{m.fetchExecWindow()}
	summary := msg.Action + " " + textutil.Count(msg.Affected, "run", "runs")
	cmds = append(cmds, m.dialogs.Flash(summary, flashResult))
	return m, tea.Batch(cmds...)
}

// handleBulkDeleteResult offers an undo only for explicit IDs. Restoring a
// MatchAll filter could revive runs that were deleted before this action.
func (m Model) handleBulkDeleteResult(msg uikit.BulkDeleteResultMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Delete failed: "+msg.Err.Error(), flashLong)
	}
	cmds := []tea.Cmd{m.fetchExecWindow()}
	label := "Deleted " + textutil.Count(msg.Affected, "run", "runs")
	if !msg.Restore.MatchAll && msg.Affected > 0 {
		undo := m.streams.RestoreRuns(msg.Restore)
		cmds = append(cmds, m.dialogs.FlashUndo(label, undo, flashLong))
	} else {
		cmds = append(cmds, m.dialogs.Flash(label, flashResult))
	}
	return m, tea.Batch(cmds...)
}

// handleSchedulePause flips the header at once; a fetch then picks up the daemon's
// pausedAt.
func (m Model) handleSchedulePause(msg uikit.SchedulePauseMsg) (tea.Model, tea.Cmd) {
	verb, failed := "Resumed", "Resume failed: "
	if msg.Paused {
		verb, failed = "Paused", "Pause failed: "
	}
	m.logActionResult(verb+" schedule of", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.FlashError(failed+msg.Err.Error(), flashLong)
	}
	paused := maps.Clone(m.info.PausedTasks)
	if paused == nil {
		paused = make(map[string]time.Time)
	}
	if msg.Paused {
		paused[msg.TaskName] = time.Now()
	} else {
		delete(paused, msg.TaskName)
	}
	m.info.PausedTasks = paused
	m.recalcExecListHeight() // the paused notice can add or drop a header row
	undo := m.streams.SetSchedulePaused(msg.TaskName, !msg.Paused)
	label := fmt.Sprintf("%s the schedule of '%s' · press u to undo", verb, msg.TaskName)
	return m, tea.Batch(m.streams.FetchTaskState(), m.dialogs.FlashUndo(label, undo, flashLong))
}

func (m Model) handleRestartService(msg uikit.RestartServiceMsg) (tea.Model, tea.Cmd) {
	m.logActionResult("Restarted service", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Restart failed: "+msg.Err.Error(), flashLong)
	}
	m.setServiceStopped(msg.TaskName, false)
	if m.currentRun() == nil || m.execView.Run.TaskName != msg.TaskName {
		return m, nil
	}
	// The open run is a pre-restart instance, now dead. Switch to the fresh one when
	// it already runs, else to the parent screen, where the SSE auto-open follows it.
	oldID := m.execView.Run.ID
	m.closeExecView()
	if run := m.execWindow.LatestRunning(msg.TaskName); run != nil && run.ID != oldID && m.isSingleInstanceService(msg.TaskName) {
		return m, m.openExecView(run)
	}
	return m, nil
}

func (m Model) handleStopService(msg uikit.StopServiceMsg) (tea.Model, tea.Cmd) {
	m.logActionResult("Stopped service", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Stop failed: "+msg.Err.Error(), flashLong)
	}
	m.setServiceStopped(msg.TaskName, true)
	if m.currentRun() != nil && m.execView.Run.TaskName == msg.TaskName {
		m.execView.SetServiceStopped(true)
	}
	return m, nil
}

// setServiceStopped is ahead of the next /api/tasks poll, so a run opened in
// between shows the right action.
func (m *Model) setServiceStopped(taskName string, stopped bool) {
	if !stopped {
		delete(m.info.StoppedServices, taskName)
		return
	}
	if m.info.StoppedServices == nil {
		m.info.StoppedServices = make(map[string]bool)
	}
	m.info.StoppedServices[taskName] = true
}
