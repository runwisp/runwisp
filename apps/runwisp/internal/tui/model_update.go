// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/chatpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logfind"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
)

const keyCtrlC = "ctrl+c"

// Update routes each message to its handler, then decides whether the frame
// Bubble Tea builds right after it is rebuilt or reused (see coalesced).
// Direct input paints immediately; everything else (streamed log lines, SSE
// events, daemon logs, mouse motion, fetch results) is throttled to ~60fps,
// because Bubble Tea calls View() after every message and a chatty run would
// otherwise rebuild the whole screen once per log line.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Reset the per-message frame-reuse flag; coalesced sets it back on, so no
	// update is ever suppressed beyond one coalesce tick.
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

// update routes each message to its handler. The topmost open dialog gets
// first claim on input.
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
	case uikit.LogLineMsg:
		return m.handleLogLine(msg)
	case uikit.LogRegionMsg:
		return m.handleLogRegion(msg)
	case uikit.LogRotatedMsg:
		return m.handleLogRotated(msg)
	case uikit.LogDroppedMsg:
		return m.handleLogDropped(msg)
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
		m.handleStopRun(msg)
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
			m.infoView.SetTaskUsage(msg.Usage)
			m.info.StoppedServices = msg.Stopped
			m.info.TaskCommands = msg.Commands
			m.nextRuns = msg.NextRuns
			m.lastRuns = lastRuns{}
			maps.Copy(m.lastRuns, msg.LastRuns)
			m.lastEnded = lastRuns{}
			maps.Copy(m.lastEnded, msg.LastEnded)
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
		// Async results and cursor blinks for the open log-search overlay, find
		// bar and chat; they only ever see key presses otherwise.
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

// interceptActiveDialog gives the topmost open dialog first claim on the
// message. Dialogs consume only key and mouse input (plus the shutdown
// spinner's own messages); everything else falls through to the dispatchers,
// e.g. WindowSizeMsg keeps layout responsive and an async TaskSummaryMsg still
// fills in the open task inspector.
//
// A dialog's command (e.g. a confirm callback) is returned, never invoked here:
// most make a network call, and running one inline would freeze the Update
// loop for as long as it takes.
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
			// A second ctrl+c force-quits the UI. A daemon this TUI owns
			// still shuts down: its process does that once the TUI returns.
			if kind == dlgConfirm {
				m.streams.Shutdown()
				m.quitAction = uikit.QuitKeepDaemon
				return m, tea.Quit, true
			}
			// In any other dialog, ctrl+c closes it and escalates to the quit confirm.
			m.dialogs.Dismiss(kind)
			return m, tea.Batch(m.dialogs.SyncMouseState(), m.requestQuit()), true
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
	return m, tea.Batch(cmd, m.dialogs.SyncMouseState()), true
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
			// Nothing left to open: count the attempt as acknowledging any
			// notification that still points at the run.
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
		// Local state was already applied optimistically — nothing to do.
		// The server publishes notification.updated so other surfaces sync.
		return
	}
	verb := "read"
	if !msg.Read {
		verb = "unread"
	}
	m.debugView.AppendLine("Failed to mark notification " + verb + ": " + msg.Err.Error())
	// Roll back the optimistic update.
	if msg.Read {
		m.notifications.MarkUnreadLocal(msg.ID)
	} else {
		m.notifications.MarkReadLocal(msg.ID, time.Now())
	}
	m.updateLayout()
}

