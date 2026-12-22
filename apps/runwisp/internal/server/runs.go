// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/go-chi/chi/v5"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify/channel/inapp"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
)

// appStreamPingInterval is how often pumpAppStream sends a keepalive ping
// (and roughly how often a system sample arrives) on an otherwise idle
// connection — the longest gap sseWriteTimeout below must cover.
const appStreamPingInterval = 30 * time.Second

// sse.WriteTimeout is a per-send write deadline that huma's sse package sets
// on every message and never clears — in practice it caps the max gap
// between sends on a stream, not any one write's duration. Its 5s default
// raced the 5s system-metrics sample (internal/server/server.go) and reset
// the HTTP/2 stream every few seconds on an otherwise idle connection,
// flashing the Web UI "offline". It's a package-level global (set once, not
// per-server) to avoid a data race across parallel servers/tests.
func init() {
	sse.WriteTimeout = 2 * appStreamPingInterval
}

func (srv *Server) registerProtectedHumaRoutes(r chi.Router) {
	protectedAPI := srv.subAPI(r)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getDaemonInfo",
		Method:      http.MethodGet,
		Path:        "/api/daemon",
		Summary:     "Get daemon info",
		Tags:        []string{"System"},
	}, srv.humaGetInfo)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getSystemStats",
		Method:      http.MethodGet,
		Path:        "/api/system",
		Summary:     "Get system statistics",
		Tags:        []string{"System"},
	}, srv.humaGetSystemStats)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getUsageHistory",
		Method:      http.MethodGet,
		Path:        "/api/system/usage",
		Summary:     "Get the machine's CPU and memory history, by task",
		Description: "The machine's CPU and memory, RunWisp's own and each task's, on one grid of up to about 720 buckets. Buckets are 5 seconds long when since is within the last hour, 15 seconds within the last day, 30 seconds within the last 3 days, 15 minutes within the last 7 days and 30 minutes beyond, merged further where the range holds more; kept for 30 days. CPU is the average over a bucket as a percentage of the whole machine (100 = every core busy), memory the highest reading. Tasks that used nothing in the range are left out.",
		Tags:        []string{"System"},
	}, srv.humaGetUsageHistory)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "reload",
		Method:      http.MethodPost,
		Path:        "/api/daemon/reload",
		Summary:     "Reload runwisp.toml",
		Description: "Re-reads the config file, reconciles the live task set (added/changed/removed) and applies changed daemon-wide settings. Validate-first: a config that fails to load or changes a restart-only setting is rejected and nothing is applied.",
		Tags:        []string{"System"},
	}, srv.humaReload)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getMetricsHistory",
		Method:      http.MethodGet,
		Path:        "/api/system/metrics",
		Summary:     "Get historical system metrics",
		Tags:        []string{"System"},
	}, srv.humaGetMetricsHistory)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "listTasks",
		Method:      http.MethodGet,
		Path:        "/api/tasks",
		Summary:     "List all tasks",
		Tags:        []string{"Tasks"},
	}, srv.humaListTasks)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getTask",
		Method:      http.MethodGet,
		Path:        "/api/tasks/{taskName}",
		Summary:     "Get a single task by name",
		Tags:        []string{"Tasks"},
	}, srv.humaGetTask)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "listRuns",
		Method:      http.MethodGet,
		Path:        "/api/runs",
		Summary:     "List all runs",
		Tags:        []string{"Runs"},
	}, srv.humaListRuns)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getRunSummary",
		Method:      http.MethodGet,
		Path:        "/api/runs/summary",
		Summary:     "Get aggregate run statistics",
		Tags:        []string{"Runs"},
	}, srv.humaGetRunSummary)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getRunActivity",
		Method:      http.MethodGet,
		Path:        "/api/runs/activity",
		Summary:     "Count runs per hour by outcome",
		Tags:        []string{"Runs"},
	}, srv.humaGetRunActivity)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getRun",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}",
		Summary:     "Get a single run by ID",
		Tags:        []string{"Runs"},
	}, srv.humaGetRun)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getRunUsage",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/usage",
		Summary:     "Get a run's CPU and memory history",
		Description: "Oldest first. Each point holds the average CPU and the highest memory reading inside its stretch of time, 2 seconds long in a run's first minute and up to 64 seconds from about 31 minutes on; a long history is merged further, to at most about a thousand points. A gap between two points means nothing was measured there. Empty for a run that was never measured, such as one that ended within a moment or doesn't run as a process on this host.",
		Tags:        []string{"Runs"},
	}, srv.humaGetRunUsage)

	runTask := runTaskOperation()
	// Only here: a hook token is checked even with RUNWISP_AUTH=off.
	runTask.Description += " With `RUNWISP_AUTH=off`, a parameter that puts free text into an agent's prompt is refused over the network (403) unless `RUNWISP_ALLOW=agent-replies`."
	runTask.Errors = append(runTask.Errors, http.StatusForbidden)
	huma.Register(protectedAPI, runTask, srv.humaTriggerRun)
	huma.Register(protectedAPI, startTaskOperation(), srv.humaStartTask)
	huma.Register(protectedAPI, restartTaskOperation(), srv.humaRestartTask)
	huma.Register(protectedAPI, stopTaskOperation(), srv.humaStopTask)
	huma.Register(protectedAPI, huma.Operation{
		OperationID:   "pauseTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/pause",
		Summary:       "Pause a task's cron schedule",
		Description:   "Skips the task's cron ticks until it is resumed. Skipped ticks record no runs and are not caught up on resume; manual runs keep working. The pause survives reloads and daemon restarts, and a reload that removes the task's cron, turns it into a service, or sets manual_trigger = false clears it. Pausing a paused task is a no-op that keeps the original pausedAt. 403 when manual_trigger = false; 409 for a service, a task without cron, a task a system cron daemon still holds, or a daemon whose scheduling the station owns.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}, srv.humaPauseTask)
	huma.Register(protectedAPI, huma.Operation{
		OperationID:   "resumeTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/resume",
		Summary:       "Resume a task's paused cron schedule",
		Description:   "Lifts a pause set with POST /api/tasks/{taskName}/pause; the task fires again from its next tick. Ticks skipped while paused are not caught up. A no-op when the schedule isn't paused. 403 when manual_trigger = false; 409 on a daemon whose scheduling the station owns.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}, srv.humaResumeTask)

	huma.Register(protectedAPI, huma.Operation{
		OperationID:   "deleteRun",
		Method:        http.MethodDelete,
		Path:          "/api/runs/{runId}",
		Summary:       "Delete a run",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}, srv.humaDeleteRun)

	huma.Register(protectedAPI, huma.Operation{
		OperationID:   "stopRun",
		Method:        http.MethodPost,
		Path:          "/api/runs/{runId}/stop",
		Summary:       "Stop a running task",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}, srv.humaStopRun)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getChat",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/chat",
		Summary:     "Get the agent chat a run belongs to",
		Description: "Every turn of the chat, whichever of its runs is asked for. 404 for a run no agent worked in.",
		Tags:        []string{"Runs"},
	}, srv.humaGetChat)

	huma.Register(protectedAPI, huma.Operation{
		OperationID:   "replyToChat",
		Method:        http.MethodPost,
		Path:          "/api/runs/{runId}/reply",
		Summary:       "Reply to an agent chat",
		Description:   "Continues the chat as a new run that only runs the agent, and returns it. 409 while the chat's last turn is still running. With `RUNWISP_AUTH=off`, allowed over the network only with `RUNWISP_ALLOW=agent-replies`.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusCreated,
	}, srv.humaReply)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "answerChat",
		Method:      http.MethodPost,
		Path:        "/api/runs/{runId}/answer",
		Summary:     "Answer an agent's question",
		Description: "Allows or refuses the tool call an agent with `agent_permissions = \"ask\"` waits on, and returns the run that goes on: this one while the agent is still waiting, else a new one that continues the chat. 409 when the question is not open any more. With `RUNWISP_AUTH=off`, allowed over the network only with `RUNWISP_ALLOW=agent-replies`.",
		Tags:        []string{"Runs"},
	}, srv.humaAnswer)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "bulkDeleteRuns",
		Method:      http.MethodPost,
		Path:        "/api/runs/bulk/delete",
		Summary:     "Soft-delete every run matched by the selector",
		Description: "Marks matching terminal runs as deleted. Rows remain on disk for a short undo window before the purger reclaims them.",
		Tags:        []string{"Runs"},
	}, srv.humaBulkDeleteRuns)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "bulkRestoreRuns",
		Method:      http.MethodPost,
		Path:        "/api/runs/bulk/restore",
		Summary:     "Restore soft-deleted runs matching the selector",
		Tags:        []string{"Runs"},
	}, srv.humaBulkRestoreRuns)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "bulkStopRuns",
		Method:      http.MethodPost,
		Path:        "/api/runs/bulk/stop",
		Summary:     "Stop every running run matched by the selector",
		Tags:        []string{"Runs"},
	}, srv.humaBulkStopRuns)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "bulkRerunRuns",
		Method:      http.MethodPost,
		Path:        "/api/runs/bulk/rerun",
		Summary:     "Re-run the unique tasks behind the selector's runs",
		Tags:        []string{"Runs"},
	}, srv.humaBulkRerunRuns)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getLogPage",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/log",
		Summary:     "Get a page of log lines",
		Description: "Returns a JSON page of absolute-line-numbered log entries. Use `from` (negative for tail) and `limit` to window the result.",
		Tags:        []string{"Logs"},
	}, srv.humaGetLogPage)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getLogRaw",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/log/raw",
		Summary:     "Download the run's full log as text/plain",
		Description: "Concatenates the rotated-away segment (`.log.prev`) and current segment so a single download captures the operator-visible byte stream.",
		Tags:        []string{"Logs"},
		// humaGetLogRaw returns a huma.StreamResponse (see logs.go) so it can
		// copy the log straight to the response writer instead of buffering it;
		// huma has no field to reflect a schema/content-type from in that case,
		// so both are declared explicitly here, the same way sse.Register
		// documents its own streamed responses. `format: binary` is the
		// standard OpenAPI way to describe an opaque byte stream body.
		Responses: map[string]*huma.Response{
			"200": {
				Description: "The full log as plain text.",
				Content: map[string]*huma.MediaType{
					"text/plain; charset=utf-8": {
						Schema: &huma.Schema{
							Type:   huma.TypeString,
							Format: "binary",
						},
					},
				},
			},
		},
	}, srv.humaGetLogRaw)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "getLogLineHistory",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/log/line/{lineNumber}/history",
		Summary:     "Get the frame history of a settled progress bar / redraw line",
		Description: "Returns the prior whole-region frames a progress bar or multi-line redraw passed through before settling into the committed line. Empty unless the line's `frame_count` is non-zero.",
		Tags:        []string{"Logs"},
	}, srv.humaGetLogLineHistory)

	huma.Register(protectedAPI, huma.Operation{
		OperationID: "searchLogs",
		Method:      http.MethodGet,
		Path:        "/api/tasks/{taskName}/log/search",
		Summary:     "Search log lines across runs of a task",
		Description: "Streams on disk through the task's runs newest-first and returns matching lines. Pure on-demand scan; no index is maintained. Use `cursor` to paginate beyond the per-request hit/run budget.",
		Tags:        []string{"Logs"},
	}, srv.humaSearchLogs)

	srv.registerLocalCredentialsRoute(protectedAPI)
	srv.registerViewerPasswordRoute(protectedAPI)
	srv.registerCreateLaunchTicketRoute(protectedAPI)
	srv.registerAppStreamSSE(protectedAPI)
	srv.registerLogSSE(protectedAPI)
	srv.registerChatSSE(protectedAPI)
	srv.registerDaemonLogSSE(protectedAPI)
	srv.registerNotificationsRoutes(protectedAPI)
}

