// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
)

// coalesceInterval bounds how often a burst of non-input messages (log lines,
// SSE events, mouse motion/wheel) forces a full view rebuild (~60fps). Bubble
// Tea rebuilds the view after every message, so without this a chatty log
// stream or a trackpad flood rebuilds the whole screen many times per frame.
const coalesceInterval = 16 * time.Millisecond

// coalesceFlushMsg ends a coalesce window and forces the next frame to rebuild.
type coalesceFlushMsg struct{}

// coalesced throttles full view rebuilds to ~60fps without adding input latency.
// The first event after an idle gap (≥ coalesceInterval since the last frame)
// rebuilds immediately, so a lone scroll notch or log line paints at once. Events
// arriving inside that window reuse the cached frame and arm a single trailing
// rebuild tick, so a momentum flood rebuilds ~60×/s instead of per-event. State
// changes from every event are applied regardless; only the redundant rebuilds
// are dropped.
func (m Model) coalesced(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	if now := time.Now(); now.Sub(m.lastRenderAt) >= coalesceInterval {
		// Idle long enough — render this event now for instant feedback.
		m.lastRenderAt = now
		return m, cmd
	}
	m.coalesce = true
	if m.flushPending {
		return m, cmd
	}
	m.flushPending = true
	tick := tea.Tick(coalesceInterval, func(time.Time) tea.Msg { return coalesceFlushMsg{} })
	if cmd == nil {
		return m, tick
	}
	return m, tea.Batch(cmd, tick)
}

// handleMouse processes mouse clicks and motion on sidebar, Run Now button, and exec list.
func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	x, y := msg.Mouse().X, msg.Mouse().Y
	m.mouse.hoverX = x
	m.mouse.hoverY = y
	m.updateHoverState(x, y)

	switch msg := msg.(type) {
	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		switch msg.Button {
		case tea.MouseWheelUp:
			cmd = m.scrollWheelUp(x)
		case tea.MouseWheelDown:
			cmd = m.scrollWheelDown(x)
		}
		return m, cmd
	case tea.MouseMotionMsg:
		// Hover-only; Update coalesces the frame.
		return m, nil
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
	default:
		return m, nil
	}

	if x < uikit.SidebarWidth {
		if m.sidebar.VersionRowAt(y) {
			m.sidebar.FocusVersion()
			m.dialogs.Show(dlgNewRelease, NewNewReleaseDialog(m.info.Version, m.sidebar.LatestVersion()))
			return m, m.focusSidebar()
		}
		prevPage := m.sidebar.ActivePage()
		prevTask := m.sidebar.ActiveTask()
		m.sidebar.HandleClick(y)
		focusCmd := m.focusSidebar()
		if cmd := m.applySidebarSelectionChange(prevPage, prevTask); cmd != nil {
			return m, tea.Batch(focusCmd, cmd)
		}
		return m, focusCmd
	}

	return m.handleMainPanelClick(x, y)
}

func (m *Model) scrollWheelUp(x int) tea.Cmd {
	if m.execView != nil && m.execView.ShowsChat() {
		m.execView.Chat.Wheel(-1)
		return nil
	}
	if m.execView != nil {
		m.execView.Pane.ScrollUp(3)
		m.execView.HeaderFocus = execlist.HeaderFocusNone
		// Reaching the top by wheel must page in older lines like the keys do.
		return m.maybeLoadOlderLogs()
	}
	if m.sidebar.ActivePage() == uikit.PageNotifications && x >= uikit.SidebarWidth {
		m.notifications.MoveCursor(-3)
		return nil
	}
	if m.sidebar.ActivePage() == uikit.PageInfo && x >= uikit.SidebarWidth {
		m.infoView.ScrollUp(3)
		return nil
	}
	if m.sidebar.ActivePage() == uikit.PageDebug && x >= uikit.SidebarWidth {
		m.debugView.ScrollUp(3)
		return nil
	}
	if m.onDashboard() {
		m.dashboard.ScrollBy(-3)
		return nil
	}
	m.execList.ScrollBy(-3)
	if m.execList.NeedsFetch() {
		return m.fetchExecWindow()
	}
	return nil
}