// interceptShuttingDownDialog handles input while the quit confirm shows its
// shutdown spinner: ctrl+c quits without waiting, the spinner's own messages
// drive it, and all other key/mouse input is swallowed.
func (m Model) interceptShuttingDownDialog(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == keyCtrlC {
			m.streams.Shutdown()
			m.quitAction = uikit.QuitKeepDaemon
			return m, tea.Quit, true
		}
		return m, nil, true
	case uikit.SpinnerTickMsg:
		cmd := m.dialogs.UpdateSpinner(msg.Inner)
		return m, cmd, true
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

func (m Model) handleSSEConnected(msg uikit.SSEConnectedMsg) (tea.Model, tea.Cmd) {
	return m, m.streams.OnSSEConnected(msg.Ch)
}

func (m Model) handleSSEEventMsg(msg uikit.SSEEventMsg) (tea.Model, tea.Cmd) {
	m.streams.RecordEventID(msg.Event.ID)
	cmd := m.handleSSEEvent(msg.Event)
	return m, tea.Batch(cmd, m.streams.ContinueListeningSSE())
}

func (m Model) handleSSEDisconnected(msg uikit.SSEDisconnectedMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		m.debugView.AppendLine("Events stream failed: " + msg.Err.Error() + ". Retrying...")
	} else {
		m.debugView.AppendLine("Events stream disconnected. Reconnecting...")
	}
	return m, m.streams.SubscribeEvents()
}

// handleLogTailLoaded seeds the pane with the initial tail page in one Update
// (Follow snaps it to the bottom, so the first frame already shows the end),
// then opens the live stream for only the lines after the page. A finished run
// needs no live stream — the page holds everything.
func (m Model) handleLogTailLoaded(msg uikit.LogTailLoadedMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, nil
	}
	for _, l := range msg.Lines {
		m.execView.Pane.AppendLogLine(l.N, l.Stream, l.Text, l.FrameCount)
		m.ingestFindLine(msg.RunID, l.N, l.Text)
	}
	revealCmd := m.resolvePendingHighlight(msg.RunID)
	if msg.Finalized {
		return m, revealCmd
	}
	// Live stream anchor: the line after the last seeded one. The stream's own
	// disk backfill from this anchor closes the fetch↔subscribe race, and its
	// server-side dedupe drops anything already shown. An empty page falls back
	// to the tail anchor (new run, or a failed page fetch).
	from := int64(-execlist.LogTailLines)
	if n := len(msg.Lines); n > 0 {
		from = msg.Lines[n-1].N + 1
	}
	run := m.currentRun()
	if run == nil {
		return m, nil
	}
	return m, m.streams.StartLogStream(run, from)
}

func (m Model) handleLogStreamConnected(msg uikit.LogStreamConnectedMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, nil
	}
	return m, m.streams.OnLogConnected(msg.RunID, msg.Ch)
}

func (m Model) handleLogLine(msg uikit.LogLineMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, m.streams.ContinueListeningLog(msg.RunID)
	}
	m.execView.Pane.AppendLogLine(msg.Line.N, msg.Line.Stream, msg.Line.Text, msg.Line.FrameCount)
	m.ingestFindLine(msg.RunID, msg.Line.N, msg.Line.Text)
	// If a search hit selected this run, jump as soon as the target line
	// lands in the buffer.
	return m, tea.Batch(m.resolvePendingHighlight(msg.RunID), m.streams.ContinueListeningLog(msg.RunID))
}

func (m Model) handleLogRegion(msg uikit.LogRegionMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, m.streams.ContinueListeningLog(msg.RunID)
	}
	m.execView.Pane.SetRegion(msg.Stream, msg.Rows)
	return m, m.streams.ContinueListeningLog(msg.RunID)
}

func (m Model) handleLogRotated(msg uikit.LogRotatedMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, m.streams.ContinueListeningLog(msg.RunID)
	}
	m.execView.Pane.EvictBelow(int(msg.FirstAvailable))
	return m, m.streams.ContinueListeningLog(msg.RunID)
}

func (m Model) handleLogDropped(msg uikit.LogDroppedMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, m.streams.ContinueListeningLog(msg.RunID)
	}
	m.debugView.AppendLine(fmt.Sprintf("Log stream dropped %d line(s) after #%d (server backpressure)", msg.Count, msg.After))
	return m, m.streams.ContinueListeningLog(msg.RunID)
}