func (srv *Server) humaListTasks(ctx context.Context, input *struct{}) (*TasksOutput, error) {
	return &TasksOutput{Body: TasksResponseBody{Items: srv.runService.ListTasks(ctx)}}, nil
}

func (srv *Server) humaGetTask(ctx context.Context, input *TaskNameInput) (*TaskOutput, error) {
	task, err := srv.runService.GetTask(ctx, input.TaskName)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch task")
	}
	return &TaskOutput{Body: *task}, nil
}

func (srv *Server) humaListRuns(ctx context.Context, input *RunsQueryInput) (*RunsOutput, error) {
	result, err := srv.runService.ListRuns(ctx, input.toRunQuery())
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to get runs")
	}
	return &RunsOutput{Body: *result}, nil
}

func (srv *Server) humaGetRunSummary(ctx context.Context, input *struct{}) (*RunSummaryOutput, error) {
	summary, err := srv.db.GetRunSummary(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("Failed to get run summary")
	}
	return &RunSummaryOutput{Body: *summary}, nil
}

func (srv *Server) humaGetRunActivity(ctx context.Context, input *RunActivityInput) (*RunActivityOutput, error) {
	since := input.Since
	if since.IsZero() {
		since = time.Now().Truncate(time.Hour).Add(-time.Duration(input.Hours-1) * time.Hour)
	}
	activity, err := srv.db.GetRunActivity(ctx, since, input.Hours)
	if err != nil {
		return nil, huma.Error500InternalServerError("Failed to get run activity")
	}
	return &RunActivityOutput{Body: *activity}, nil
}

