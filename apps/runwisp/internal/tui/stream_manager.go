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

// StreamManager owns SSE event subscriptions, log streaming, and data fetching.
//
// The base context is owned by this manager because each subscription derives
// a child context from it; shutting the manager down cancels every in-flight
// stream in one step. Passing context as a method parameter would require the
// caller to thread the same lifecycle context through every SSE subscribe call
// — that responsibility belongs here.
type StreamManager struct {
	streamCtx context.Context //NOSONAR: lifecycle ctx owned by the manager; cancelled via Shutdown()
	cancel    context.CancelFunc
	client    *apiclient.Client

	logCancel context.CancelFunc
	logCh     <-chan apiclient.LogStreamMsg
	// logRunID is the run ID logCh currently belongs to. ContinueListeningLog
	// checks it before reusing logCh: without this guard, a stale
	// continuation call for a superseded run (its own goroutine still
	// finishing up after StartLogStream moved on) would grab whatever
	// channel logCh currently holds and keep tagging its messages with the
	// old run's ID, silently misattributing/dropping the new run's log lines.
	logRunID string
	sseCh    <-chan apiclient.RunStreamEvent
	// lastEventID is the ID of the last app-stream event delivered to the
	// caller. SubscribeEvents sends it back as the resume cursor on
	// reconnect, so a daemon restart or network blip replays what the TUI
	// missed instead of silently skipping it.
	lastEventID string

	daemonLogCh <-chan string

	// eventsRetryDelay is how long a failed events subscribe waits before the
	// model retries it, so a daemon that is still booting isn't hammered.
	eventsRetryDelay time.Duration
}

// defaultEventsRetryDelay paces re-subscribing to the run-events stream after a
// failed connect.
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

// Shutdown cancels all active streams.
func (sm *StreamManager) Shutdown() {
	sm.cancel()
}

// SubscribeEvents connects to the SSE run-events stream, resuming from
// lastEventID (set via RecordEventID) so a reconnect after a daemon restart
// or network blip replays whatever fired during the gap instead of losing it.
// A failed connect (e.g. the daemon is still booting after a restart) comes back
// as SSEDisconnectedMsg after a short delay, which makes the model subscribe
// again; without it nothing would ever retry and the TUI would sit on stale data.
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

// RecordEventID updates the resume cursor SubscribeEvents sends on its next
// reconnect. Call it with the ID of every app-stream event as it's consumed;
// events without an ID (pings, notification updates) don't advance it.
func (sm *StreamManager) RecordEventID(id string) {
	if id != "" {
		sm.lastEventID = id
	}
}

// OnSSEConnected stores the channel and returns a command to start listening.
func (sm *StreamManager) OnSSEConnected(ch <-chan apiclient.RunStreamEvent) tea.Cmd {
	sm.sseCh = ch
	return listenSSE(ch)
}

// ContinueListeningSSE returns a command to listen for the next SSE event.
func (sm *StreamManager) ContinueListeningSSE() tea.Cmd {
	if sm.sseCh != nil {
		return listenSSE(sm.sseCh)
	}
	return nil
}

// StartLogStream opens a single line-based SSE stream for the run. fromLine
// is an absolute line anchor; pass a negative value (e.g. -execlist.LogTailLines) to
// land at the end of the log immediately. Cancels any previous stream owned
// by this manager.
func (sm *StreamManager) StartLogStream(run *model.Run, fromLine int64) tea.Cmd {
	if sm.logCancel != nil {
		sm.logCancel()
	}
	ctx, cancel := context.WithCancel(sm.streamCtx)
	sm.logCancel = cancel

	runID := run.ID
	client := sm.client

	return func() tea.Msg {
		ch, err := client.StreamLogLines(ctx, runID, fromLine)
		if err != nil {
			return uikit.LogDoneMsg{RunID: runID}
		}
		return uikit.LogStreamConnectedMsg{RunID: runID, Ch: ch}
	}
}

// FetchLogTail loads the last `tail` lines of a run's log in one REST page so
// the viewer can paint at the bottom immediately, without replaying the whole
// tail window line-by-line over SSE. The caller then opens the live stream for
// just the lines after this page.
func (sm *StreamManager) FetchLogTail(run *model.Run, tail int64) tea.Cmd {
	client := sm.client
	runID := run.ID
	ctx := sm.streamCtx
	return func() tea.Msg {
		page, err := client.GetLogPage(ctx, runID, -tail, tail)
		if err != nil {
			// Degrade gracefully: an empty tail makes the handler open the live
			// stream at the tail anchor and backfill line by line.
			return uikit.LogTailLoadedMsg{RunID: runID}
		}
		return uikit.LogTailLoadedMsg{
			RunID:     runID,
			Lines:     page.Lines,
			Total:     page.TotalLines,
			Finalized: page.Finalized,
		}
	}
}

