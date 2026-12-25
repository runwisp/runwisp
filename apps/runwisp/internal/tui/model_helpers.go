// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
)

const doubleClickThreshold = 400 * time.Millisecond

func (m *Model) focusSidebar() {
	m.panelFocus = uikit.PanelSidebar
	m.sidebar.SetFocused(true)
	m.execList.SetFocused(false)
	m.homeCursor = -1
	m.starFocused = false
	if m.execView != nil {
		m.execView.SetFocused(false)
	}
}

func (m *Model) focusMainPanel() {
	m.panelFocus = uikit.PanelMain
	m.sidebar.SetFocused(false)
	m.homeCursor = -1
	m.starFocused = false
	m.execList.SetFocused(m.execView == nil && m.listPage())
	if m.onDashboard() {
		if _, ok := m.dashboard.Current(); !ok {
			m.dashboard.FocusFirst()
		}
	}
	if m.execView != nil {
		m.execView.SetFocused(true)
	}
}

func (m *Model) focusHomeField(index int) {
	m.panelFocus = uikit.PanelMain
	m.sidebar.SetFocused(false)
	m.homeCursor = index
	m.starFocused = false
	if index >= 0 {
		m.dashboard.ScrollToTop() // the fields scroll with the dashboard
	}
	m.execList.SetFocused(false)
	if m.execView != nil {
		m.execView.SetFocused(false)
	}
}

func (m *Model) focusStar() {
	m.focusHomeField(-1)
	m.starFocused = true
	m.dashboard.ScrollToTop()
}

func (m *Model) applySidebarSelectionChange(prevPage uikit.Page, prevTask string) tea.Cmd {
	if m.sidebar.ActivePage() == prevPage && m.sidebar.ActiveTask() == prevTask {
		// Re-selecting the task closes its open log and returns to the detail view.
		if m.execView != nil {
			m.closeExecView()
		}
		return nil
	}
	m.homeCursor = -1
	m.starFocused = false
	if m.sidebar.ActivePage() == uikit.PageNotifications {
		m.notifications.CursorToTop()
	}
	m.execList.SetFilter(m.sidebar.ActiveTask())
	m.recalcExecListHeight()

	fetch := m.fetchExecWindow()
	if m.execView != nil {
		m.closeExecView()
	}
	return tea.Batch(fetch, m.autoOpenService(m.sidebar.ActiveTask()))
}

func (m *Model) mainHeaderHeight() int {
	switch {
	case m.sidebar.ActiveTask() != "":
		return m.layout.taskH
	case m.sidebar.ActivePage() == uikit.PageRuns:
		return uikit.TitleBandHeight
	}
	// The dashboard scrolls its header strip with the panels.
	return 0
}

func (m *Model) detectDoubleClick(y int) bool {
	now := time.Now()
	isDoubleClick := y == m.mouse.lastClickY && now.Sub(m.mouse.lastClickTime) < doubleClickThreshold
	m.mouse.lastClickTime = now
	m.mouse.lastClickY = y
	return isDoubleClick
}

func (m *Model) currentRun() *model.Run {
	if m.execView == nil {
		return nil
	}
	return m.execView.Run
}

func (m *Model) showConfirmDialog(title, message string, onConfirm tea.Cmd) tea.Cmd {
	m.dialogs.Show(dlgConfirm, NewConfirmDialog(title, message, onConfirm))
	return nil
}

// showDangerConfirm is for an action that stops, kills or exposes something.
func (m *Model) showDangerConfirm(title, message string, onConfirm tea.Cmd) tea.Cmd {
	m.dialogs.Show(dlgConfirm, NewConfirmDialog(title, message, onConfirm).Danger())
	return nil
}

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