// The four control operations are defined once and registered twice: as the
// session routes above, and through hookOperation as their token-authenticated
// /api/hooks mirrors (see hooks.go). They are functions, not shared vars, so
// each registration gets its own copy for huma to fill in.

func runTaskOperation() huma.Operation {
	return huma.Operation{
		OperationID:   "runTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/run",
		Summary:       "Trigger a new run",
		Description:   "Triggers the task and returns the pending run immediately. Pass `wait=true` to instead hold the request open until the run finishes and return it with its exit code and end reason — a one-call alternative to triggering then polling.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusCreated,
	}
}

func startTaskOperation() huma.Operation {
	return huma.Operation{
		OperationID:   "startTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/start",
		Summary:       "Start a service, or trigger a task",
		Description:   "For a service: un-parks it (if operator-stopped) and fills empty instance slots; already-running instances are left alone. For a task: triggers a run, unless one is already active or queued, in which case this is a no-op. With `wait=true` on a task: returns 200 and the started (or already active) run once it ends.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}
}

func restartTaskOperation() huma.Operation {
	return huma.Operation{
		OperationID:   "restartTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/restart",
		Summary:       "Restart all instances of a service, or a task's run",
		Description:   "For a service: bounces every instance (starting it if it was stopped). For a task: cancels any active run, waits for it to end, then triggers exactly one fresh run. With `wait=true` on a task: returns 200 and the fresh run once it ends.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}
}

func stopTaskOperation() huma.Operation {
	return huma.Operation{
		OperationID:   "stopTask",
		Method:        http.MethodPost,
		Path:          "/api/tasks/{taskName}/stop",
		Summary:       "Stop a service for the daemon's lifetime, or a task's runs",
		Description:   "For a service: cancels every live instance and marks it stopped; the supervisor stops refilling slots until a restart is issued or the daemon is restarted. For a task: cancels any active run and drops anything queued; the cron schedule keeps firing (pause it with POST /api/tasks/{taskName}/pause). With `wait=true`: returns once everything has ended, or 409 if that takes longer than waitTimeout.",
		Tags:          []string{"Runs"},
		DefaultStatus: http.StatusNoContent,
	}
}

func (srv *Server) humaTriggerRun(ctx context.Context, input *TriggerRunInput) (*RunOutput, error) {
	var params map[string]*string
	if input.Body != nil {
		params = input.Body.Params
	}
	if !srv.repliesAllowed(ctx) {
		task, _ := srv.tasks.Get(input.TaskName)
		if param := task.PromptText(params); param != "" {
			return nil, huma.Error403Forbidden(fmt.Sprintf(
				"%s goes into the agent's prompt, which network clients can't write while RUNWISP_AUTH=off; set RUNWISP_ALLOW=agent-replies to allow it", param))
		}
	}
	run, err := srv.runService.TriggerRunAndWait(ctx, input.TaskName, params, viaToTriggeredBy(input.Via), input.duration())
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to trigger run")
	}
	return &RunOutput{Body: *run}, nil
}

func (srv *Server) humaStartTask(ctx context.Context, input *TaskControlInput) (*WaitedRunOutput, error) {
	run, err := srv.runService.StartTask(ctx, input.TaskName, viaToTriggeredBy(input.Via), input.duration())
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to start task")
	}
	return waitedRun(run, input.duration()), nil
}