func (m *Model) scrollWheelDown(x int) tea.Cmd {
	if m.execView != nil && m.execView.ShowsChat() {
		m.execView.Chat.Wheel(1)
		return nil
	}
	if m.execView != nil {
		m.execView.Pane.ScrollDown(3)
		m.execView.HeaderFocus = execlist.HeaderFocusNone
		return nil
	}
	if m.sidebar.ActivePage() == uikit.PageNotifications && x >= uikit.SidebarWidth {
		m.notifications.MoveCursor(3)
		return nil
	}
	if m.sidebar.ActivePage() == uikit.PageInfo && x >= uikit.SidebarWidth {
		m.infoView.ScrollDown(3)
		return nil
	}
	if m.sidebar.ActivePage() == uikit.PageDebug && x >= uikit.SidebarWidth {
		m.debugView.ScrollDown(3)
		return nil
	}
	if m.onDashboard() {
		m.dashboard.ScrollBy(3)
		return nil
	}
	m.execList.ScrollBy(3)
	if m.execList.NeedsFetch() {
		return m.fetchExecWindow()
	}
	return nil
}

func (m Model) handleMainPanelClick(x, y int) (tea.Model, tea.Cmd) {
	if m.execView != nil {
		return m.handleExecViewClick(x, y)
	}
	switch m.sidebar.ActivePage() {
	case uikit.PageHome:
		return m.handleHomePageClick(x, y)
	case uikit.PageRuns:
		return m.handleExecListClick(y, m.focusMainPanel())
	case uikit.PageNotifications:
		return m.handleNotificationsClick(y)
	}
	return m, nil
}

// handleNotificationsClick focuses the notification under the pointer; a
// double-click opens its run.
func (m Model) handleNotificationsClick(y int) (tea.Model, tea.Cmd) {
	focusCmd := m.focusMainPanel()
	if m.notifications.SelectAt(y) && m.detectDoubleClick(y) {
		newM, cmd, _ := handleKeyEnterNotifications(m)
		return newM, tea.Batch(focusCmd, cmd)
	}
	return m, focusCmd
}

func (m Model) handleHomePageClick(x, y int) (tea.Model, tea.Cmd) {
	if name := m.sidebar.ActiveTask(); name != "" {
		if y == m.layout.taskBtnY {
			// The buttons belong to the header's task, not to wherever the
			// sidebar cursor happens to sit (resolveTaskName's pick).
			switch m.taskHeader(name).ButtonAt(x-m.contentLeft(), m.contentWidth()) {
			case home.TaskButtonRun:
				return m, m.triggerRun(name)
			case home.TaskButtonStop:
				return m, m.confirmStopService(name)
			case home.TaskButtonPause:
				return m, m.streams.SetSchedulePaused(name, !m.isPaused(name))
			}
		}
	} else {
		// The header strip scrolls with the dashboard: hit-test content lines.
		cy := y + m.dashboard.Scroll()
		if cy == home.StarButtonY && home.StarButtonAt(x-m.contentLeft(), m.pageWidth(), m.star) {
			return m, starCmd(m.star)
		}
		if cy == home.NoticesY && home.WarningsNoticeAt(m.info, x-m.contentLeft()) {
			m.showConfigWarnings()
			return m, nil
		}
		fields := home.Fields(m.info, m.hasLaunchTicket())
		fieldIdx := cy - m.layout.homeFieldsY
		if fieldIdx >= 0 && fieldIdx < len(fields) {
			focusCmd := m.focusHomeField(fieldIdx)
			if m.detectDoubleClick(y) {
				return m, m.activateHomeField()
			}
			return m, focusCmd
		}
		return m.handleDashboardClick(x, y)
	}
	return m.handleExecListClick(y, m.focusMainPanel())
}