func (m Model) handleLogDone(msg uikit.LogDoneMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, nil
	}
	if m.execView.Run.Status == model.PhaseRunning {
		return m, m.scheduleLogReconnect(msg.RunID)
	}
	// The run has ended: no live region remains, so drop any overlay that a
	// dropped clear-frame might have left painted.
	m.execView.Pane.ClearRegions()
	return m, nil
}

func (m *Model) handleLogOlderLoaded(msg uikit.LogOlderLoadedMsg) tea.Cmd {
	if !m.viewingRun(msg.RunID) {
		return nil
	}
	m.execView.LoadingOlder = false
	m.execView.Pane.SetFirstAvailable(int(msg.FirstAvailable))
	// On a rotated log the server clamps `from` up to FirstAvailable but keeps the
	// requested limit, so the page can run past the lines already loaded. Keep only
	// the lines below the loaded range, and anchor on the first one returned.
	older := msg.Lines
	for len(older) > 0 && older[len(older)-1].N >= int64(m.execView.Pane.FirstLoadedLineNum()) {
		older = older[:len(older)-1]
	}
	if len(older) > 0 {
		pane := make([]logpane.Line, len(older))
		for i, l := range older {
			pane[i] = logpane.Line{Stream: l.Stream, Text: l.Text}
		}
		m.execView.Pane.PrependLines(pane, int(older[0].N))
	}
	if msg.Total > 0 {
		m.execView.Pane.SetTotalLines(int(msg.Total))
	}
	// A search hit further back keeps paging older lines in until it lands.
	return m.resolvePendingHighlight(msg.RunID)
}

// revealContext is how many lines above a search hit get loaded with it, so
// the jump shows what led up to the match.
const revealContext = 50

// resolvePendingHighlight moves the pending search hit along: it jumps once
// the line is in the buffer, and pages older lines in while it lies above the
// loaded range. A line past the loaded end waits for the tail or live stream.
// The pending marker is cleared once used, so later scrolling isn't yanked
// back to the hit.
func (m *Model) resolvePendingHighlight(runID string) tea.Cmd {
	if m.pendingHighlight == 0 || m.pendingHighlightRun != runID || !m.viewingRun(runID) {
		return nil
	}
	p := &m.execView.Pane
	idx := int(m.pendingHighlight) - p.FirstLoadedLine - 1
	switch {
	case len(p.Lines) == 0 || idx >= len(p.Lines) || m.execView.LoadingOlder:
		return nil
	case idx >= 0 || p.FirstLoadedLine <= p.FirstAvailable:
		// Loaded, or rotated away (then the nearest line left is the best we can do).
		p.JumpToLine(max(m.pendingHighlight, int64(p.FirstLoadedLine)+1))
		m.pendingHighlight = 0
		m.pendingHighlightRun = ""
		return nil
	}
	before := int64(p.FirstLoadedLine)
	from := max(m.pendingHighlight-1-revealContext, int64(p.FirstAvailable), 0)
	m.execView.LoadingOlder = true
	return m.streams.FetchOlderLogs(runID, before, min(before-from, server.LogPageMaxLimit))
}

// ingestFindLine lets an active find match a line as it arrives.
func (m *Model) ingestFindLine(runID string, n int64, text string) {
	if m.logFind != nil && m.logFind.RunID() == runID {
		m.logFind.Ingest(n, text)
	}
}

// setLogFind stores the find state and points the log pane's highlighting at
// it (nil clears both).
func (m *Model) setLogFind(lf *logfind.Model) {
	m.logFind = lf
	if m.execView == nil {
		return
	}
	if lf == nil {
		m.execView.Pane.FindRanges = nil
		m.execView.Pane.HighlightLine = 0
		return
	}
	m.execView.Pane.FindRanges = lf.Ranges
}

func (m *Model) handleDebugLog(msg uikit.DebugLogMsg) {
	m.debugView.AppendLine(msg.Message)
}