func (srv *Server) humaRestartTask(ctx context.Context, input *TaskControlInput) (*WaitedRunOutput, error) {
	run, err := srv.runService.RestartTask(ctx, input.TaskName, viaToTriggeredBy(input.Via), input.duration())
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to restart task")
	}
	return waitedRun(run, input.duration()), nil
}

func (srv *Server) humaStopTask(ctx context.Context, input *TaskStopInput) (*struct{}, error) {
	if err := srv.runService.StopTask(ctx, input.TaskName, input.duration()); err != nil {
		return nil, mapDomainError(ctx, err, "Failed to stop task")
	}
	return nil, nil
}

func (srv *Server) humaPauseTask(ctx context.Context, input *TaskNameInput) (*struct{}, error) {
	if err := srv.runService.PauseTask(ctx, input.TaskName); err != nil {
		return nil, mapDomainError(ctx, err, "Failed to pause schedule")
	}
	return nil, nil
}

func (srv *Server) humaResumeTask(ctx context.Context, input *TaskNameInput) (*struct{}, error) {
	if err := srv.runService.ResumeTask(ctx, input.TaskName); err != nil {
		return nil, mapDomainError(ctx, err, "Failed to resume schedule")
	}
	return nil, nil
}

func (srv *Server) humaGetRun(ctx context.Context, input *RunIDInput) (*RunOutput, error) {
	run, err := srv.runService.GetRun(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch run")
	}
	return &RunOutput{Body: *run}, nil
}

