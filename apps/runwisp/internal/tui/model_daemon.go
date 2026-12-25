// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"fmt"
	"reflect"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

func (m *Model) handleDebugLog(msg uikit.DebugLogMsg) {
	m.debugView.AppendLine(msg.Message)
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
