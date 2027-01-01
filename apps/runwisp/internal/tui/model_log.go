// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logfind"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logpane"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/logsearch"
)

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
	if msg.Err != nil {
		// Drop what waited for the page, so the next key or scroll tries again.
		m.execView.ToStart = false
		m.pendingHighlight, m.pendingHighlightRun = 0, ""
		m.debugView.AppendLine("Failed to load older logs: " + msg.Err.Error())
		return nil
	}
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
	if m.execView.ToStart {
		m.execView.Pane.Scroll = 0
		m.execView.ToStart = m.execView.Pane.NeedsOlder()
		return m.maybeLoadOlderLogs()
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
	count := int64(execlist.LogTailLines)
	if m.execView.ToStart {
		count = server.LogPageMaxLimit
	}
	return m.streams.FetchOlderLogs(m.execView.Run.ID, int64(m.execView.Pane.FirstLoadedLine), count)
}

const logReconnectDelay = 500 * time.Millisecond

// scheduleLogReconnect is for a stream that ends while the run still goes, such as
// on the server's timeout.
func (m *Model) scheduleLogReconnect(runID string) tea.Cmd {
	return tea.Tick(logReconnectDelay, func(time.Time) tea.Msg {
		return uikit.ReconnectLogMsg{RunID: runID}
	})
}

// canOpenLogSearch: log search needs a task in scope, from an exec view or the
// sidebar.
func (m Model) canOpenLogSearch() bool {
	if m.currentRun() != nil {
		return true
	}
	return m.sidebar.ActiveTask() != ""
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
