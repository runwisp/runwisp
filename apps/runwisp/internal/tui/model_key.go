// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/home"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logfind"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/notifications"
)

// keyHandlerFn processes a key event. handled=false delegates the key to the
// focused sub-component; a cmd returned with it runs before the delegation's.
type keyHandlerFn func(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool)

var globalKeyHandlers = map[string]keyHandlerFn{
	keyCtrlC:    handleKeyQuit,
	"q":         handleKeyQuit,
	"n":         handleKeyN,
	"N":         handleKeyPrevMatch,
	"ctrl+f":    handleKeyFind,
	"a":         handleKeyA,
	"esc":       handleKeyEsc,
	"backspace": handleKeyBackspace,
	"f":         handleKeyF,
	"left":      handleKeyLeft,
	"h":         handleKeyLeft,
	"right":     handleKeyRight,
	"l":         handleKeyRight,
	"enter":     handleKeyEnter,
	"r":         handleKeyR,
	"R":         handleKeyR,
	"i":         handleKeyI,
	"p":         handleKeyP,
	"u":         handleKeyU,
	"s":         handleKeyS,
	"d":         handleKeyD,
	"D":         handleKeyD,
	"up":        handleKeyUp,
	"k":         handleKeyUp,
	"down":      handleKeyDown,
	"j":         handleKeyDown,
	"c":         handleKeyC,
	"[":         handleKeyPrevAnchor,
	"]":         handleKeyNextAnchor,
	"?":         handleKeyHelp,
	"w":         handleKeyW,
	"`":         handleKeyDebug,
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.logSearch != nil {
		return m.handleLogSearchKey(msg)
	}
	if m.findTakesKey(msg) {
		return m.handleLogFindKey(msg)
	}
	if m.sidebar.Filtering() {
		return m.handleSidebarFilterKey(msg)
	}
	if m.chatFocused() {
		if cmd, handled := m.execView.Chat.HandleKey(msg); handled {
			return m, cmd
		}
	}
	if newM, cmd, handled := m.handleFocusedListKey(msg); handled {
		return newM, cmd
	}
	if handler, ok := globalKeyHandlers[msg.String()]; ok {
		newM, cmd, handled := handler(m, msg)
		if handled {
			return newM, cmd
		}
		m = newM
	}
	return m.delegateKeyToFocusedView(msg)
}

// chatFocused: a chat shows, and focus is neither in the sidebar nor the header.
func (m *Model) chatFocused() bool {
	return m.execView != nil && m.execView.ShowsChat() &&
		m.panelFocus == uikit.PanelMain && m.execView.HeaderFocus == execlist.HeaderFocusNone
}

func (m *Model) chatWriting() bool { return m.chatFocused() && m.execView.Chat.Writing() }

func handleKeyC(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil || m.execView.Chat == nil {
		return m, nil, false
	}
	m.toggleChatLog()
	return m, nil, true
}

func (m *Model) toggleChatLog() {
	m.execView.ShowLog = !m.execView.ShowLog
	if m.execView.ShowsChat() {
		m.setLogFind(nil)
	}
}

// handleFocusedListKey gives the focused dashboard or run list, and `/`, first
// claim on a key, ahead of the global shortcuts.
func (m Model) handleFocusedListKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd, bool) {
	if m.dashboardFocused() {
		if newM, cmd, handled := m.handleDashboardKey(msg); handled {
			return newM, cmd, true
		}
	}
	if msg.String() == "/" {
		if newM, cmd, handled := m.handleSlashKey(); handled {
			return newM, cmd, true
		}
	}
	if m.runListFocused() {
		return m.handleRunListSelectionKey(msg)
	}
	return m, nil, false
}

func (m Model) handleSlashKey() (tea.Model, tea.Cmd, bool) {
	if m.panelFocus == uikit.PanelSidebar {
		m.sidebar.StartFilter()
		return m, nil, true
	}
	if m.canOpenLogSearch() {
		return m.openLogSearch(), nil, true
	}
	return m, nil, false
}