// FetchOlderLogs fetches lines before the currently loaded range for scroll-up
// via the JSON page endpoint. beforeLine is the absolute line number of the
// first currently-loaded entry; the returned page covers
// [max(0, beforeLine-count), beforeLine).
func (sm *StreamManager) FetchOlderLogs(runID string, beforeLine, count int64) tea.Cmd {
	client := sm.client
	startLine := max(beforeLine-count, 0)
	limit := beforeLine - startLine
	if limit <= 0 {
		return nil
	}
	ctx := sm.streamCtx

	return func() tea.Msg {
		page, err := client.GetLogPage(ctx, runID, startLine, limit)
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

// FetchLineHistory loads the prior whole-region frames an anchor line animated
// through. committed is the line's final on-disk text, passed through so the
// viewer can label where the animation settled.
func (sm *StreamManager) FetchLineHistory(runID string, lineNum int64, committed string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		frames, err := client.GetLogLineHistory(ctx, runID, lineNum)
		return uikit.LogLineHistoryMsg{
			RunID:     runID,
			Line:      lineNum,
			Frames:    frames,
			Committed: committed,
			Err:       err,
		}
	}
}

// OnLogConnected stores the log channel and returns a command to start listening.
func (sm *StreamManager) OnLogConnected(runID string, ch <-chan apiclient.LogStreamMsg) tea.Cmd {
	sm.logCh = ch
	sm.logRunID = runID
	return listenLogStream(runID, ch)
}

// ContinueListeningLog returns a command to listen for the next log chunk, for
// the run that is still the one logCh belongs to. A stale call for a run that
// StartLogStream has since superseded returns nil rather than reusing the
// current channel under the old run's ID.
func (sm *StreamManager) ContinueListeningLog(runID string) tea.Cmd {
	if sm.logCh != nil && sm.logRunID == runID {
		return listenLogStream(runID, sm.logCh)
	}
	return nil
}

// CancelLogStream stops the current log stream.
func (sm *StreamManager) CancelLogStream() {
	if sm.logCancel != nil {
		sm.logCancel()
		sm.logCancel = nil
	}
	sm.logCh = nil
	sm.logRunID = ""
}

// FetchExecWindow returns a command that loads execution data for the viewport.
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

// FetchSystemStats returns a command that polls live system metrics.
func (sm *StreamManager) FetchSystemStats() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		stats, err := client.GetSystemStats(ctx)
		return uikit.SystemStatsMsg{Stats: stats, Err: err}
	}
}

// FetchDaemonInfo returns a command that re-reads /api/daemon. The daemon
// recomputes config_stale per request, so polling this keeps the
// "press R to reload" notice live.
func (sm *StreamManager) FetchDaemonInfo() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		info, err := client.GetDaemonInfo(ctx)
		return uikit.DaemonInfoMsg{Info: info, Err: err}
	}
}

// FetchTaskState returns a command that reads the live per-task state
// /api/daemon doesn't carry: which cron schedules are paused (from the CLI or
// the Web UI too), which services are stopped, each running task's CPU and
// memory use, and each task's run command.
func (sm *StreamManager) FetchTaskState() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		tasks, err := client.ListTasks(ctx)
		if err != nil {
			return uikit.TaskStateMsg{Err: err}
		}
		return taskStateMsg(tasks)
	}
}

// FetchBusyTasks returns a command that reads which tasks have a run in
// flight, so quitting can warn before it interrupts them.
func (sm *StreamManager) FetchBusyTasks() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		tasks, err := client.BusyTasks(ctx)
		return uikit.BusyTasksMsg{Tasks: tasks, Err: err}
	}
}

