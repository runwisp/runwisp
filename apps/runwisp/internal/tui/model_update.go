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

	"charm.land/bubbles/v2/spinner"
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

// handleLogTailLoaded seeds the pane with the tail page, then opens the live
// stream for the lines after it. A finished run needs no stream.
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
	// Start after the last seeded line. The stream's own backfill from here closes
	// the race between fetch and subscribe. An empty page falls back to the tail.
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

func (m Model) handleLogStream(msg uikit.LogStreamMsg) (tea.Model, tea.Cmd) {
	next := m.streams.ContinueListeningLog(msg.RunID)
	if !m.viewingRun(msg.RunID) {
		return m, next
	}
	pane := &m.execView.Pane
	switch msg.Kind {
	case apiclient.LogStreamMsgKindLine:
		pane.AppendLogLine(msg.Line.N, msg.Line.Stream, msg.Line.Text, msg.Line.FrameCount)
		m.ingestFindLine(msg.RunID, msg.Line.N, msg.Line.Text)
		return m, tea.Batch(m.resolvePendingHighlight(msg.RunID), next)
	case apiclient.LogStreamMsgKindRegion:
		pane.SetRegion(msg.Region.Stream, msg.Region.Rows)
	case apiclient.LogStreamMsgKindRotated:
		pane.EvictBelow(int(msg.Rotated.FirstAvailable))
	case apiclient.LogStreamMsgKindDropped:
		m.debugView.AppendLine(fmt.Sprintf("Log stream dropped %d line(s) after #%d (server backpressure)", msg.Dropped.Count, msg.Dropped.After))
	}
	return m, next
}

func (m Model) handleLogDone(msg uikit.LogDoneMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) {
		return m, nil
	}
	if m.execView.Run.Status == model.PhaseRunning {
		return m, m.scheduleLogReconnect(msg.RunID)
	}
	// The run ended, so drop an overlay whose clear-frame may have been lost.
	m.execView.Pane.ClearRegions()
	return m, nil
}

func (m *Model) handleLogOlderLoaded(msg uikit.LogOlderLoadedMsg) tea.Cmd {
	if !m.viewingRun(msg.RunID) {
		return nil
	}
	m.execView.LoadingOlder = false
	m.execView.Pane.SetFirstAvailable(int(msg.FirstAvailable))
	// On a rotated log the server clamps `from` up but keeps the limit, so the page
	// can overlap the loaded lines. Keep only what is below them.
	older := msg.Lines
	for len(older) > 0 && older[len(older)-1].N >= int64(m.execView.Pane.FirstLoadedLine) {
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
	return m.resolvePendingHighlight(msg.RunID)
}

// revealContext is how many lines above a search hit are loaded with it.
const revealContext = 50

// resolvePendingHighlight jumps to the pending hit once its line is loaded, and
// pages older lines in while it lies above the loaded range. The marker is
// cleared once used, so later scrolling isn't yanked back.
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
		// Loaded, or rotated away; then the nearest line left has to do.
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

func (m *Model) ingestFindLine(runID string, n int64, text string) {
	if m.logFind != nil && m.logFind.RunID() == runID {
		m.logFind.Ingest(n, text)
	}
}

// setLogFind also points the log pane's highlighting at the find; nil clears both.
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

func (m Model) handleReconnectLog(msg uikit.ReconnectLogMsg) (tea.Model, tea.Cmd) {
	if !m.viewingRun(msg.RunID) || m.execView.Run.Status != model.PhaseRunning {
		return m, nil
	}
	resumeFrom := int64(m.execView.Pane.FirstLoadedLine + len(m.execView.Pane.Lines))
	return m, m.streams.StartLogStream(m.execView.Run, resumeFrom)
}

// handleLogLineHistory flashes an error or empty result instead of opening an
// empty modal.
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

func (m *Model) handleSystemStats(msg uikit.SystemStatsMsg) {
	if msg.Err == nil && msg.Stats != nil {
		m.dashboard.SetStats(msg.Stats)
	}
}

// handleDaemonInfo applies the periodic /api/daemon poll. A changed task set (an
// external reload) rebuilds the sidebar too. Errors keep the last known state.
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
	return m.adoptTasks(msg.Info.Tasks)
}

func (m *Model) adoptTasks(tasks []model.Task) tea.Cmd {
	m.info.Tasks = tasks
	m.execList.SetTasks(tasks)
	m.sidebar.Rebuild(tasks)
	m.execList.SetFilter(m.sidebar.ActiveTask())
	m.updateLayout()
	return m.fetchExecWindow()
}

func (m *Model) applyDaemonInfo(info model.DaemonInfo) {
	prevTZ := m.info.Timezone
	m.info.ApplyDaemonInfo(info)
	if m.info.Timezone != prevTZ {
		m.applyLocation()
	}
	m.sidebar.SetUpdate(info.UpdateAvailable, info.LatestVersion)
	m.sidebar.SetLabel(m.info.Label())
	// The poll can add or drop the header's notices row; a stale height would push
	// the view a row past the screen.
	m.recalcExecListHeight()
}

func (m *Model) showConfigWarnings() {
	m.dialogs.Show(dlgWarnings, &WarningsDialog{warnings: m.info.ConfigWarnings})
}