func (m Model) handleOpenBrowser(msg uikit.OpenBrowserMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		m.debugView.AppendLine("Failed to open browser: " + msg.Err.Error())
	}
	if msg.BrowserOpened {
		return m, m.dialogs.Flash("Opened browser", flashShort)
	}
	if msg.URL != "" {
		// No graphical session or browser failed — offer URL for manual copy.
		return m, m.dialogs.CopyToClipboard(msg.URL)
	}
	return m, nil
}

func (m Model) handleDaemonLogConnected(msg uikit.DaemonLogConnectedMsg) (tea.Model, tea.Cmd) {
	return m, m.streams.OnDaemonLogConnected(msg.Ch)
}

func (m Model) handleDaemonLogLine(msg uikit.DaemonLogLineMsg) (tea.Model, tea.Cmd) {
	m.debugView.AppendLine(msg.Line)
	return m, m.streams.ContinueListeningDaemonLog()
}

func (m Model) handleDaemonLogDisconnected() (tea.Model, tea.Cmd) {
	m.debugView.AppendLine("Daemon log stream disconnected. Reconnecting...")
	return m, m.streams.SubscribeDaemonLogs()
}

func (m Model) handleTriggerRun(msg uikit.TriggerRunMsg) (tea.Model, tea.Cmd) {
	action := "Triggered run for"
	if msg.Retry {
		action = "Retried run for"
	}
	m.logActionResult(action, msg.TaskName, msg.Err)
	if msg.Err != nil {
		// Concurrency limit or other error — close exec view to show the task list.
		if m.execView != nil {
			return m, tea.Batch(m.closeExecView(), m.dialogs.FlashError("Run failed: "+msg.Err.Error(), flashLong))
		}
		return m, m.dialogs.FlashError("Run failed: "+msg.Err.Error(), flashLong)
	}
	if msg.Run != nil {
		// Run/retry is confirmed up front (no undo toast); just flash the result.
		verb := "Started run for " + msg.TaskName
		if msg.Retry {
			verb = "Retried run for " + msg.TaskName
		}
		return m, tea.Batch(m.openExecView(msg.Run), m.dialogs.Flash(verb, flashResult))
	}
	return m, nil
}

func (m *Model) handleStopRun(msg uikit.StopRunMsg) {
	m.logActionResult("Stopped run for", msg.TaskName, msg.Err)
}