// taskStateMsg keys the per-task state of a /api/tasks read by task name.
func taskStateMsg(tasks []model.TaskResponse) uikit.TaskStateMsg {
	paused := make(map[string]time.Time)
	usage := make(map[string]model.ResourceUsage)
	stopped := make(map[string]bool)
	lastRuns := make(map[string]model.Run)
	lastEnded := make(map[string]model.Run)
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
		if t.ServiceStopped {
			stopped[t.Name] = true
		}
		if t.PausedAt != nil {
			paused[t.Name] = *t.PausedAt
		}
		if t.Usage != nil {
			usage[t.Name] = *t.Usage
		}
	}
	return uikit.TaskStateMsg{NextRuns: nextRuns, Paused: paused, Usage: usage, Stopped: stopped, LastRuns: lastRuns, LastEnded: lastEnded, Commands: commands}
}

// SetSchedulePaused pauses (pause=true) or resumes a task's cron schedule.
func (sm *StreamManager) SetSchedulePaused(taskName string, pause bool) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		act := client.ResumeTask
		if pause {
			act = client.PauseTask
		}
		return uikit.SchedulePauseMsg{TaskName: taskName, Paused: pause, Err: act(ctx, taskName)}
	}
}

// Reload triggers an explicit config reload (POST /api/daemon/reload). On success it
// follows up with a fresh /api/daemon read so the caller can rebuild the sidebar
// and clear the config-stale notice in one step. A reload error (e.g. a
// restart-only setting changed) is reported as-is — the running task set is
// untouched by the daemon.
func (sm *StreamManager) Reload() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		result, err := client.Reload(ctx)
		if err != nil {
			return uikit.ReloadResultMsg{Err: err}
		}
		// The reload applied; refresh the task list. If this read fails the
		// reload still stands — report it without fresh tasks.
		info, infoErr := client.GetDaemonInfo(ctx)
		if infoErr != nil {
			return uikit.ReloadResultMsg{Result: result}
		}
		return uikit.ReloadResultMsg{Result: result, Info: info}
	}
}

// RestoreRuns un-deletes every run matched by sel (the inverse of a delete).
func (sm *StreamManager) RestoreRuns(sel model.RunSelector) tea.Cmd {
	ctx := sm.streamCtx
	return sm.bulkAction("Restored", func(c *apiclient.Client) (int, error) {
		return c.BulkRestoreRuns(ctx, sel)
	})
}

// CancelRuns cancels every running/queued run matched by sel.
func (sm *StreamManager) CancelRuns(sel model.RunSelector) tea.Cmd {
	ctx := sm.streamCtx
	return sm.bulkAction("Cancelled", func(c *apiclient.Client) (int, error) {
		return c.BulkCancelRuns(ctx, sel)
	})
}

// RerunRuns triggers a fresh run for every run matched by sel.
func (sm *StreamManager) RerunRuns(sel model.RunSelector) tea.Cmd {
	ctx := sm.streamCtx
	return sm.bulkAction("Reran", func(c *apiclient.Client) (int, error) {
		refs, err := c.BulkRerunRuns(ctx, sel)
		return len(refs), err
	})
}

// DeleteRuns soft-deletes every run matched by sel and reports the selector
// back so the caller can offer an undo (restore). It answers with its own
// BulkDeleteResultMsg rather than the generic BulkActionMsg, which only flashes
// a count and would clobber the undo toast.
func (sm *StreamManager) DeleteRuns(sel model.RunSelector) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		n, err := client.BulkDeleteRuns(ctx, sel)
		return uikit.BulkDeleteResultMsg{Affected: n, Restore: sel, Err: err}
	}
}

// TriggerRun starts a run of taskName with params (nil for the defaults).
// retry marks the result as a re-run of an earlier execution.
func (sm *StreamManager) TriggerRun(taskName string, params map[string]*string, retry bool) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		run, err := client.TriggerRun(ctx, taskName, params, "ui")
		return uikit.TriggerRunMsg{TaskName: taskName, Run: run, Err: err, Retry: retry}
	}
}

// RestartService cancels and restarts every instance of a service.
func (sm *StreamManager) RestartService(taskName string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		err := client.RestartTask(ctx, taskName, "ui")
		return uikit.RestartServiceMsg{TaskName: taskName, Err: err}
	}
}

// StopService stops a service until it is started again or the daemon restarts.
func (sm *StreamManager) StopService(taskName string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		err := client.StopTask(ctx, taskName)
		return uikit.StopServiceMsg{TaskName: taskName, Err: err}
	}
}

// StopRun stops one running execution of taskName.
func (sm *StreamManager) StopRun(runID, taskName string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		err := client.StopRun(ctx, runID)
		return uikit.StopRunMsg{TaskName: taskName, Err: err}
	}
}

