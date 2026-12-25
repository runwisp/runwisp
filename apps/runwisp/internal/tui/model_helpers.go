// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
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