// usagePointsWanted is what a long CPU and memory history is merged down to;
// the response can hold up to about twice as many.
const usagePointsWanted = 500

func (srv *Server) humaGetRunUsage(ctx context.Context, input *RunUsageInput) (*RunUsageOutput, error) {
	run, err := srv.runService.GetRun(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch run")
	}
	chunks, err := srv.usageChunks(ctx, run.ID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch run usage")
	}
	// Chunks come oldest first: one whose successor starts by since ends before
	// it, so a long-running service's older history isn't decoded at all.
	for len(chunks) > 1 && !input.Since.IsZero() && chunks[1].StartMs <= input.Since.UnixMilli() {
		chunks = chunks[1:]
	}
	points := []model.UsagePoint{}
	for _, c := range chunks {
		p, err := procstat.Decode(c)
		if err != nil {
			return nil, mapDomainError(ctx, err, "Failed to read run usage")
		}
		points = append(points, p...)
	}
	// The last point spans its whole bucket, past the run's end.
	if n := len(points); n > 0 && run.EndedAt != nil {
		last := &points[n-1]
		last.EndAt = max(last.StartAt+1, min(last.EndAt, run.EndedAt.UnixMilli()))
	}
	if !input.Since.IsZero() {
		since := input.Since.UnixMilli()
		points = slices.DeleteFunc(points, func(p model.UsagePoint) bool { return p.EndAt <= since })
	}
	return &RunUsageOutput{Body: RunUsageBody{Points: procstat.Downsample(points, usagePointsWanted)}}, nil
}

// maxUsageRange is the longest range the machine history is asked for: what it
// keeps, and a day of slack.
const maxUsageRange = 31 * 24 * time.Hour

func (srv *Server) humaGetUsageHistory(ctx context.Context, input *UsageHistoryInput) (*UsageHistoryOutput, error) {
	until := input.Until
	if until.IsZero() {
		until = time.Now()
	}
	since := input.Since
	if since.IsZero() {
		since = until.Add(-time.Hour)
	}
	if !since.Before(until) || until.Sub(since) > maxUsageRange {
		return nil, huma.Error400BadRequest("since must be before until, at most 31 days apart")
	}
	h, err := srv.usageHistory(ctx, since, until)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to fetch usage history")
	}
	return &UsageHistoryOutput{Body: h}, nil
}

func (srv *Server) humaDeleteRun(ctx context.Context, input *RunIDInput) (*struct{}, error) {
	if err := srv.runService.DeleteRun(ctx, input.RunID); err != nil {
		return nil, mapDomainError(ctx, err, "Failed to delete run")
	}
	return nil, nil
}

func (srv *Server) humaStopRun(ctx context.Context, input *RunIDInput) (*struct{}, error) {
	if err := srv.runService.StopRun(ctx, input.RunID); err != nil {
		return nil, mapDomainError(ctx, err, "Failed to stop run")
	}
	return nil, nil
}

func (srv *Server) humaBulkDeleteRuns(ctx context.Context, input *BulkRunSelectorInput) (*BulkAffectedOutput, error) {
	deleted, skipped, err := srv.runService.bulkSoftDelete(ctx, input.Body)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to delete runs")
	}
	return &BulkAffectedOutput{Body: BulkAffectedBody{Affected: len(deleted), Deleted: deleted, Skipped: skipped}}, nil
}

func (srv *Server) humaBulkRestoreRuns(ctx context.Context, input *BulkRunSelectorInput) (*BulkAffectedOutput, error) {
	n, err := srv.runService.bulkRestore(ctx, input.Body)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to restore runs")
	}
	return &BulkAffectedOutput{Body: BulkAffectedBody{Affected: n}}, nil
}