// DeleteRun soft-deletes one run through the same bulk selector the Web UI
// uses, so both surfaces exercise one delete path.
func (sm *StreamManager) DeleteRun(runID, taskName string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		_, err := client.BulkDeleteRuns(ctx, model.RunSelector{IDs: []string{runID}})
		return uikit.DeleteRunMsg{RunID: runID, TaskName: taskName, Err: err}
	}
}

// FetchRun loads one run by ID for opening in the exec view.
func (sm *StreamManager) FetchRun(runID string) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		run, err := client.GetRun(ctx, runID)
		return uikit.OpenRunMsg{Run: run, RunID: runID, Err: err}
	}
}

// bulkAction wraps a bulk client call as a tea.Cmd yielding a BulkActionMsg.
func (sm *StreamManager) bulkAction(verb string, fn func(*apiclient.Client) (int, error)) tea.Cmd {
	client := sm.client
	return func() tea.Msg {
		n, err := fn(client)
		return uikit.BulkActionMsg{Action: verb, Affected: n, Err: err}
	}
}

// FetchDashboardRuns loads what the dashboard shows of the run list: the
// count of every run recorded and the running runs.
func (sm *StreamManager) FetchDashboardRuns() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		// One row is enough: the call is only for the count of every run.
		_, total, err := client.ListRuns(ctx, apiclient.RunsParams{Limit: 1})
		if err != nil {
			return uikit.DashboardRunsMsg{Err: err}
		}
		running, _, err := client.ListRuns(ctx, apiclient.RunsParams{
			Limit: dashboard.RunningLimit, Status: string(model.PhaseRunning), SortField: "startedAt", SortDirection: "desc",
		})
		return uikit.DashboardRunsMsg{Running: running, Total: total, Err: err}
	}
}

// FetchRunActivity loads the dashboard's runs-per-hour chart for the day
// ending with the current hour.
func (sm *StreamManager) FetchRunActivity() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		a, err := client.GetRunActivity(ctx, dashboard.ActivityWindowStart(time.Now()), dashboard.ActivityHours)
		return uikit.RunActivityMsg{Activity: a, Err: err}
	}
}

// taskSummaryWindow is how many recent runs FetchTaskSummary classifies for the
// on-demand task-detail panel. The all-time total comes from the same response's
// row count; the success/failed breakdown is over this recent window so the
// panel reflects current health rather than an all-time tally skewed by ancient
// failures.
const taskSummaryWindow = 100

// FetchTaskSummary returns a command that loads the per-task health figures for
// the task-detail panel: the all-time run count plus a success/failed/other
// breakdown over the most recent runs. It reuses the existing per-task runs
// endpoint rather than a dedicated aggregate, so no new server surface is
// needed.
func (sm *StreamManager) FetchTaskSummary(taskName string) tea.Cmd {
	if taskName == "" {
		return nil
	}
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		runs, total, err := client.ListRuns(ctx, apiclient.RunsParams{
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

// summarizeTaskRuns classifies a newest-first page of runs into the
// success/failed/other breakdown the task-detail panel shows. It is pure so the
// classification is testable without a client, and it reads the run's persisted
// IsFailure bit (the task's `failures` policy applied at termination) so it can
// never drift from every other failure readout. Runs must be ordered
// newest-first so the first failure encountered is the most recent.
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

// FetchMetricsHistory returns a command that fetches historical system metrics.
func (sm *StreamManager) FetchMetricsHistory() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		samples, err := client.GetMetricsHistory(ctx)
		return uikit.MetricsHistoryMsg{Samples: samples, Err: err}
	}
}

// listenSSE waits for the next event from the SSE channel.
func listenSSE(ch <-chan apiclient.RunStreamEvent) tea.Cmd {
	return listenChannel(ch, func(event apiclient.RunStreamEvent) tea.Msg {
		return uikit.SSEEventMsg{Event: event}
	}, uikit.SSEDisconnectedMsg{})
}

// listenLogStream waits for the next message from the line-based SSE channel.
// Each delivered LogStreamMsg is mapped onto its concrete TUI message type.
func listenLogStream(runID string, ch <-chan apiclient.LogStreamMsg) tea.Cmd {
	return listenChannel(ch, func(msg apiclient.LogStreamMsg) tea.Msg {
		switch msg.Kind {
		case apiclient.LogStreamMsgKindLine:
			return uikit.LogLineMsg{RunID: runID, Line: msg.Line}
		case apiclient.LogStreamMsgKindRegion:
			return uikit.LogRegionMsg{RunID: runID, Stream: msg.Region.Stream, Epoch: msg.Region.Epoch, Rows: msg.Region.Rows}
		case apiclient.LogStreamMsgKindRotated:
			return uikit.LogRotatedMsg{RunID: runID, FirstAvailable: msg.Rotated.FirstAvailable}
		case apiclient.LogStreamMsgKindDropped:
			return uikit.LogDroppedMsg{RunID: runID, After: msg.Dropped.After, Count: msg.Dropped.Count}
		case apiclient.LogStreamMsgKindDone:
			return uikit.LogDoneMsg{RunID: runID, FinalLine: msg.Done.FinalLine}
		case apiclient.LogStreamMsgKindErr:
			return uikit.LogDoneMsg{RunID: runID}
		}
		return nil
	}, uikit.LogDoneMsg{RunID: runID})
}

// SubscribeDaemonLogs connects to the daemon log SSE stream.
func (sm *StreamManager) SubscribeDaemonLogs() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		ch, err := client.StreamDaemonLogs(ctx)
		if err != nil {
			return uikit.DebugLogMsg{Message: "Daemon log stream failed: " + err.Error()}
		}
		return uikit.DaemonLogConnectedMsg{Ch: ch}
	}
}