func (m Model) handleDeleteRun(msg uikit.DeleteRunMsg) (tea.Model, tea.Cmd) {
	m.logActionResult("Deleted run for", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Delete failed: "+msg.Err.Error(), flashLong)
	}
	var cmds []tea.Cmd
	if m.currentRun() != nil && m.execView.Run.ID == msg.RunID {
		if cmd := m.closeExecView(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	cmds = append(cmds, m.fetchExecWindow())
	// Soft delete is reversible — offer an undo that restores the run.
	undo := m.streams.RestoreRuns(model.RunSelector{IDs: []string{msg.RunID}})
	cmds = append(cmds, m.dialogs.FlashUndo("Deleted run", undo, flashLong))
	return m, tea.Batch(cmds...)
}

// handleBulkAction applies the result of a bulk run operation (or its undo):
// refreshes the list and flashes a count. Bulk delete is itself undoable.
func (m Model) handleBulkAction(msg uikit.BulkActionMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		return m, m.dialogs.FlashError(msg.Action+" failed: "+msg.Err.Error(), flashLong)
	}
	cmds := []tea.Cmd{m.fetchExecWindow()}
	summary := msg.Action + " " + textutil.Count(msg.Affected, "run", "runs")
	cmds = append(cmds, m.dialogs.Flash(summary, flashResult))
	return m, tea.Batch(cmds...)
}

// handleBulkDeleteResult refreshes the list after a bulk delete and offers an
// undo when the delete targeted explicit IDs (a precise restore). A MatchAll
// delete only flashes a count — restoring its filter could revive runs that were
// already soft-deleted before this action.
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

// handleSchedulePause applies a pause or resume (or its undo): the header flips
// at once, a fetch picks up the daemon's pausedAt, and the toast offers undo.
func (m Model) handleSchedulePause(msg uikit.SchedulePauseMsg) (tea.Model, tea.Cmd) {
	verb, failed := "Resumed", "Resume failed: "
	if msg.Paused {
		verb, failed = "Paused", "Pause failed: "
	}
	m.logActionResult(verb+" schedule of", msg.TaskName, msg.Err)
	if msg.Err != nil {
		return m, m.dialogs.Flash(failed+msg.Err.Error(), flashLong)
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
	// The open run is a pre-restart instance, now dead. Leave it for the fresh
	// instance when it's already running, else for the parent screen (the SSE
	// auto-open follows a single-instance service there once it starts).
	oldID := m.execView.Run.ID
	cmds := []tea.Cmd{m.closeExecView()}
	if run := m.execWindow.LatestRunning(msg.TaskName); run != nil && run.ID != oldID && m.isSingleInstanceService(msg.TaskName) {
		cmds = append(cmds, m.openExecView(run))
	}
	return m, tea.Batch(cmds...)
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

// setServiceStopped records an operator stop/start ahead of the next
// /api/tasks poll, so a run opened in between shows the right action.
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

func (m Model) handleReconnectLog(msg uikit.ReconnectLogMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) || m.execView.Run.Status != model.PhaseRunning {
		return m, nil
	}
	resumeFrom := int64(m.execView.Pane.FirstLoadedLine + len(m.execView.Pane.Lines))
	return m, m.streams.StartLogStream(m.execView.Run, resumeFrom)
}

// handleLogLineHistory opens the frame-history viewer once the prior frames for
// an anchor line have been fetched. An error or empty result surfaces as a
// flash rather than an empty modal.
func (m Model) handleLogLineHistory(msg uikit.LogLineHistoryMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, nil
	}
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Failed to load frame history", flashShort)
	}
	if len(msg.Frames) == 0 {
		return m, m.dialogs.Flash("No frame history for this line", flashShort)
	}
	m.dialogs.Show(dlgLogHistory, NewLogHistoryDialog(msg.Line, msg.Frames, msg.Committed))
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
		// Live samples only update stats already loaded, so a failed first
		// fetch would leave the System panel loading for good.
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

func (m *Model) handleSystemStats(msg uikit.SystemStatsMsg) {
	if msg.Err == nil && msg.Stats != nil {
		m.dashboard.SetStats(msg.Stats)
	}
}

// handleDaemonInfo refreshes StartupInfo from the periodic /api/daemon poll:
// the config-stale notice, the service-managed flag (the daemon may be
// restarted under a service manager mid-session) and the timezone. A changed
// task set (an external reload) rebuilds the sidebar and task list too. Errors
// are ignored: the header just keeps its last known state.
func (m *Model) handleDaemonInfo(msg uikit.DaemonInfoMsg) tea.Cmd {
	if msg.Err != nil || msg.Info == nil {
		return nil
	}
	tasksChanged := len(m.info.Tasks) != len(msg.Info.Tasks) ||
		!reflect.DeepEqual(m.info.Tasks, msg.Info.Tasks)
	m.applyDaemonInfo(*msg.Info)
	if !tasksChanged {
		return nil
	}
	m.info.Tasks = msg.Info.Tasks
	m.sidebar.Rebuild(msg.Info.Tasks)
	m.execList.SetFilter(m.sidebar.ActiveTask())
	m.updateLayout()
	return m.fetchExecWindow()
}

// applyDaemonInfo adopts a fresh /api/daemon read, re-basing displayed times
// when the daemon's timezone changed.
func (m *Model) applyDaemonInfo(info model.DaemonInfo) {
	prevTZ := m.info.Timezone
	m.info.ApplyDaemonInfo(info)
	if m.info.Timezone != prevTZ {
		m.loc = uikit.ResolveLocation(m.info.Timezone)
		m.execWindow.SetLocation(m.loc)
	}
	m.sidebar.SetUpdate(info.UpdateAvailable, info.LatestVersion)
	m.sidebar.SetLabel(m.info.Label())
	// The poll can add or drop the header's notices row (stale config, config
	// warnings); a stale height would push the view a row past the screen.
	m.recalcExecListHeight()
}

// showConfigWarnings opens the modal listing the config warnings in full.
func (m *Model) showConfigWarnings() {
	m.dialogs.Show(dlgWarnings, &WarningsDialog{warnings: m.info.ConfigWarnings})
}

// reloadConfig triggers an explicit config reload from inside the TUI. The
// result arrives as a ReloadResultMsg.
func (m *Model) reloadConfig() tea.Cmd {
	return tea.Batch(m.dialogs.Flash("Reloading config…", flashShort), m.streams.Reload())
}

// handleReloadResult applies an operator-triggered reload: on success it adopts
// the fresh task set, rebuilds the sidebar (preserving the active task), clears
// the config-stale notice, and flashes a summary; on failure it surfaces the
// daemon's reason and leaves the running set untouched.
func (m Model) handleReloadResult(msg uikit.ReloadResultMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Reload failed: "+msg.Err.Error(), flashLong)
	}

	var cmds []tea.Cmd
	if msg.Info != nil {
		m.applyDaemonInfo(*msg.Info)
		m.info.Tasks = msg.Info.Tasks
		m.sidebar.Rebuild(msg.Info.Tasks)
		m.execList.SetFilter(m.sidebar.ActiveTask())
		m.recalcExecListHeight()
		m.updateLayout()
		// A reload clears the pause of a task it made unpausable.
		cmds = append(cmds, m.fetchExecWindow(), m.streams.FetchTaskState())
	}
	cmds = append(cmds, m.dialogs.Flash(reloadSummary(msg.Result), flashLong))
	return m, tea.Batch(cmds...)
}

