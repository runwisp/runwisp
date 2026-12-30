// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"maps"
	"net/http"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/chatpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logfind"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
)

const keyCtrlC = "ctrl+c"

// Update routes each message, then decides whether the next frame is rebuilt.
// Direct input paints immediately; everything else is throttled by coalesced.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Reset per message; coalesced sets it again.
	m.coalesce = false
	next, cmd := m.update(msg)
	nm, ok := next.(Model)
	if !ok {
		return next, cmd
	}
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseClickMsg, tea.WindowSizeMsg, coalesceFlushMsg:
		nm.lastRenderAt = time.Now()
		return nm, cmd
	}
	return nm.coalesced(cmd)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if newModel, cmd, intercepted := m.interceptActiveDialog(msg); intercepted {
		return newModel, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.handleWindowSize(msg)
	case tea.MouseMsg:
		return m.handleMouse(msg)
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case uikit.ExecWindowFetchedMsg:
		m.handleExecWindowFetched(msg)
	case uikit.SSEConnectedMsg:
		return m.handleSSEConnected(msg)
	case uikit.SSEEventMsg:
		return m.handleSSEEventMsg(msg)
	case uikit.SSEDisconnectedMsg:
		return m.handleSSEDisconnected(msg)
	case uikit.LogOlderLoadedMsg:
		return m, m.handleLogOlderLoaded(msg)
	case uikit.LogTailLoadedMsg:
		return m.handleLogTailLoaded(msg)
	case uikit.LogStreamConnectedMsg:
		return m.handleLogStreamConnected(msg)
	case uikit.LogStreamMsg:
		return m.handleLogStream(msg)
	case uikit.LogDoneMsg:
		return m.handleLogDone(msg)
	case uikit.DebugLogMsg:
		m.handleDebugLog(msg)
	case uikit.ReconnectLogMsg:
		return m.handleReconnectLog(msg)
	case uikit.LogLineHistoryMsg:
		return m.handleLogLineHistory(msg)
	case uikit.DaemonLogConnectedMsg:
		return m.handleDaemonLogConnected(msg)
	case uikit.DaemonLogLineMsg:
		return m.handleDaemonLogLine(msg)
	case uikit.DaemonLogDisconnectedMsg:
		return m.handleDaemonLogDisconnected()
	case uikit.NotificationUnreadCountMsg:
		m.handleNotificationUnreadCount(msg)
	case uikit.NotificationsLoadedMsg:
		m.handleNotificationsLoaded(msg)
	case uikit.NotificationReadStateMsg:
		m.handleNotificationReadState(msg)
	case uikit.NotificationBoundaryFlashClearedMsg:
		m.notifications.ClearBoundaryFlash()
	case uikit.TriggerRunMsg:
		return m.handleTriggerRun(msg)
	case uikit.StopRunMsg:
		return m, m.handleStopRun(msg)
	case uikit.RestartServiceMsg:
		return m.handleRestartService(msg)
	case uikit.StopServiceMsg:
		return m.handleStopService(msg)
	case uikit.DeleteRunMsg:
		return m.handleDeleteRun(msg)
	case uikit.SchedulePauseMsg:
		return m.handleSchedulePause(msg)
	case uikit.TaskStateMsg:
		if msg.Err == nil {
			m.info.PausedTasks = msg.Paused
			m.recalcExecListHeight() // the paused notice can add or drop a header row
			m.info.TaskUsage = msg.Usage
			m.info.StoppedServices = msg.Stopped
			m.info.TaskCommands = msg.Commands
			m.nextRuns = msg.NextRuns
			m.lastRuns = lastRuns{}
			maps.Copy(m.lastRuns, msg.LastRuns)
			m.lastEnded = lastRuns{}
			maps.Copy(m.lastEnded, msg.LastEnded)
			m.services = msg.Services
			if m.currentRun() != nil {
				m.execView.SetServiceStopped(msg.Stopped[m.execView.Run.TaskName])
			}
		}
	case uikit.BulkActionMsg:
		return m.handleBulkAction(msg)
	case uikit.BulkDeleteResultMsg:
		return m.handleBulkDeleteResult(msg)
	case logsearch.SelectMsg:
		return m.handleLogSearchSelect(msg)
	case logfind.JumpMsg:
		m.pendingHighlight = msg.Line + 1
		m.pendingHighlightRun = msg.RunID
		return m, m.resolvePendingHighlight(msg.RunID)
	case chatpane.TurnMsg:
		return m, m.followTurn(msg)
	case chatpane.OpenLogMsg:
		var cmd tea.Cmd
		if !m.viewingRun(msg.Run.ID) {
			cmd = m.openExecView(&msg.Run)
		}
		m.execView.ShowLog = true
		return m, cmd
	case uikit.TickMsg:
		return m.handleTick()
	case coalesceFlushMsg:
		// The coalesce window elapsed; Update renders this frame fresh.
		m.flushPending = false
	case uikit.BusyTasksMsg:
		return m, m.handleBusyTasks(msg)
	case uikit.QuitMsg:
		return m.handleQuit(msg)
	case uikit.FlashExpiredMsg:
		m.handleFlashExpired()
	case starStateMsg:
		m.handleStarState(msg)
	case uikit.OpenBrowserMsg:
		return m.handleOpenBrowser(msg)
	case uikit.OpenRunMsg:
		return m.handleOpenRun(msg)
	case uikit.SystemStatsMsg:
		m.handleSystemStats(msg)
	case uikit.DaemonInfoMsg:
		return m, m.handleDaemonInfo(msg)
	case uikit.ReloadResultMsg:
		return m.handleReloadResult(msg)
	case uikit.MetricsHistoryMsg:
		m.handleMetricsHistory(msg)
	case uikit.DashboardRunsMsg, uikit.RunActivityMsg, uikit.ActivityRefetchMsg:
		return m, m.handleDashboardMsg(msg)
	case uikit.TaskSummaryMsg:
		m.dialogs.ApplyTaskSummary(msg)
	default:
		// Async results and cursor blinks reach the open overlays here; otherwise they
		// only see key presses.
		cmds := []tea.Cmd{m.updateUnsentChats(msg)}
		if m.execView != nil && m.execView.Chat != nil {
			cmds = append(cmds, m.execView.Chat.Update(msg))
		}
		if m.logSearch != nil {
			newLS, cmd := m.logSearch.Update(msg)
			m.logSearch = &newLS
			cmds = append(cmds, cmd)
		}
		if m.logFind != nil {
			newLF, cmd := m.logFind.Update(msg)
			m.setLogFind(&newLF)
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	}
	return m, nil
}