func (srv *Server) humaBulkStopRuns(ctx context.Context, input *BulkRunSelectorInput) (*BulkAffectedOutput, error) {
	n, err := srv.runService.bulkCancel(ctx, input.Body)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to cancel runs")
	}
	return &BulkAffectedOutput{Body: BulkAffectedBody{Affected: n}}, nil
}

func (srv *Server) humaBulkRerunRuns(ctx context.Context, input *BulkRunSelectorInput) (*BulkRerunOutput, error) {
	triggered, err := srv.runService.bulkRerun(ctx, input.Body)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to rerun")
	}
	return &BulkRerunOutput{Body: BulkRerunBody{Triggered: triggered}}, nil
}

// AppStreamInput carries the resume cursor for the app-event SSE stream. A
// browser reconnecting the same EventSource resends Last-Event-ID natively; a
// freshly opened EventSource (e.g. after a cross-tab leader handoff) has an
// empty Last-Event-ID, so the client passes the last id it saw as a query
// param instead. The header wins when both are present.
type AppStreamInput struct {
	LastEventID    string `header:"Last-Event-ID" doc:"Native SSE resume cursor; takes precedence over the lastEventId query"`
	LastEventQuery string `query:"lastEventId" doc:"Explicit resume id for a fresh EventSource whose native Last-Event-ID is empty (cross-tab leader handoff)"`
}

// resolveResumeID picks the SSE resume cursor: the native Last-Event-ID header
// when present and valid, else the lastEventId query fallback, else 0 (start
// from live with no replay).
func resolveResumeID(header, query string) int {
	if n, ok := parseResumeID(header); ok {
		return int(n)
	}
	if n, ok := parseResumeID(query); ok {
		return int(n)
	}
	return 0
}

func (srv *Server) registerAppStreamSSE(api huma.API) {
	sse.Register(api, huma.Operation{
		OperationID: "streamAppEvents",
		Method:      http.MethodGet,
		Path:        "/api/events/stream",
		Summary:     "Stream live application events",
		Description: "Single Server-Sent Events feed the web UI holds open per tab: run lifecycle events, periodic system resource samples, config-staleness flips, task-list changes (a schedule paused or resumed, a service stopped or started, a reload applied), and in-app notifications. Each event carries an id that grows within a daemon run and never repeats across restarts; a reconnecting client resumes from Last-Event-ID (or the lastEventId query) and replays what it missed. If the cursor cannot be satisfied (the daemon restarted, or more events passed than the replay buffer holds), or in-app notifications are on (they are not replayed), a resync event follows the first ping: events were lost, so refetch state over REST. Ping and resync carry no id.",
		Tags:        []string{"Runs"},
		Errors:      []int{http.StatusServiceUnavailable},
		Middlewares: srv.streamGate(api, nil),
	}, map[string]any{
		"run.created":                      RunCreatedEvent{},
		"run.started":                      RunStartedEvent{},
		"run.completed":                    RunCompletedEvent{},
		"run.failed":                       RunFailedEvent{},
		"run.updated":                      RunUpdatedEvent{},
		"run.deleted":                      RunDeletedSSEEvent{},
		"system":                           SystemSampleSSEEvent{},
		"config.stale":                     ConfigStaleSSEEvent{},
		"tasks.changed":                    TasksChangedSSEEvent{},
		inapp.UpdateTypeCreated:            NotificationCreatedEvent{},
		inapp.UpdateTypeUpdated:            NotificationUpdatedEvent{},
		inapp.UpdateTypeUnreadCountChanged: NotificationUnreadCountEvent{},
		"ping":                             PingEvent{},
		"resync":                           ResyncEvent{},
	}, srv.appStreamHandler)
}