// reloadSummary renders a one-line summary of what a reload changed.
func reloadSummary(r *model.ReloadResult) string {
	if r == nil || r.IsEmpty() {
		return "✓ Config reloaded: no changes"
	}
	var parts []string
	if n := len(r.Added); n > 0 {
		parts = append(parts, fmt.Sprintf("+%d added", n))
	}
	if n := len(r.Removed); n > 0 {
		parts = append(parts, fmt.Sprintf("-%d removed", n))
	}
	if n := len(r.Changed); n > 0 {
		parts = append(parts, fmt.Sprintf("~%d changed", n))
	}
	if len(r.Settings) > 0 {
		parts = append(parts, "settings updated")
	}
	return "✓ Config reloaded: " + strings.Join(parts, ", ")
}

func (m *Model) handleMetricsHistory(msg uikit.MetricsHistoryMsg) {
	if msg.Err == nil && msg.Samples != nil {
		m.dashboard.LoadHistory(msg.Samples)
	}
}

// followTurn opens the run an agent chat goes on in. One started elsewhere
// leaves an operator alone who reads an older turn or the log.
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

// viewingRun reports whether the active execView is showing the given run ID.
func (m *Model) viewingRun(runID string) bool {
	return m.execView != nil && m.execView.RunID() == runID
}

// maybeLoadOlderLogs checks if the user scrolled to the top of the loaded buffer
// and dispatches a fetch for older lines if available.
func (m *Model) maybeLoadOlderLogs() tea.Cmd {
	if m.execView == nil || m.execView.LoadingOlder {
		return nil
	}
	if !m.execView.Pane.NeedsOlder() {
		return nil
	}
	m.execView.LoadingOlder = true
	return m.streams.FetchOlderLogs(
		m.execView.Run.ID,
		int64(m.execView.Pane.FirstLoadedLineNum()),
		int64(execlist.LogTailLines),
	)
}

