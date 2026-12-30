// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/dashboard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/execlist"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/views/notifications"
)

// StreamManager owns SSE subscriptions, log streaming and data fetching. It holds
// the base context every stream derives from, so Shutdown cancels all of them.
type StreamManager struct {
	streamCtx context.Context //NOSONAR: lifecycle ctx owned by the manager; cancelled via Shutdown()
	cancel    context.CancelFunc
	client    *apiclient.Client

	logCancel context.CancelFunc
	logCh     <-chan apiclient.LogStreamMsg
	// logRunID is the run logCh belongs to. Without it a stale continuation for a
	// superseded run would read the new run's lines and tag them with the old ID.
	logRunID string
	sseCh    <-chan apiclient.RunStreamEvent
	// lastEventID is the resume cursor SubscribeEvents sends, so a reconnect replays
	// what the TUI missed.
	lastEventID string

	daemonLogCh <-chan string

	// eventsRetryDelay keeps a daemon that is still booting from being hammered.
	eventsRetryDelay time.Duration
}

const defaultEventsRetryDelay = 2 * time.Second

func NewStreamManager(client *apiclient.Client) StreamManager {
	ctx, cancel := context.WithCancel(context.Background())
	return StreamManager{
		streamCtx:        ctx,
		cancel:           cancel,
		client:           client,
		eventsRetryDelay: defaultEventsRetryDelay,
	}
}

func (sm *StreamManager) Shutdown() {
	sm.cancel()
}

// SubscribeEvents connects to the run-events stream, resuming from lastEventID. A
// failed connect comes back as SSEDisconnectedMsg after a delay, which makes the
// model subscribe again; without it nothing would ever retry.
func (sm *StreamManager) SubscribeEvents() tea.Cmd {
	return func() tea.Msg {
		ch, err := sm.client.StreamRunEvents(sm.streamCtx, sm.lastEventID)
		if err != nil {
			select {
			case <-sm.streamCtx.Done():
				return nil
			case <-time.After(sm.eventsRetryDelay):
			}
			return uikit.SSEDisconnectedMsg{Err: err}
		}
		return uikit.SSEConnectedMsg{Ch: ch}
	}
}

// RecordEventID must be called for every consumed event. Events without an ID
// (pings, notification updates) don't advance the cursor.
func (sm *StreamManager) RecordEventID(id string) {
	if id != "" {
		sm.lastEventID = id
	}
}

func (sm *StreamManager) OnSSEConnected(ch <-chan apiclient.RunStreamEvent) tea.Cmd {
	sm.sseCh = ch
	return listenSSE(ch)
}

func (sm *StreamManager) ContinueListeningSSE() tea.Cmd {
	if sm.sseCh != nil {
		return listenSSE(sm.sseCh)
	}
	return nil
}

// StartLogStream replaces any previous log stream. fromLine is an absolute line,
// or negative to start that many lines from the end.
func (sm *StreamManager) StartLogStream(run *model.Run, fromLine int64) tea.Cmd {
	if sm.logCancel != nil {
		sm.logCancel()
	}
	ctx, cancel := context.WithCancel(sm.streamCtx)
	sm.logCancel = cancel

	runID := run.ID

	return func() tea.Msg {
		ch, err := sm.client.StreamLogLines(ctx, runID, fromLine)
		if err != nil {
			return uikit.LogDoneMsg{RunID: runID}
		}
		return uikit.LogStreamConnectedMsg{RunID: runID, Ch: ch}
	}
}

// FetchLogTail loads the last lines in one page, so the viewer paints at the
// bottom without replaying them over SSE.
func (sm *StreamManager) FetchLogTail(run *model.Run, tail int64) tea.Cmd {
	runID := run.ID
	return func() tea.Msg {
		page, err := sm.client.GetLogPage(sm.streamCtx, runID, -tail, tail)
		if err != nil {
			// An empty tail makes the handler backfill over the live stream instead.
			return uikit.LogTailLoadedMsg{RunID: runID}
		}
		return uikit.LogTailLoadedMsg{
			RunID:     runID,
			Lines:     page.Lines,
			Finalized: page.Finalized,
		}
	}
}