// appStreamHandler is the SSE callback for the unified app event stream. It
// subscribes to the live feed (via the shared appEventLog) and, when notify is
// enabled, the notification hub, then flushes headers, replays any events the client missed since its
// Last-Event-ID, and relays everything plus periodic pings over the one
// connection until the client disconnects. Folding these onto a single stream
// is what keeps a browser tab to one EventSource instead of three.
func (srv *Server) appStreamHandler(ctx context.Context, input *AppStreamInput, send sse.Sender) {
	ctx, cancelShutdown := srv.withShutdown(ctx)
	defer cancelShutdown()

	// Subscribe to both feeds before any write: the initial ping and the
	// replay flush below can block on network writes, the hub has no replay
	// of its own, and a fresh client (no Last-Event-ID) gets no appEvents
	// replay either. Anything published during those writes would otherwise
	// reach nobody; subscribing first queues it in this subscriber's buffered
	// channels instead. Clients treat the ping as "connected", so everything
	// published after they see it must reach them.
	var notifyCh <-chan inapp.Update
	if srv.notifyHub != nil {
		nsub, unsubscribe := srv.notifyHub.Subscribe()
		defer unsubscribe()
		notifyCh = nsub.Channel()
	}

	resumeID := resolveResumeID(input.LastEventID, input.LastEventQuery)
	replay, sub, unsub := srv.appEvents.subscribe(resumeID)
	defer unsub()

	// Flush response headers immediately so SSE clients (e.g. EventSource
	// polyfill using fetch) receive the 200 + text/event-stream header
	// without waiting for the first real event. No id: this ping is outside
	// the event sequence and must not perturb the browser's lastEventId.
	if err := send(sse.Message{Data: PingEvent{}}); err != nil {
		return
	}

	// The client lost events no replay can restore and must refetch its state:
	// its cursor is gone (daemon restarted, or the gap outgrew the ring), or it
	// is resuming while notifications are on, which ride the stream without ids
	// or replay (a cross-tab leader handoff never looks like a disconnect).
	// No id, like ping, so it never moves the browser's lastEventId.
	if sub.resync || (resumeID > 0 && notifyCh != nil) {
		if err := send(sse.Message{Data: ResyncEvent{}}); err != nil {
			return
		}
	}

	for _, e := range replay {
		if err := send(sse.Message{IDString: strconv.Itoa(e.id), Data: toSSEEventData(e.ev)}); err != nil {
			return
		}
	}

	srv.pumpAppStream(ctx, sub, notifyCh, send)
}

// pumpAppStream relays live bus events (with their sequence id), in-app
// notifications, and periodic keepalive pings to the SSE client, returning when
// the context is cancelled, the subscriber overflows, or a send fails. notifyCh
// is nil when notify is disabled (a nil channel blocks forever in select, so
// that arm simply never fires).
func (srv *Server) pumpAppStream(ctx context.Context, sub *appSub, notifyCh <-chan inapp.Update, send sse.Sender) {
	ticker := time.NewTicker(appStreamPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.dead:
			// Overflowed: the client fell behind. Drop the connection so it
			// reconnects and replays from its last id rather than losing events.
			return
		case e := <-sub.ch:
			if err := send(sse.Message{IDString: strconv.Itoa(e.id), Data: toSSEEventData(e.ev)}); err != nil {
				return
			}
		case u, ok := <-notifyCh:
			if !ok {
				notifyCh = nil
				continue
			}
			// Notifications ride a separate DB-backed hub; no id so they stay
			// out of the event sequence the browser resumes from.
			if err := send(sse.Message{Data: notifyUpdateToPayload(u)}); err != nil {
				return
			}
		case <-ticker.C:
			if err := send(sse.Message{Data: PingEvent{}}); err != nil {
				return
			}
		}
	}
}

// toSSEEventData converts an internal event to the correct SSE wrapper type
// so that huma/sse emits the right event name.
func toSSEEventData(event events.Event) any {
	switch d := event.Data.(type) {
	case events.RunDeletedEvent:
		return RunDeletedSSEEvent(d)
	case events.SystemSampleEvent:
		return SystemSampleSSEEvent{Sample: d.Sample, Uptime: d.Uptime, Tasks: d.Tasks, Runs: d.Runs, OutputLines: d.OutputLines}
	case events.ConfigStaleEvent:
		return ConfigStaleSSEEvent{Stale: d.Stale}
	case events.TasksChangedEvent:
		return TasksChangedSSEEvent{}
	case events.RunEvent:
		body := RunEventBody{Run: d.Run, Error: d.Error}
		switch event.Type {
		case events.EventRunCreated:
			return RunCreatedEvent(body)
		case events.EventRunStarted:
			return RunStartedEvent(body)
		case events.EventRunCompleted:
			return RunCompletedEvent(body)
		case events.EventRunFailed:
			return RunFailedEvent(body)
		default:
			return RunUpdatedEvent(body)
		}
	}
	return RunUpdatedEvent{}
}