// handleDashboardClick focuses the dashboard row under the pointer; a click
// on the row that already has focus, or a double-click, opens it. Tabs and
// links act on the first click, since focusing them alone does nothing.
func (m Model) handleDashboardClick(x, y int) (tea.Model, tea.Cmd) {
	t, ok := m.dashboard.TargetAt(x-m.contentLeft(), y-m.mainHeaderHeight())
	if !ok {
		return m, m.focusMainPanel()
	}
	open := t.Kind == dashboard.TargetTab || t.Kind == dashboard.TargetMore ||
		t.Kind == dashboard.TargetNotifications ||
		m.dashboardFocused() && m.dashboard.IsCurrent(t)
	focusCmd := m.focusMainPanel()
	m.dashboard.Select(t)
	if open || m.detectDoubleClick(y) {
		return m, tea.Batch(focusCmd, m.activateDashboardTarget(t))
	}
	return m, focusCmd
}

func (m Model) handleExecListClick(y int, focusCmd tea.Cmd) (tea.Model, tea.Cmd) {
	localY := y - m.mainHeaderHeight()
	if localY < 0 {
		return m, focusCmd
	}
	if m.execList.HandleClick(localY) && m.detectDoubleClick(y) {
		if run := m.execList.SelectedRun(); run != nil {
			return m, tea.Batch(focusCmd, m.openExecView(run))
		}
	}
	return m, focusCmd
}

// updateHoverState computes hover highlights for all UI zones based on mouse position.
func (m *Model) updateHoverState(x, y int) {
	if x < uikit.SidebarWidth {
		m.sidebar.SetHovered(m.sidebar.RowIndexAt(y))
		m.execList.SetHovered(-1)
		m.dashboard.SetHover(-1, -1)
		m.mouse.homeHover = -1
		if m.execView != nil {
			m.execView.HoveredHeader = execlist.HeaderFocusNone
		}
		return
	}

	m.sidebar.SetHovered(-1)

	// Exec view button hover — use precise X ranges.
	if m.execView != nil {
		m.execView.HoveredHeader = m.execView.HitAt(x, y)
		if m.execView.ShowsChat() {
			_, chatY := m.execView.ChatPos(x, y)
			m.execView.Chat.Hover(chatY)
		}
		m.mouse.homeHover = -1
		return
	}

	m.mouse.homeHover = -1
	m.execList.SetHovered(-1)
	m.dashboard.SetHover(-1, -1)
	localY := y - m.mainHeaderHeight()
	switch {
	case m.onDashboard():
		if i := y + m.dashboard.Scroll() - m.layout.homeFieldsY; i >= 0 && i < len(home.Fields(m.info, m.hasLaunchTicket())) {
			m.mouse.homeHover = i
		}
		m.dashboard.SetHover(x-m.contentLeft(), localY)
	case m.listPage():
		m.execList.SetHoveredFromLocalY(localY)
	}
}

// handleExecViewClick handles clicks on buttons and meta fields inside the exec view.
func (m Model) handleExecViewClick(x, y int) (tea.Model, tea.Cmd) {
	if m.currentRun() == nil {
		return m, nil
	}
	// Clear keyboard header focus on any click.
	m.execView.HeaderFocus = execlist.HeaderFocusNone
	if chatX, chatY := m.execView.ChatPos(x, y); m.execView.ShowsChat() && chatY >= 0 {
		return m, tea.Batch(m.focusMainPanel(), m.execView.Chat.Click(chatX, chatY))
	}

	switch m.execView.HitAt(x, y) {
	case execlist.HeaderFocusBack:
		return m, m.closeExecView()
	case execlist.HeaderFocusID, execlist.HeaderFocusStarted, execlist.HeaderFocusDuration:
		return m, m.dialogs.CopyToClipboard(m.execView.CopyValueFor(m.execView.HitAt(x, y)))
	case execlist.HeaderFocusParams:
		return m, m.showRunParams()
	case execlist.HeaderFocusView:
		newM, cmd, _ := handleKeyC(m, tea.KeyPressMsg{})
		return newM, cmd
	case execlist.HeaderFocusAction:
		if ca, ok := actionConfirm(m.execView.Action()); ok {
			return m, m.confirmAction(ca)
		}
	case execlist.HeaderFocusDelete:
		if m.execView.CanDelete() {
			return m, m.confirmAction(confirmActionDelete)
		}
	}

	return m, nil
}