func (m *Model) reloadConfig() tea.Cmd {
	return tea.Batch(m.dialogs.Flash("Reloading config…", flashShort), m.streams.Reload())
}

// handleReloadResult adopts the new task set and flashes a summary, or shows the
// daemon's reason on failure.
func (m Model) handleReloadResult(msg uikit.ReloadResultMsg) (tea.Model, tea.Cmd) {
	if msg.Err != nil {
		return m, m.dialogs.FlashError("Reload failed: "+msg.Err.Error(), flashLong)
	}

	var cmds []tea.Cmd
	if msg.Info != nil {
		m.applyDaemonInfo(*msg.Info)
		// A reload clears the pause of a task it made unpausable.
		cmds = append(cmds, m.adoptTasks(msg.Info.Tasks), m.streams.FetchTaskState())
	}
	cmds = append(cmds, m.dialogs.Flash(reloadSummary(msg.Result), flashLong))
	return m, tea.Batch(cmds...)
}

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

func (m *Model) viewingRun(runID string) bool {
	return m.execView != nil && m.execView.RunID() == runID
}

// maybeLoadOlderLogs fetches older lines once the top of the buffer is reached.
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
		int64(m.execView.Pane.FirstLoadedLine),
		int64(execlist.LogTailLines),
	)
}

// handleRunDeleted removes a run from every view. The SSE event can come from
// another client, so the local delete path isn't the only entry point.
func (m *Model) handleRunDeleted(evt apiclient.RunStreamEvent) tea.Cmd {
	var del server.RunDeletedSSEEvent
	if err := json.Unmarshal(evt.Data, &del); err != nil {
		m.debugView.AppendLine("Failed to parse event: " + err.Error())
		return nil
	}
	m.dashboard.RemoveRun(del.RunID)
	m.execWindow.RemoveRun(del.RunID)
	isDeleted := func(_ string, run model.Run) bool { return run.ID == del.RunID }
	maps.DeleteFunc(m.lastRuns, isDeleted)
	maps.DeleteFunc(m.lastEnded, isDeleted)
	if m.viewingRun(del.RunID) {
		m.closeExecView()
	}
	m.runsDeleted = true
	return m.scheduleActivityRefetch()
}

// resyncEventType means events were lost (a daemon restart, or a gap past the
// replay buffer), so state is refetched over REST.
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

// handleSSEEvent: run lifecycle and notification events share one connection.
func (m *Model) handleSSEEvent(evt apiclient.RunStreamEvent) tea.Cmd {
	if cmd, handled := m.handleNotificationSSEEvent(evt); handled {
		return cmd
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
		cmds = append(cmds, m.openExecView(run))
	}
	return tea.Batch(cmds...)
}

// updateExecView applies a run's change to the open view: the run it shows, or
// another turn of its chat.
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

// handleNonRunSSEEvent returns handled=false for a run event.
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

func (m *Model) observeLastRuns(run model.Run) {
	m.lastRuns.observe(run)
	if run.Status == model.PhaseEnded {
		m.lastEnded.observe(run)
	}
}

func (m *Model) handleSystemSample(evt apiclient.RunStreamEvent) {
	var sample server.SystemSampleSSEEvent
	if err := json.Unmarshal(evt.Data, &sample); err != nil {
		m.debugView.AppendLine("Failed to parse system sample: " + err.Error())
		return
	}
	m.info.TaskUsage = sample.Tasks
	m.info.RunUsage = sample.Runs
	m.dashboard.ApplySample(sample.Sample, sample.Uptime)
	m.execList.SetLive(sample.Runs, sample.OutputLines)
	if m.execView != nil {
		m.execView.Usage = m.runUsage(m.execView.RunID())
	}
}

// handleNotificationSSEEvent returns handled=false for any other event type.
func (m *Model) handleNotificationSSEEvent(evt apiclient.RunStreamEvent) (tea.Cmd, bool) {
	switch evt.Type {
	case "notification.created", "notification.updated":
		env, err := apiclient.DecodeNotificationEnvelope(evt.Data)
		if err != nil {
			m.debugView.AppendLine("Failed to parse notification: " + err.Error())
			return nil, true
		}
		m.notifications.SetUnread(int(env.UnreadCount))
		var beep tea.Cmd
		if m.settings.Values.Beep && m.notifications.IsNewFailure(env.Notification) {
			beep = tea.Raw("\a")
		}
		if m.notifications.Upsert(env.Notification) {
			m.updateLayout()
		}
		return beep, true
	case "notification.unreadCountChanged":
		count, err := apiclient.DecodeUnreadCountEnvelope(evt.Data)
		if err != nil {
			m.debugView.AppendLine("Failed to parse unread count: " + err.Error())
			return nil, true
		}
		m.notifications.SetUnread(int(count))
		m.updateLayout()
		return nil, true
	default:
		return nil, false
	}
}

const logReconnectDelay = 500 * time.Millisecond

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

// scheduleLogReconnect is for a stream that ends while the run still goes, such as
// on the server's timeout.
func (m *Model) scheduleLogReconnect(runID string) tea.Cmd {
	return tea.Tick(logReconnectDelay, func(time.Time) tea.Msg {
		return uikit.ReconnectLogMsg{RunID: runID}
	})
}