// handleRunDeleted drops a deleted run from the dashboard and run list, closes
// its exec view if open, clears its last-run marks, and recounts the activity
// chart. The SSE event can come from another client (Web UI or CLI), so the
// local optimistic delete path isn't the only entry point.
func (m *Model) handleRunDeleted(evt apiclient.RunStreamEvent) tea.Cmd {
	var del server.RunDeletedSSEEvent
	if err := json.Unmarshal(evt.Data, &del); err != nil {
		m.debugView.AppendLine("Failed to parse event: " + err.Error())
		return nil
	}
	m.dashboard.RemoveRun(del.RunID)
	m.execWindow.RemoveRun(del.RunID)
	for task, run := range m.lastRuns {
		if run.ID == del.RunID {
			delete(m.lastRuns, task)
		}
	}
	for task, run := range m.lastEnded {
		if run.ID == del.RunID {
			delete(m.lastEnded, task)
		}
	}
	cmds := []tea.Cmd{m.scheduleActivityRefetch(), m.streams.FetchTaskState()}
	if m.viewingRun(del.RunID) {
		cmds = append(cmds, m.closeExecView())
	}
	return tea.Batch(cmds...)
}

// resyncEventType is the stream's "events were lost" marker (a daemon restart,
// or a gap past the replay buffer): no lifecycle event will arrive for runs
// that ended meanwhile, so state is refetched over REST.
const resyncEventType = "resync"

func (m *Model) resync() tea.Cmd {
	m.dashboard.ResetRuns()
	return tea.Batch(
		m.streams.FetchDashboardRuns(),
		m.streams.FetchRunActivity(),
		m.streams.FetchTaskState(),
		m.streams.FetchUnreadCount(),
		m.streams.RefreshNotifications(),
		m.fetchExecWindow(),
	)
}

// handleSSEEvent processes a parsed event off the unified stream: run
// lifecycle events (the default, handled below) and notification events
// (created/updated/unreadCountChanged) share this one connection.
func (m *Model) handleSSEEvent(evt apiclient.RunStreamEvent) tea.Cmd {
	if m.handleNotificationSSEEvent(evt) {
		return nil
	}
	if cmd, handled := m.handleNonRunSSEEvent(evt); handled {
		return cmd
	}

	var runEvt server.RunEventBody
	if err := json.Unmarshal(evt.Data, &runEvt); err != nil {
		m.debugView.AppendLine("Failed to parse event: " + err.Error())
		return nil
	}

	if runEvt.Run == nil {
		return nil
	}

	run := runEvt.Run
	m.execWindow.UpsertRun(*run)
	m.observeLastRuns(*run)
	cmds := []tea.Cmd{m.observeDashboardRun(evt.Type, *run)}
	if m.execView != nil {
		cmds = append(cmds, m.updateExecView(run))
	} else if run.Status == model.PhaseRunning &&
		m.sidebar.ActiveTask() == run.TaskName &&
		m.isSingleInstanceService(run.TaskName) {
		// Auto-open when a single-instance service starts and user is viewing that task.
		cmds = append(cmds, m.openExecView(run))
	}
	return tea.Batch(cmds...)
}

// updateExecView takes a run's change into the open run view: the run it shows,
// or another turn of its chat.
func (m *Model) updateExecView(run *model.Run) tea.Cmd {
	var cmds []tea.Cmd
	if m.execView.RunID() == run.ID {
		started := run.Status == model.PhaseRunning && m.execView.Run.Status != model.PhaseRunning
		m.execView.Run = run
		if started {
			cmds = append(cmds, m.streams.StartLogStream(run, -int64(execlist.LogTailLines)))
		}
		if m.execView.Chat == nil && run.ChatID != nil {
			// The command is done and its agent started.
			cmds = append(cmds, m.attachChat(nil))
			m.updateLayout()
		}
	}
	if m.execView.Chat != nil {
		cmds = append(cmds, m.execView.Chat.ApplyRun(*run))
	}
	return tea.Batch(cmds...)
}