// interceptActiveDialog gives the topmost dialog first claim on key and mouse
// input; other messages fall through. A dialog's command is returned, never
// invoked here: most make a network call that would freeze the Update loop.
func (m Model) interceptActiveDialog(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	kind, d, ok := m.dialogs.top()
	if !ok {
		return m, nil, false
	}
	if m.dialogs.IsShuttingDown() {
		return m.interceptShuttingDownDialog(msg)
	}
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case keyCtrlC:
			// A second ctrl+c force-quits the UI. An owned daemon still shuts down once the
			// TUI returns.
			if kind == dlgConfirm {
				m.streams.Shutdown()
				m.quitAction = uikit.QuitKeepDaemon
				return m, tea.Quit, true
			}
			m.dialogs.Dismiss(kind)
			return m, m.requestQuit(), true
		case "enter":
			// Enter on a retry's inspector opens the run it retried.
			if rd, isRun := d.(*RunDetailDialog); isRun {
				if runID, hasParent := rd.ParentRef(); hasParent {
					m.dialogs.Dismiss(dlgRunDetail)
					return m, m.openRunByID(runID), true
				}
			}
		}
	case tea.MouseMsg:
	default:
		return m, nil, false
	}
	cmd, closed := d.Update(msg)
	if closed {
		m.dialogs.Dismiss(kind)
	}
	return m, cmd, true
}

func (m *Model) handleNotificationUnreadCount(msg uikit.NotificationUnreadCountMsg) {
	if msg.Err != nil {
		m.debugView.AppendLine("Failed to load unread count: " + msg.Err.Error())
		return
	}
	m.notifications.SetUnread(int(msg.Count))
	m.updateLayout()
}

func (m *Model) handleNotificationsLoaded(msg uikit.NotificationsLoadedMsg) {
	if msg.Err != nil {
		m.debugView.AppendLine("Failed to load notifications: " + msg.Err.Error())
		return
	}
	changed := false
	if msg.Resync {
		changed = m.notifications.SyncHistorical(msg.Items)
	} else {
		changed = m.notifications.LoadHistorical(msg.Items)
	}
	if changed {
		m.updateLayout()
	}
}

func (m Model) handleOpenRun(msg uikit.OpenRunMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		m.debugView.AppendLine(fmt.Sprintf("Failed to load run %s: %s", msg.RunID, msg.Err))
		if apiclient.IsHTTPStatus(msg.Err, http.StatusNotFound) {
			// Nothing left to open, so the attempt acknowledges any notification that points
			// at the run.
			return m, tea.Batch(
				m.markRunNotificationsRead(msg.RunID),
				m.dialogs.FlashError("That run no longer exists (deleted or cleaned up by retention)", flashLong),
			)
		}
		return m, m.dialogs.FlashError("Couldn't open run: "+msg.Err.Error(), flashLong)
	}
	if msg.Run == nil {
		return m, nil
	}
	return m, m.openExecView(msg.Run)
}