// FetchOlderLogs loads the page [max(0, beforeLine-count), beforeLine).
func (sm *StreamManager) FetchOlderLogs(runID string, beforeLine, count int64) tea.Cmd {
	startLine := max(beforeLine-count, 0)
	limit := beforeLine - startLine
	if limit <= 0 {
		return nil
	}

	return func() tea.Msg {
		page, err := sm.client.GetLogPage(sm.streamCtx, runID, startLine, limit)
		if err != nil {
			return uikit.DebugLogMsg{Message: "Failed to load older logs: " + err.Error()}
		}
		return uikit.LogOlderLoadedMsg{
			RunID:          runID,
			Lines:          page.Lines,
			Total:          page.TotalLines,
			FirstAvailable: page.FirstAvailable,
		}
	}
}

// FetchLineHistory loads the frames an anchor line went through. committed is its
// final text, passed through for the viewer.
func (sm *StreamManager) FetchLineHistory(runID string, lineNum int64, committed string) tea.Cmd {
	return func() tea.Msg {
		frames, err := sm.client.GetLogLineHistory(sm.streamCtx, runID, lineNum)
		return uikit.LogLineHistoryMsg{
			RunID:     runID,
			Line:      lineNum,
			Frames:    frames,
			Committed: committed,
			Err:       err,
		}
	}
}

func (sm *StreamManager) OnLogConnected(runID string, ch <-chan apiclient.LogStreamMsg) tea.Cmd {
	sm.logCh = ch
	sm.logRunID = runID
	return listenLogStream(runID, ch)
}

// ContinueListeningLog returns nil for a run StartLogStream has since superseded,
// rather than reading the new channel under the old run's ID.
func (sm *StreamManager) ContinueListeningLog(runID string) tea.Cmd {
	if sm.logCh != nil && sm.logRunID == runID {
		return listenLogStream(runID, sm.logCh)
	}
	return nil
}

func (sm *StreamManager) CancelLogStream() {
	if sm.logCancel != nil {
		sm.logCancel()
		sm.logCancel = nil
	}
	sm.logCh = nil
	sm.logRunID = ""
}

func (sm *StreamManager) FetchExecWindow(window *execlist.ExecWindow, scroll, vpH int) tea.Cmd {
	fn := window.FetchAroundCmd(scroll, vpH)
	if fn == nil {
		return nil
	}
	return func() tea.Msg {
		res, err := fn()
		if err != nil {
			return uikit.DebugLogMsg{Message: "Failed to load runs: " + err.Error()}
		}
		return uikit.ExecWindowFetchedMsg{Items: res.Items, Offset: res.Offset, Total: res.Total, Gen: res.Gen}
	}
}

func (sm *StreamManager) FetchSystemStats() tea.Cmd {
	return func() tea.Msg {
		stats, err := sm.client.GetSystemStats(sm.streamCtx)
		return uikit.SystemStatsMsg{Stats: stats, Err: err}
	}
}

// FetchDaemonInfo re-reads /api/daemon, which recomputes config_stale each time.
func (sm *StreamManager) FetchDaemonInfo() tea.Cmd {
	return func() tea.Msg {
		info, err := sm.client.GetDaemonInfo(sm.streamCtx)
		return uikit.DaemonInfoMsg{Info: info, Err: err}
	}
}

// FetchTaskState reads the live per-task state /api/daemon doesn't carry.
func (sm *StreamManager) FetchTaskState() tea.Cmd {
	return func() tea.Msg {
		tasks, err := sm.client.ListTasks(sm.streamCtx)
		if err != nil {
			return uikit.TaskStateMsg{Err: err}
		}
		return taskStateMsg(tasks)
	}
}

// FetchBusyTasks reads which tasks have a run in flight, so quitting can warn.
func (sm *StreamManager) FetchBusyTasks() tea.Cmd {
	return func() tea.Msg {
		tasks, err := sm.client.BusyTasks(sm.streamCtx)
		return uikit.BusyTasksMsg{Tasks: tasks, Err: err}
	}
}

