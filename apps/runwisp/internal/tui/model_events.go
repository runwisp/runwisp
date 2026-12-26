// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"encoding/json"
	"maps"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
)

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