// handleNonRunSSEEvent handles the stream events that are not run lifecycle
// payloads. handled is false for a run event, asking the caller to decode it.
func (m *Model) handleNonRunSSEEvent(evt apiclient.RunStreamEvent) (tea.Cmd, bool) {
	switch evt.Type {
	case string(events.EventSystemSample):
		m.handleSystemSample(evt)
		return nil, true
	case string(events.EventRunDeleted):
		return m.handleRunDeleted(evt), true
	case string(events.EventTasksChanged):
		return tea.Batch(m.streams.FetchDaemonInfo(), m.streams.FetchTaskState()), true
	case resyncEventType:
		return m.resync(), true
	default:
		return nil, false
	}
}

// observeLastRuns keeps each task's newest run, and newest ended run, current.
func (m *Model) observeLastRuns(run model.Run) {
	m.lastRuns.observe(run)
	if run.Status == model.PhaseEnded {
		m.lastEnded.observe(run)
	}
}

// handleSystemSample takes the live CPU and memory use off a system sample, so
// the task header, the Info page, the dashboard and an open run's header
// follow it as it changes.
func (m *Model) handleSystemSample(evt apiclient.RunStreamEvent) {
	var sample server.SystemSampleSSEEvent
	if err := json.Unmarshal(evt.Data, &sample); err != nil {
		m.debugView.AppendLine("Failed to parse system sample: " + err.Error())
		return
	}
	m.info.TaskUsage = sample.Tasks
	m.info.RunUsage = sample.Runs
	m.dashboard.ApplySample(sample.Sample, sample.Uptime)
	m.infoView.SetTaskUsage(sample.Tasks)
	m.execList.SetLive(sample.Runs, sample.OutputLines)
	if m.execView != nil {
		m.execView.Usage = m.runUsage(m.execView.RunID())
	}
}

// handleNotificationSSEEvent handles the notification.* event types that
// ride the unified stream alongside run lifecycle events. handled is false
// for any other event type, telling the caller to fall through to the run
// lifecycle path.
func (m *Model) handleNotificationSSEEvent(evt apiclient.RunStreamEvent) bool {
	switch evt.Type {
	case "notification.created", "notification.updated":
		env, err := apiclient.DecodeNotificationEnvelope(evt.Data)
		if err != nil {
			m.debugView.AppendLine("Failed to parse notification: " + err.Error())
			return true
		}
		m.notifications.SetUnread(int(env.UnreadCount))
		if m.notifications.Upsert(env.Notification) {
			m.updateLayout()
		}
		return true
	case "notification.unreadCountChanged":
		count, err := apiclient.DecodeUnreadCountEnvelope(evt.Data)
		if err != nil {
			m.debugView.AppendLine("Failed to parse unread count: " + err.Error())
			return true
		}
		m.notifications.SetUnread(int(count))
		m.updateLayout()
		return true
	default:
		return false
	}
}

const logReconnectDelay = 500 * time.Millisecond

// startShutdownSpinner transitions the confirm dialog into the shutting-down
// spinner state and fires the shutdown function as a background command.
// If no dialog is open (e.g. uikit.QuitMsg arrived without a confirm), a new one is
// created so the spinner has somewhere to render.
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

// scheduleLogReconnect returns a delayed command to reconnect the log stream.
// Used when a stream ends while the run is still running (e.g. server-side
// timeout or transient disconnect).
func (m *Model) scheduleLogReconnect(runID string) tea.Cmd {
	return tea.Tick(logReconnectDelay, func(time.Time) tea.Msg {
		return uikit.ReconnectLogMsg{RunID: runID}
	})
}