func taskStateMsg(tasks []model.TaskResponse) uikit.TaskStateMsg {
	paused := make(map[string]time.Time)
	usage := make(map[string]model.ResourceUsage)
	stopped := make(map[string]bool)
	lastRuns := make(map[string]model.Run)
	lastEnded := make(map[string]model.Run)
	services := make(map[string]model.ServiceStatus)
	commands := make(map[string]string)
	nextRuns := make(map[string]time.Time)
	for _, t := range tasks {
		if t.NextRunAt != nil {
			nextRuns[t.Name] = *t.NextRunAt
		}
		if t.RunCommand != "" {
			commands[t.Name] = t.RunCommand
		}
		if t.LastRun != nil {
			lastRuns[t.Name] = *t.LastRun
		}
		if t.LastEndedRun != nil {
			lastEnded[t.Name] = *t.LastEndedRun
		}
		if t.Service != nil {
			services[t.Name] = *t.Service
		}
		stopped[t.Name] = t.ServiceStopped
		if t.PausedAt != nil {
			paused[t.Name] = *t.PausedAt
		}
		if t.Usage != nil {
			usage[t.Name] = *t.Usage
		}
	}
	return uikit.TaskStateMsg{NextRuns: nextRuns, Paused: paused, Usage: usage, Stopped: stopped, LastRuns: lastRuns, LastEnded: lastEnded, Services: services, Commands: commands}
}

func (sm *StreamManager) SetSchedulePaused(taskName string, pause bool) tea.Cmd {
	return func() tea.Msg {
		act := sm.client.ResumeTask
		if pause {
			act = sm.client.PauseTask
		}
		return uikit.SchedulePauseMsg{TaskName: taskName, Paused: pause, Err: act(sm.streamCtx, taskName)}
	}
}

// Reload reloads the config, then re-reads /api/daemon so the caller can rebuild
// the sidebar. On an error the daemon's running task set is untouched.
func (sm *StreamManager) Reload() tea.Cmd {
	return func() tea.Msg {
		result, err := sm.client.Reload(sm.streamCtx)
		if err != nil {
			return uikit.ReloadResultMsg{Err: err}
		}
		// If this read fails the reload still stands, so report it without fresh tasks.
		info, infoErr := sm.client.GetDaemonInfo(sm.streamCtx)
		if infoErr != nil {
			return uikit.ReloadResultMsg{Result: result}
		}
		return uikit.ReloadResultMsg{Result: result, Info: info}
	}
}

func (sm *StreamManager) RestoreRuns(sel model.RunSelector) tea.Cmd {
	return sm.bulkAction("Restored", func() (int, error) {
		return sm.client.BulkRestoreRuns(sm.streamCtx, sel)
	})
}

func (sm *StreamManager) CancelRuns(sel model.RunSelector) tea.Cmd {
	return sm.bulkAction("Cancelled", func() (int, error) {
		return sm.client.BulkCancelRuns(sm.streamCtx, sel)
	})
}

func (sm *StreamManager) RerunRuns(sel model.RunSelector) tea.Cmd {
	return sm.bulkAction("Reran", func() (int, error) {
		refs, err := sm.client.BulkRerunRuns(sm.streamCtx, sel)
		return len(refs), err
	})
}

// DeleteRuns answers with BulkDeleteResultMsg, as the generic BulkActionMsg would
// clobber the undo toast.
func (sm *StreamManager) DeleteRuns(sel model.RunSelector) tea.Cmd {
	return func() tea.Msg {
		n, err := sm.client.BulkDeleteRuns(sm.streamCtx, sel)
		return uikit.BulkDeleteResultMsg{Affected: n, Restore: sel, Err: err}
	}
}

// TriggerRun starts a run with params (nil for the defaults). retry marks the
// result as a re-run.
func (sm *StreamManager) TriggerRun(taskName string, params map[string]*string, retry bool) tea.Cmd {
	return func() tea.Msg {
		run, err := sm.client.TriggerRun(sm.streamCtx, taskName, params, "ui")
		return uikit.TriggerRunMsg{TaskName: taskName, Run: run, Err: err, Retry: retry}
	}
}

func (sm *StreamManager) RestartService(taskName string) tea.Cmd {
	return func() tea.Msg {
		err := sm.client.RestartTask(sm.streamCtx, taskName, "ui")
		return uikit.RestartServiceMsg{TaskName: taskName, Err: err}
	}
}

func (sm *StreamManager) StopService(taskName string) tea.Cmd {
	return func() tea.Msg {
		err := sm.client.StopTask(sm.streamCtx, taskName)
		return uikit.StopServiceMsg{TaskName: taskName, Err: err}
	}
}