func (m Model) delegateKeyToFocusedView(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch page := m.sidebar.ActivePage(); {
	case m.panelFocus == uikit.PanelSidebar:
		prevTask := m.sidebar.ActiveTask()
		m.sidebar.Update(msg)
		return m, m.applySidebarSelectionChange(page, prevTask)
	case m.execView != nil:
		m.execView.Update(msg)
		return m, m.maybeLoadOlderLogs()
	case page == uikit.PageInfo:
		m.infoView.Update(msg)
	case page == uikit.PageSettings:
		if m.settings.Update(msg) {
			return m, m.applySettings()
		}
	case page == uikit.PageDebug:
		m.debugView.Update(msg)
	case m.listPage():
		return m, tea.Batch(delegateToExecList(&m, msg)...)
	}
	return m, nil
}

func delegateToExecList(m *Model, msg tea.KeyPressMsg) []tea.Cmd {
	m.execList.Update(msg)
	if m.execList.NeedsFetch() {
		return []tea.Cmd{m.fetchExecWindow()}
	}
	return nil
}

func handleKeyQuit(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	cmd := m.requestQuit()
	return m, cmd, true
}

func handleKeyHelp(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	m.dialogs.Show(dlgHelp, &HelpDialog{readOnly: m.readOnly})
	return m, nil, true
}