func (m *Model) handleNotificationReadState(msg uikit.NotificationReadStateMsg) {
	if msg.Err == nil {
		// Already applied optimistically; the server's event syncs other surfaces.
		return
	}
	verb := "read"
	if !msg.Read {
		verb = "unread"
	}
	m.debugView.AppendLine("Failed to mark notification " + verb + ": " + msg.Err.Error())
	if msg.Read {
		m.notifications.MarkUnreadLocal(msg.ID)
	} else {
		m.notifications.MarkReadLocal(msg.ID, time.Now())
	}
	m.updateLayout()
}

// interceptShuttingDownDialog lets ctrl+c quit without waiting and the spinner
// run; other key and mouse input is swallowed.
func (m Model) interceptShuttingDownDialog(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == keyCtrlC {
			m.streams.Shutdown()
			m.quitAction = uikit.QuitKeepDaemon
			return m, tea.Quit, true
		}
		return m, nil, true
	case spinner.TickMsg:
		return m, m.dialogs.UpdateSpinner(msg), true
	case uikit.ShutdownDoneMsg:
		m.shutdownErr = msg.Err
		return m, tea.Quit, true
	case tea.MouseMsg:
		return m, nil, true
	}
	return m, nil, false
}

func (m *Model) handleWindowSize(msg tea.WindowSizeMsg) {
	m.width = msg.Width
	m.height = msg.Height
	m.ready = true
	m.updateLayout()
}

func (m *Model) handleExecWindowFetched(msg uikit.ExecWindowFetchedMsg) {
	if !m.execWindow.IsCurrent(msg.Gen) {
		return
	}
	m.execWindow.ApplyFetch(msg.Items, msg.Offset, msg.Total)
}

func (m Model) handleOpenBrowser(msg uikit.OpenBrowserMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		m.debugView.AppendLine("Failed to open browser: " + msg.Err.Error())
	}
	if msg.BrowserOpened {
		return m, m.dialogs.Flash("Opened browser", flashShort)
	}
	if msg.URL != "" {
		return m, m.dialogs.CopyToClipboard(msg.URL)
	}
	return m, nil
}

func (m Model) handleTick() (tea.Model, tea.Cmd) {
	m.execWindow.UpdateVisibleTimes(m.execList.Scroll, m.execList.ViewportHeight())
	cmds := []tea.Cmd{m.tickCmd()}
	if m.execList.NeedsFetch() {
		cmds = append(cmds, m.fetchExecWindow())
	}
	if time.Since(m.lastActivityFetch) >= activityRefresh {
		m.lastActivityFetch = time.Now()
		cmds = append(cmds, m.streams.FetchRunActivity())
	}
	if time.Since(m.lastInfoFetch) >= infoPollInterval {
		m.lastInfoFetch = time.Now()
		cmds = append(cmds, m.streams.FetchDaemonInfo(), m.streams.FetchTaskState())
		// Live samples only update stats already loaded, so retry a failed first fetch.
		if !m.dashboard.HasStats() {
			cmds = append(cmds, m.streams.FetchSystemStats())
		}
	}
	if m.sidebar.ActivePage() == uikit.PageNotifications {
		m.notifications.RefreshLabels()
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleQuit(msg uikit.QuitMsg) (tea.Model, tea.Cmd) {
	m.streams.Shutdown()
	m.quitAction = msg.Action
	if msg.Action == uikit.QuitShutdownDaemon && m.shutdownFunc != nil {
		return m, m.startShutdownSpinner()
	}
	return m, tea.Quit
}

func (m *Model) handleFlashExpired() {
	m.dialogs.ClearFlashIfExpired()
}

// followTurn opens the run an agent chat goes on in. For a turn started elsewhere
// it leaves alone an operator reading an older turn or the log.
func (m *Model) followTurn(msg chatpane.TurnMsg) tea.Cmd {
	ev := m.execView
	if ev == nil || ev.Chat == nil || ev.Chat.ID() != *msg.Run.ChatID || ev.RunID() == msg.Run.ID {
		return nil
	}
	if msg.After != "" && (ev.RunID() != msg.After || !ev.ShowsChat()) {
		return nil
	}
	return m.openExecView(&msg.Run)
}

// startShutdownSpinner fires the shutdown in the background behind a spinner. It
// creates a dialog when none is open, so the spinner has somewhere to render.
func (m *Model) startShutdownSpinner() tea.Cmd {
	if !m.dialogs.Has(dlgConfirm) {
		dialog := NewConfirmDialog("Quit", "", nil)
		m.dialogs.Show(dlgConfirm, dialog)
	}
	spinnerCmd := m.dialogs.StartShutdown()
	shutdownFn := m.shutdownFunc
	shutdownCmd := func() tea.Msg {
		err := shutdownFn()
		return uikit.ShutdownDoneMsg{Err: err}
	}
	return tea.Batch(tea.ClearScreen, spinnerCmd, shutdownCmd)
}