// OnDaemonLogConnected stores the channel and returns a command to start listening.
func (sm *StreamManager) OnDaemonLogConnected(ch <-chan string) tea.Cmd {
	sm.daemonLogCh = ch
	return listenDaemonLog(ch)
}

// ContinueListeningDaemonLog returns a command to listen for the next daemon log line.
func (sm *StreamManager) ContinueListeningDaemonLog() tea.Cmd {
	if sm.daemonLogCh != nil {
		return listenDaemonLog(sm.daemonLogCh)
	}
	return nil
}

// FetchUnreadCount returns a command that loads the snapshot unread count.
func (sm *StreamManager) FetchUnreadCount() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		count, err := client.UnreadNotificationCount(ctx)
		return uikit.NotificationUnreadCountMsg{Count: count, Err: err}
	}
}

// FetchNotifications returns a command that loads the most recent page of
// notifications. The result seeds the panel so the expanded view isn't empty
// while the SSE stream waits for new events.
func (sm *StreamManager) FetchNotifications() tea.Cmd {
	return sm.fetchNotifications(false)
}

// RefreshNotifications reloads the most recent page after a reconnect resync,
// updating rows already in the panel as well as adding missed ones.
func (sm *StreamManager) RefreshNotifications() tea.Cmd {
	return sm.fetchNotifications(true)
}

func (sm *StreamManager) fetchNotifications(resync bool) tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		page, err := client.ListNotifications(ctx, notifications.InitialPageSize, "")
		if err != nil {
			return uikit.NotificationsLoadedMsg{Err: err, Resync: resync}
		}
		return uikit.NotificationsLoadedMsg{Items: page.Items, Resync: resync}
	}
}

// MarkNotificationRead persists a single notification's read state.
func (sm *StreamManager) MarkNotificationRead(id string) tea.Cmd {
	if id == "" {
		return nil
	}
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		err := client.MarkNotificationRead(ctx, id)
		return uikit.NotificationReadStateMsg{ID: id, Read: true, Err: err}
	}
}

// MarkAllNotificationsRead persists a "mark every unread row read" action. The
// panel clears its badge optimistically; on failure the next SSE unread-count
// event re-syncs, so this only surfaces an error to the debug log.
func (sm *StreamManager) MarkAllNotificationsRead() tea.Cmd {
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		if err := client.MarkAllNotificationsRead(ctx); err != nil {
			return uikit.DebugLogMsg{Message: "Failed to mark all notifications read: " + err.Error()}
		}
		return nil
	}
}

// MarkNotificationUnread clears a single notification's read state.
func (sm *StreamManager) MarkNotificationUnread(id string) tea.Cmd {
	if id == "" {
		return nil
	}
	client := sm.client
	ctx := sm.streamCtx
	return func() tea.Msg {
		err := client.MarkNotificationUnread(ctx, id)
		return uikit.NotificationReadStateMsg{ID: id, Read: false, Err: err}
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