// handleKeyW lists the config warnings on Home. Elsewhere, or with none to show,
// it falls through.
func handleKeyW(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil && m.sidebar.ActivePage() == uikit.PageHome && len(m.info.ConfigWarnings) > 0 {
		m.showConfigWarnings()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyN(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView != nil && m.logFind != nil {
		return m, m.logFind.Next(), true
	}
	if m.execView == nil {
		return m, m.selectPage(uikit.PageNotifications, ""), true
	}
	return m, nil, false
}

// handleKeyDebug toggles the Debug page, which stays out of the sidebar until
// first opened. From Debug it returns to the page it came from.
func handleKeyDebug(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.sidebar.ActivePage() == uikit.PageDebug && m.execView == nil {
		return m, m.selectPage(m.debugBack.page, m.debugBack.task), true
	}
	m.debugBack.page, m.debugBack.task = m.sidebar.ActivePage(), m.sidebar.ActiveTask()
	m.sidebar.ShowDebug()
	return m, m.selectPage(uikit.PageDebug, ""), true
}

// handleKeyA marks every notification read. Off the Notifications page it falls
// through, so `a` stays free for sub-components.
func handleKeyA(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.notificationsFocused() && !m.readOnly {
		return m, m.markAllNotificationsRead(), true
	}
	return m, nil, false
}

func handleKeyEsc(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	// With a find active, esc goes back to editing the query; esc there
	// clears the find (handleLogFindKey), and the next esc goes back as usual.
	if m.execView != nil && m.logFind != nil {
		return m, m.logFind.Edit(), true
	}
	if m.execView != nil {
		return handleKeyBackspace(m, msg)
	}
	if m.panelFocus == uikit.PanelMain {
		m.focusSidebar()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyBackspace(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView != nil {
		if m.execView.Fullscreen() {
			m.execView.ToggleFullscreen()
			m.updateLayout()
			return m, nil, true
		}
		m.closeExecView()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyF(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView != nil {
		m.execView.ToggleFullscreen()
		if m.execView.Fullscreen() {
			m.panelFocus = uikit.PanelMain
			m.execView.SetFocused(true)
		}
		m.updateLayout()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyLeft(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil {
		return handleKeyLeftNoExecView(m)
	}
	if m.execView.Fullscreen() {
		return m, nil, false
	}
	if isAtExecViewLeftEdge(m.execView) {
		m.focusSidebar()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyLeftNoExecView(m Model) (Model, tea.Cmd, bool) {
	if m.dashboardFocused() && m.dashboard.MoveDir(dashboard.DirLeft) {
		return m, nil, true
	}
	if m.panelFocus == uikit.PanelMain && m.sidebar.ActivePage() == uikit.PageDebug && m.debugView.pane.HScroll > 0 {
		return m, nil, false
	}
	m.focusSidebar()
	return m, nil, true
}

func isAtExecViewLeftEdge(ev *execlist.ExecView) bool {
	return ev.HeaderFocus == execlist.HeaderFocusBack ||
		ev.HeaderFocus == execlist.HeaderFocusStarted ||
		(ev.HeaderFocus == execlist.HeaderFocusNone && (ev.ShowsChat() || ev.Pane.HScroll <= 0))
}

func handleKeyRight(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil {
		if m.dashboardFocused() {
			m.dashboard.MoveDir(dashboard.DirRight)
			return m, nil, true
		}
		if m.panelFocus == uikit.PanelMain && m.sidebar.ActivePage() == uikit.PageDebug {
			return m, nil, false
		}
		m.focusMainPanel()
		return m, nil, true
	}
	if m.execView.Fullscreen() {
		return m, nil, false
	}
	if m.panelFocus == uikit.PanelSidebar {
		m.focusMainPanel()
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyEnter(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.notificationsFocused() {
		return handleKeyEnterNotifications(m)
	}
	if m.panelFocus == uikit.PanelSidebar && m.sidebar.VersionFocused() {
		m.dialogs.Show(dlgNewRelease, NewNewReleaseDialog(m.info.Version, m.sidebar.LatestVersion()))
		return m, nil, true
	}
	if m.execView != nil && m.panelFocus == uikit.PanelMain && m.execView.HeaderFocus != execlist.HeaderFocusNone {
		return handleKeyEnterHeader(m)
	}
	if m.panelFocus == uikit.PanelMain && m.execView == nil {
		return handleKeyEnterMainPanel(m)
	}
	if newM, cmd, handled := m.openCursorFrameHistory(); handled {
		return newM, cmd, true
	}
	if m.panelFocus == uikit.PanelSidebar && m.execView != nil {
		m.closeExecView()
		return m, nil, false
	}
	return m, nil, false
}

func handleKeyEnterNotifications(m Model) (Model, tea.Cmd, bool) {
	sel := m.notifications.Selected()
	if sel != nil && sel.RunID != "" {
		return m, m.openRunByID(sel.RunID), true
	}
	return m, nil, true
}

func handleKeyEnterHeader(m Model) (Model, tea.Cmd, bool) {
	return m, m.activateHeader(m.execView.HeaderFocus), true
}

// paneAnchorNavActive: the log pane is focused, no header item is selected, and
// the view isn't fullscreen, so the gutter markers are visible.
func (m Model) paneAnchorNavActive() bool {
	return m.execView != nil &&
		!m.execView.Fullscreen() &&
		!m.execView.ShowsChat() &&
		m.panelFocus == uikit.PanelMain &&
		m.execView.HeaderFocus == execlist.HeaderFocusNone
}

// These move the anchor cursor to the previous or next line with frame history.
// They fall through without anchors, so `[` and `]` stay free elsewhere.
func handleKeyPrevAnchor(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	return handleAnchorNav(m, -1)
}

func handleKeyNextAnchor(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	return handleAnchorNav(m, 1)
}

func handleAnchorNav(m Model, dir int) (Model, tea.Cmd, bool) {
	if !m.paneAnchorNavActive() || !m.execView.Pane.HasAnchors() {
		return m, nil, false
	}
	m.execView.Pane.MoveCursorToAnchor(dir)
	return m, nil, true
}

// openCursorFrameHistory returns false when the cursor isn't on an anchor, so
// Enter falls through to its other meanings.
func (m Model) openCursorFrameHistory() (Model, tea.Cmd, bool) {
	if !m.paneAnchorNavActive() {
		return m, nil, false
	}
	lineNum, _, ok := m.execView.Pane.CursorAnchor()
	if !ok {
		return m, nil, false
	}
	committed := ""
	if idx := m.execView.Pane.Cursor; idx >= 0 && idx < len(m.execView.Pane.Lines) {
		committed = m.execView.Pane.Lines[idx].Text
	}
	cmd := m.streams.FetchLineHistory(m.execView.Run.ID, lineNum, committed)
	return m, cmd, true
}

func handleKeyEnterMainPanel(m Model) (Model, tea.Cmd, bool) {
	if m.starFocused {
		return m, starCmd(m.star), true
	}
	if m.homeCursor >= 0 {
		return m, m.activateHomeField(), true
	}
	if !m.listPage() {
		return m, nil, false
	}
	if run := m.execList.SelectedRun(); run != nil {
		return m, m.openExecView(run), true
	}
	return m, nil, false
}

func handleKeyR(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.readOnly {
		// Every r/R action writes: run, retry, restart, reload, mark read.
		return m, nil, true
	}
	if m.notificationsFocused() {
		return m, m.toggleSelectedNotificationRead(), true
	}
	if msg.String() == "R" {
		return m, m.reloadConfig(), true
	}
	if m.execView != nil {
		return handleKeyRExecView(m)
	}
	return m, m.triggerRun(m.resolveTaskName()), true
}

func handleKeyRExecView(m Model) (Model, tea.Cmd, bool) {
	switch action := m.execView.Action(); action {
	case execlist.ActionRetry, execlist.ActionRestartService:
		return m, m.runExecAction(action), true
	}
	return m, nil, true
}

// handleKeyU fires the undo of the toast that is showing. Without one it falls
// through, so `u` stays free for sub-components.
func handleKeyU(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if cmd := m.dialogs.TakeUndo(); cmd != nil {
		return m, cmd, true
	}
	return m, nil, false
}

// handleKeyI inspects the open run, else the focused task. With neither it falls
// through.
func handleKeyI(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.currentRun() != nil {
		d := NewRunDetailDialog(m.execView.Run, m.execView.TaskIsService, m.execView.InstanceCount)
		d.loc = m.loc
		if task := m.taskDisplayByName(m.execView.Run.TaskName); task != nil {
			d.outputRedirect = task.OutputRedirect
		}
		m.dialogs.Show(dlgRunDetail, d)
		return m, nil, true
	}
	taskName := m.inspectTaskName()
	if taskName == "" {
		return m, nil, false
	}
	task := m.taskDisplayByName(taskName)
	d := NewTaskDetailDialog(taskName, task)
	d.command = m.info.TaskCommands[taskName]
	d.paused = m.isPaused(taskName)
	d.nextRun = m.nextRun(taskName)
	d.loc = m.taskLoc(task)
	m.dialogs.Show(dlgTaskDetail, d)
	return m, m.streams.FetchTaskSummary(taskName), true
}

// handleKeyP pauses or resumes the schedule of the task `i` would inspect.
// Services and tasks without cron fall through. A locked or held task still
// reaches the daemon, whose refusal names the reason.
func handleKeyP(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	name := m.inspectTaskName()
	task := m.taskDisplayByName(name)
	if m.readOnly || task == nil || task.Kind.IsService() || task.Cron == "" {
		return m, nil, false
	}
	return m, m.streams.SetSchedulePaused(name, !m.isPaused(name)), true
}

// inspectTaskName follows the cursor while the sidebar is focused, even before
// the task is selected; otherwise it is the focused task.
func (m Model) inspectTaskName() string {
	if m.execView == nil && m.panelFocus == uikit.PanelSidebar {
		return m.sidebar.CursorTaskName()
	}
	return m.focusedTaskName()
}

func handleKeyS(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView != nil {
		switch action := m.execView.Action(); action {
		case execlist.ActionStop, execlist.ActionStopService:
			return m, m.runExecAction(action), true
		}
		return m, nil, true
	}
	if m.taskHeader(m.resolveTaskName()).Offers(home.TaskButtonStop) {
		return m, m.confirmStopService(m.resolveTaskName()), true
	}
	return m, nil, false
}

func handleKeyD(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil || m.execView.Fullscreen() {
		return m, nil, false
	}
	if msg.String() == "D" {
		return m, m.deleteCurrentRun(), true
	}
	return m, m.downloadExecLog(), true
}

func handleKeyUp(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.notificationsFocused() {
		if m.notifications.MoveCursor(-1) {
			return m, nil, true
		}
		m.notifications.BumpBoundaryFlash()
		return m, notifications.ScheduleFlashClear(), true
	}
	if m.panelFocus == uikit.PanelMain && m.onDashboard() {
		return handleKeyUpHome(m)
	}
	return m, nil, false
}

// handleKeyUpHome walks up the dashboard's rows, then the header fields, then the
// Star button when the panel fits it.
func handleKeyUpHome(m Model) (Model, tea.Cmd, bool) {
	if m.starFocused {
		return m, nil, true
	}
	if m.homeCursor < 0 && m.dashboard.MoveDir(dashboard.DirUp) {
		return m, nil, true
	}
	fields := home.Fields(m.info, m.hasLaunchTicket())
	switch {
	case m.homeCursor < 0 && len(fields) > 0:
		m.focusHomeField(len(fields) - 1)
		return m, nil, true
	case m.homeCursor > 0:
		m.homeCursor--
		return m, nil, true
	case home.StarButtonFits(m.pageWidth(), m.star):
		m.focusStar()
		return m, nil, true
	}
	return m, nil, m.homeCursor == 0
}

func handleKeyDown(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.notificationsFocused() {
		if m.notifications.MoveCursor(1) {
			return m, nil, true
		}
		m.notifications.BumpBoundaryFlash()
		return m, notifications.ScheduleFlashClear(), true
	}
	if m.panelFocus == uikit.PanelMain && m.execView == nil && (m.homeCursor >= 0 || m.starFocused) {
		return handleKeyDownHome(m)
	}
	if m.dashboardFocused() {
		m.dashboard.MoveDir(dashboard.DirDown)
		return m, nil, true
	}
	return m, nil, false
}

func handleKeyDownHome(m Model) (Model, tea.Cmd, bool) {
	fields := home.Fields(m.info, m.hasLaunchTicket())
	m.starFocused = false
	if m.homeCursor < len(fields)-1 {
		m.homeCursor++
	} else {
		m.homeCursor = -1
		m.dashboard.FocusFirst()
	}
	return m, nil, true
}

// canOpenLogSearch: log search needs a task in scope, from an exec view or the
// sidebar.
func (m Model) canOpenLogSearch() bool {
	if m.currentRun() != nil {
		return true
	}
	return m.sidebar.ActiveTask() != ""
}

// focusedTaskName prefers an open exec view's task over the sidebar selection. ""
// when no task is in focus.
func (m Model) focusedTaskName() string {
	if m.currentRun() != nil {
		return m.execView.Run.TaskName
	}
	if m.onDashboard() {
		return m.dashboardTask()
	}
	return m.sidebar.ActiveTask()
}

func (m Model) openLogSearch() Model {
	taskName := m.focusedTaskName()
	if taskName == "" {
		return m
	}
	ls := logsearch.New(m.streams.client, taskName)
	m.logSearch = &ls
	return m
}

// runListFocused: a run list is focused with no exec view open. Only then do the
// multi-select keys apply.
func (m Model) runListFocused() bool {
	return m.execView == nil &&
		m.panelFocus == uikit.PanelMain &&
		m.listPage()
}

// handleRunListSelectionKey routes the multi-select keys of the focused run list.
// Keys it doesn't own return handled=false.
func (m Model) handleRunListSelectionKey(msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.readOnly {
		// A selection only exists to delete, cancel or rerun.
		return m, nil, false
	}
	if msg.Code == tea.KeySpace {
		m.execList.ToggleSelectCursor()
		return m, nil, true
	}
	switch msg.String() {
	case "shift+up":
		m.execList.ExtendSelection(-1)
		return m, nil, true
	case "shift+down":
		m.execList.ExtendSelection(1)
		return m, nil, true
	}
	if msg.String() == "a" {
		if m.execList.TotalCount() == 0 {
			return m, nil, false
		}
		m.execList.SelectAllMatching()
		return m, nil, true
	}
	if !m.execList.SelectionActive() {
		return m, nil, false
	}
	switch msg.String() {
	case "esc":
		m.execList.ClearSelection()
		return m, nil, true
	case "d", "D":
		return m, m.applyToSelection(m.streams.DeleteRuns), true
	case "c":
		return m, m.applyToSelection(m.streams.CancelRuns), true
	case "e":
		return m, m.applyToSelection(m.streams.RerunRuns), true
	}
	return m, nil, false
}

// applyToSelection clears the multi-selection and hands its selector to act.
func (m *Model) applyToSelection(act func(model.RunSelector) tea.Cmd) tea.Cmd {
	sel, ok := m.execList.SelectionSelector()
	if !ok {
		return nil
	}
	m.execList.ClearSelection()
	return act(sel)
}

// handleSidebarFilterKey types every printable character into the filter, so `q`
// filters rather than quitting. ctrl+c still quits.
func (m Model) handleSidebarFilterKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyCtrlC:
		cmd := m.requestQuit()
		return m, cmd
	case "esc":
		m.sidebar.StopFilter()
		return m, nil
	case "enter":
		prevPage := m.sidebar.ActivePage()
		prevTask := m.sidebar.ActiveTask()
		m.sidebar.SelectFilterCursor()
		return m, m.applySidebarSelectionChange(prevPage, prevTask)
	case "up":
		m.sidebar.MoveCursor(-1)
		return m, nil
	case "down":
		m.sidebar.MoveCursor(1)
		return m, nil
	case "pgup":
		m.sidebar.PageCursor(-1)
		return m, nil
	case "pgdown":
		m.sidebar.PageCursor(1)
		return m, nil
	}
	m.sidebar.FilterKey(msg)
	return m, nil
}

func (m Model) handleLogSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "esc" {
		m.logSearch = nil
		return m, nil
	}
	newLS, cmd := m.logSearch.Update(msg)
	m.logSearch = &newLS
	return m, cmd
}

func handleKeyPrevMatch(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView != nil && m.logFind != nil {
		return m, m.logFind.Prev(), true
	}
	return m, nil, false
}

// handleKeyFind opens the find bar, or puts the cursor back in an active one.
func handleKeyFind(m Model, msg tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.execView == nil || m.execView.ShowsChat() || m.panelFocus == uikit.PanelSidebar {
		return m, nil, false
	}
	if m.logFind != nil {
		return m, m.logFind.Edit(), true
	}
	ev := m.execView
	lf := logfind.New(m.streams.client, ev.Run.TaskName, ev.Run.ID)
	m.setLogFind(&lf)
	return m, nil, true
}

// findTakesKey: every key but ctrl+c while the query is edited, and
// home/end/pgup/pgdown whenever a find is active.
func (m Model) findTakesKey(msg tea.KeyPressMsg) bool {
	if m.logFind == nil {
		return false
	}
	switch msg.String() {
	case keyCtrlC:
		return false
	case "home", "end", "pgup", "pgdown":
		return true
	}
	return m.logFind.Editing()
}

func (m Model) handleLogFindKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "esc" {
		m.setLogFind(nil)
		return m, nil
	}
	newLF, cmd := m.logFind.Update(msg)
	m.setLogFind(&newLF)
	return m, cmd
}

// handleLogSearchSelect opens the hit's run and records the line the pane should
// land on once its buffer is ready.
func (m Model) handleLogSearchSelect(msg logsearch.SelectMsg) (tea.Model, tea.Cmd) {
	m.logSearch = nil
	m.pendingHighlight = msg.Line
	m.pendingHighlightRun = msg.RunID
	if m.currentRun() != nil && m.execView.Run.ID == msg.RunID {
		// Already open: jump now, or page older lines in towards the hit.
		m.execView.ShowLog = true
		return m, m.resolvePendingHighlight(msg.RunID)
	}
	return m, m.openRunByID(msg.RunID)
}