func (sm *StreamManager) StopRun(runID, taskName string) tea.Cmd {
	return func() tea.Msg {
		err := sm.client.StopRun(sm.streamCtx, runID)
		return uikit.StopRunMsg{TaskName: taskName, Err: err}
	}
}

// DeleteRun uses the bulk selector like the Web UI, so both share one delete path.
func (sm *StreamManager) DeleteRun(runID, taskName string) tea.Cmd {
	return func() tea.Msg {
		_, err := sm.client.BulkDeleteRuns(sm.streamCtx, model.RunSelector{IDs: []string{runID}})
		return uikit.DeleteRunMsg{RunID: runID, TaskName: taskName, Err: err}
	}
}

func (sm *StreamManager) FetchRun(runID string) tea.Cmd {
	return func() tea.Msg {
		run, err := sm.client.GetRun(sm.streamCtx, runID)
		return uikit.OpenRunMsg{Run: run, RunID: runID, Err: err}
	}
}

func (sm *StreamManager) bulkAction(verb string, fn func() (int, error)) tea.Cmd {
	return func() tea.Msg {
		n, err := fn()
		return uikit.BulkActionMsg{Action: verb, Affected: n, Err: err}
	}
}

func (sm *StreamManager) FetchDashboardRuns() tea.Cmd {
	return func() tea.Msg {
		// Only the total is used.
		_, total, err := sm.client.ListRuns(sm.streamCtx, apiclient.RunsParams{Limit: 1})
		if err != nil {
			return uikit.DashboardRunsMsg{Err: err}
		}
		running, _, err := sm.client.ListRuns(sm.streamCtx, apiclient.RunsParams{
			Limit: dashboard.RunningLimit, Status: string(model.PhaseRunning), SortField: "startedAt", SortDirection: "desc",
		})
		return uikit.DashboardRunsMsg{Running: running, Total: total, Err: err}
	}
}

// FetchRunActivity loads runs per hour for the day ending with the current hour.
func (sm *StreamManager) FetchRunActivity() tea.Cmd {
	return func() tea.Msg {
		a, err := sm.client.GetRunActivity(sm.streamCtx, dashboard.ActivityWindowStart(time.Now()), dashboard.ActivityHours)
		return uikit.RunActivityMsg{Activity: a, Err: err}
	}
}

// taskSummaryWindow is how many recent runs the task panel's success and failure
// counts cover, so old failures don't skew them. The total is all-time.
const taskSummaryWindow = 100

func (sm *StreamManager) FetchTaskSummary(taskName string) tea.Cmd {
	if taskName == "" {
		return nil
	}
	return func() tea.Msg {
		runs, total, err := sm.client.ListRuns(sm.streamCtx, apiclient.RunsParams{
			TaskName:      taskName,
			Limit:         taskSummaryWindow,
			SortField:     "createdAt",
			SortDirection: "desc",
		})
		if err != nil {
			return uikit.TaskSummaryMsg{TaskName: taskName, Err: err}
		}
		return summarizeTaskRuns(taskName, runs, total)
	}
}

// summarizeTaskRuns classifies runs by their persisted IsFailure bit, so it can't
// drift from other failure readouts. runs must be newest-first, so the first
// failure is the latest.
func summarizeTaskRuns(taskName string, runs []model.Run, total int64) uikit.TaskSummaryMsg {
	msg := uikit.TaskSummaryMsg{TaskName: taskName, Total: total, Window: len(runs)}
	for i := range runs {
		run := &runs[i]
		switch {
		case run.IsFailure:
			msg.Failed++
			if msg.LastFailure == nil {
				msg.LastFailure = run.EndedAt
			}
		case run.EndReason != nil && *run.EndReason == model.ReasonSuccess:
			msg.Success++
		default:
			msg.Other++
		}
	}
	if u, ok := uikit.UsualUsage(runs); ok {
		msg.Usual = &u
	}
	if d, ok := uikit.UsualDuration(runs); ok {
		msg.UsualDuration = &d
	}
	return msg
}

func (sm *StreamManager) FetchMetricsHistory() tea.Cmd {
	return func() tea.Msg {
		samples, err := sm.client.GetMetricsHistory(sm.streamCtx)
		return uikit.MetricsHistoryMsg{Samples: samples, Err: err}
	}
}

func listenSSE(ch <-chan apiclient.RunStreamEvent) tea.Cmd {
	return listenChannel(ch, func(event apiclient.RunStreamEvent) tea.Msg {
		return uikit.SSEEventMsg{Event: event}
	}, uikit.SSEDisconnectedMsg{})
}

// listenLogStream reports the stream's end, clean or not, as a LogDoneMsg.
func listenLogStream(runID string, ch <-chan apiclient.LogStreamMsg) tea.Cmd {
	return listenChannel(ch, func(msg apiclient.LogStreamMsg) tea.Msg {
		switch msg.Kind {
		case apiclient.LogStreamMsgKindDone, apiclient.LogStreamMsgKindErr:
			return uikit.LogDoneMsg{RunID: runID}
		}
		return uikit.LogStreamMsg{RunID: runID, LogStreamMsg: msg}
	}, uikit.LogDoneMsg{RunID: runID})
}

func (sm *StreamManager) SubscribeDaemonLogs() tea.Cmd {
	return func() tea.Msg {
		ch, err := sm.client.StreamDaemonLogs(sm.streamCtx)
		if err != nil {
			return uikit.DebugLogMsg{Message: "Daemon log stream failed: " + err.Error()}
		}
		return uikit.DaemonLogConnectedMsg{Ch: ch}
	}
}

func (sm *StreamManager) OnDaemonLogConnected(ch <-chan string) tea.Cmd {
	sm.daemonLogCh = ch
	return listenDaemonLog(ch)
}

func (sm *StreamManager) ContinueListeningDaemonLog() tea.Cmd {
	if sm.daemonLogCh != nil {
		return listenDaemonLog(sm.daemonLogCh)
	}
	return nil
}

func (sm *StreamManager) FetchUnreadCount() tea.Cmd {
	return func() tea.Msg {
		count, err := sm.client.UnreadNotificationCount(sm.streamCtx)
		return uikit.NotificationUnreadCountMsg{Count: count, Err: err}
	}
}

// FetchNotifications loads the latest page, so the panel isn't empty until a new
// event arrives.
func (sm *StreamManager) FetchNotifications() tea.Cmd {
	return sm.fetchNotifications(false)
}

// RefreshNotifications reloads that page after a reconnect, also updating rows
// already in the panel.
func (sm *StreamManager) RefreshNotifications() tea.Cmd {
	return sm.fetchNotifications(true)
}

func (sm *StreamManager) fetchNotifications(resync bool) tea.Cmd {
	return func() tea.Msg {
		page, err := sm.client.ListNotifications(sm.streamCtx, notifications.InitialPageSize, "")
		if err != nil {
			return uikit.NotificationsLoadedMsg{Err: err, Resync: resync}
		}
		return uikit.NotificationsLoadedMsg{Items: page.Items, Resync: resync}
	}
}

func (sm *StreamManager) MarkNotificationRead(id string) tea.Cmd {
	return sm.setNotificationRead(id, true)
}

func (sm *StreamManager) MarkNotificationUnread(id string) tea.Cmd {
	return sm.setNotificationRead(id, false)
}

func (sm *StreamManager) setNotificationRead(id string, read bool) tea.Cmd {
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		mark := sm.client.MarkNotificationUnread
		if read {
			mark = sm.client.MarkNotificationRead
		}
		return uikit.NotificationReadStateMsg{ID: id, Read: read, Err: mark(sm.streamCtx, id)}
	}
}

// MarkAllNotificationsRead only logs an error: the panel cleared its badge
// already, and the next unread-count event re-syncs it.
func (sm *StreamManager) MarkAllNotificationsRead() tea.Cmd {
	return func() tea.Msg {
		if err := sm.client.MarkAllNotificationsRead(sm.streamCtx); err != nil {
			return uikit.DebugLogMsg{Message: "Failed to mark all notifications read: " + err.Error()}
		}
		return nil
	}
}

func listenDaemonLog(ch <-chan string) tea.Cmd {
	return listenChannel(ch, func(line string) tea.Msg {
		return uikit.DaemonLogLineMsg{Line: line}
	}, uikit.DaemonLogDisconnectedMsg{})
}

func listenChannel[T any](ch <-chan T, onValue func(T) tea.Msg, onClosed tea.Msg) tea.Cmd {
	return func() tea.Msg {
		value, ok := <-ch
		if !ok {
			return onClosed
		}
		return onValue(value)
	}
}
