// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

type TaskNameInput struct {
	TaskName string `path:"taskName" minLength:"1" maxLength:"100" pattern:"^[a-zA-Z0-9._:-]+$" doc:"Task name"`
}

// TaskControlInput is for start and restart. Both start a new run of a plain task,
// so both take Via; it is ignored for a service.
type TaskControlInput struct {
	TaskNameInput
	WaitInput
	Via string `query:"via" enum:"ui,cli," doc:"Declares the caller for run provenance when this starts a fresh task run: 'ui' (Web UI / TUI) or 'cli' (runwisp start/restart). Omit for a plain API call. Ignored for services."`
}

type TaskStopInput struct {
	TaskNameInput
	WaitInput
}

// The waitTimeout struct tags repeat both values, since a tag can't name a
// constant. TestTriggerRunInput_WaitTimeoutBounds keeps them in step.
const (
	// TriggerWaitTimeoutMax must stay well under the server's 5-minute
	// WriteTimeout. That deadline is set once, when the headers are read, and
	// the only write comes after the wait, so it would fail although the run
	// succeeded.
	TriggerWaitTimeoutMax     = 240
	TriggerWaitTimeoutDefault = 120
)

// WaitInput is shared by every run, start, stop and restart route.
type WaitInput struct {
	Wait        bool `query:"wait" doc:"Hold the request until the action finishes. run, and start/restart on a task: until the run ends, then return it with exitCode and endReason. stop: until every run or instance has ended. Not supported for start/restart on a service. Best for short tasks; long waits may exceed reverse-proxy timeouts."`
	WaitTimeout int  `query:"waitTimeout" minimum:"1" maximum:"240" default:"120" doc:"With wait=true, the maximum seconds to hold the request open. Capped below the server's 5-minute write timeout. On timeout, run/start/restart return the run in its current (non-terminal) state and stop returns 409; the action itself keeps going."`
}

// duration is 0 when the caller didn't ask to wait.
func (w WaitInput) duration() time.Duration {
	if !w.Wait {
		return 0
	}
	return time.Duration(w.WaitTimeout) * time.Second
}

// WaitedRunOutput is a 204 without a body, or with wait=true on a task, a 200 with
// the run.
type WaitedRunOutput struct {
	Status int
	Body   *model.Run
}

// waitedRun returns nil, the 204, unless the caller waited and there is a run.
func waitedRun(run *model.Run, wait time.Duration) *WaitedRunOutput {
	if wait <= 0 || run == nil {
		return nil
	}
	return &WaitedRunOutput{Status: http.StatusOK, Body: run}
}

// TriggerRunInput carries values only for parameters declared in runwisp.toml; it
// never accepts new option names.
type TriggerRunInput struct {
	TaskName string `path:"taskName" minLength:"1" maxLength:"100" pattern:"^[a-zA-Z0-9._:-]+$" doc:"Task name"`
	WaitInput
	// Via is a label for the run history that any caller can set, so nothing may
	// be authorized by it. Empty records `api`.
	Via string `query:"via" enum:"ui,cli," doc:"Declares the caller for run provenance: 'ui' (Web UI / TUI Run Now) or 'cli' (runwisp run). Omit for a plain API call."`
	// A pointer, so a POST without a payload works.
	Body *TriggerRunInputBody
}

// TriggerRunInputBody's name is the OpenAPI component's name.
type TriggerRunInputBody struct {
	Params map[string]*string `json:"params,omitempty" doc:"Values for the task's declared parameters, keyed by parameter identity. A null value omits that parameter (overriding its default); an empty string passes an empty value; an absent key uses the declared default."`
}

// HookAuthInput has ?token= for webhook senders that can only set a URL.
type HookAuthInput struct {
	Authorization string `header:"Authorization" doc:"Bearer <token>, where <token> is one of the unit's hook_tokens"`
	Token         string `query:"token" doc:"The hook token, for callers that can only set a URL. Less safe than the header: URLs end up in proxy and CI logs. Ignored when an Authorization header is sent."`
}

// HookControlInput has no Via, since a hook's runs are always `hook`.
type HookControlInput struct {
	TaskName string `path:"taskName" minLength:"1" maxLength:"100" pattern:"^[a-zA-Z0-9._:-]+$" doc:"Task or service name"`
	HookAuthInput
	WaitInput
}

type HookRunInput struct {
	HookControlInput
	Tail int `query:"tail" minimum:"0" maximum:"1000" default:"0" doc:"Include the last N lines of the run's log in the response's log field. Use with wait=true, so a CI job can show why the run failed. The run's own hook token is enough; no session is needed. 0 (the default) omits the log."`
	Body *TriggerRunInputBody
}

type HookRunBody struct {
	model.Run
	Log []LogLineEntry `json:"log,omitempty" doc:"The last lines of the run's log, ascending by n. Present only with tail > 0."`
}

type HookRunOutput struct {
	Body HookRunBody
}

// RunIDInput needs no task name: a run ID is unique.
type RunIDInput struct {
	RunID string `path:"runId" minLength:"26" maxLength:"26" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Run ULID"`
}

// RunsQueryInput can't embed model.RunFilter: huma panics on pointer query fields,
// which RunFilter needs so its JSON can omit them.
// TestRunsQueryInputCoversRunFilter keeps the two in step.
type RunsQueryInput struct {
	Limit         int       `query:"limit" minimum:"1" maximum:"1000" default:"50" doc:"Max results per page"`
	Offset        int       `query:"offset" minimum:"0" default:"0" doc:"Pagination offset"`
	Status        string    `query:"status" doc:"Comma-separated run statuses (phase or end reason); a run matches any listed value"`
	TaskName      string    `query:"taskName" doc:"Filter by task name"`
	StreakID      string    `query:"streakId" pattern:"^[0-9A-HJKMNP-TV-Z]{26}$" doc:"Only the runs of this streak of consecutive skipped runs"`
	TriggeredBy   string    `query:"triggeredBy" enum:"cron,api,ui,cli,station,service,startup,hook," doc:"Filter by what triggered the run"`
	CreatedAfter  time.Time `query:"createdAfter" doc:"Only runs created at or after this RFC3339 time"`
	CreatedBefore time.Time `query:"createdBefore" doc:"Only runs created at or before this RFC3339 time"`
	ActiveSince   time.Time `query:"activeSince" doc:"Only runs still going, or ended at or after this RFC3339 time. Finds a long-lived run that failed since then, which createdAfter misses."`
	ExitCodeMin   string    `query:"exitCodeMin" pattern:"^-?[0-9]+$" doc:"Only runs whose exit code is >= this (inclusive)"`
	ExitCodeMax   string    `query:"exitCodeMax" pattern:"^-?[0-9]+$" doc:"Only runs whose exit code is <= this (inclusive)"`
	RetriesOnly   bool      `query:"retriesOnly" doc:"Only runs that are a retry (retry_attempt > 0)"`
	// IsFailure is the same as model.FailureStatusToken in Status.
	IsFailure     bool   `query:"isFailure" doc:"Only failed runs, as each task's failures policy defines them. With status, runs that match either."`
	SortField     string `query:"sortField" enum:"taskName,status,startedAt,exitCode,duration,createdAt," doc:"Field to sort by"`
	SortDirection string `query:"sortDirection" enum:"asc,desc," doc:"Sort direction"`
	Search        string `query:"search" doc:"Search query"`
	CollapseSkips bool   `query:"collapseSkips" doc:"List each streak of consecutive skipped runs once, as its newest run with skipStreak set; total counts streaks once"`
}

// Resolve refuses a status no run can have, which would otherwise read as "no
// such runs".
func (q *RunsQueryInput) Resolve(huma.Context) []error {
	known := model.RunStatuses()
	for tok := range strings.SplitSeq(q.Status, ",") {
		if tok = strings.TrimSpace(tok); tok != "" && !slices.Contains(known, tok) {
			return []error{&huma.ErrorDetail{Location: "query.status", Value: tok, Message: "expected any of " + strings.Join(known, ", ")}}
		}
	}
	return nil
}

// toRunQuery leaves a field unset when it doesn't parse. The huma tags already
// rejected bad values, so that would be a bug of ours.
func (q *RunsQueryInput) toRunQuery() storage.RunQuery {
	sortCol, _ := storage.ParseSortColumn(q.SortField)
	sortDir, _ := storage.ParseSortDirection(q.SortDirection)

	filter := model.RunFilter{
		Status:      q.Status,
		TaskName:    q.TaskName,
		StreakID:    q.StreakID,
		Search:      q.Search,
		TriggeredBy: q.TriggeredBy,
		RetriesOnly: q.RetriesOnly,
		IsFailure:   q.IsFailure,
	}
	if !q.CreatedAfter.IsZero() {
		after := q.CreatedAfter
		filter.CreatedAfter = &after
	}
	if !q.CreatedBefore.IsZero() {
		before := q.CreatedBefore
		filter.CreatedBefore = &before
	}
	if !q.ActiveSince.IsZero() {
		filter.ActiveSince = &q.ActiveSince
	}
	// Strings, so an absent bound differs from 0. The pattern tag guarantees an
	// integer.
	if q.ExitCodeMin != "" {
		if code, err := strconv.Atoi(q.ExitCodeMin); err == nil {
			filter.ExitCodeMin = &code
		}
	}
	if q.ExitCodeMax != "" {
		if code, err := strconv.Atoi(q.ExitCodeMax); err == nil {
			filter.ExitCodeMax = &code
		}
	}

	return storage.RunQuery{
		Limit:         q.Limit,
		Offset:        q.Offset,
		Filter:        filter,
		SortField:     sortCol,
		SortDirection: sortDir,
		CollapseSkips: q.CollapseSkips,
	}
}

type TasksOutput struct {
	Body TasksResponseBody
}

type TasksResponseBody struct {
	Items []model.TaskResponse `json:"items" doc:"List of tasks"`
}

type TaskOutput struct {
	Body model.TaskResponse
}

type RunsOutput struct {
	Body RunsResponseBody
}

type RunsResponseBody struct {
	Items []model.Run `json:"items" doc:"List of runs"`
	Total int64       `json:"total" doc:"Total matching runs"`
}

type RunOutput struct {
	Body model.Run
}

type BulkRunSelectorInput struct {
	Body model.RunSelector
}

type BulkAffectedOutput struct {
	Body BulkAffectedBody
}

type BulkAffectedBody struct {
	Affected int      `json:"affected" doc:"Number of rows the operation touched"`
	Deleted  []string `json:"deleted,omitempty" doc:"IDs of the runs deleted, to restore them on undo (delete only)"`
	Skipped  []string `json:"skipped,omitempty" doc:"Run IDs left untouched because they are still active (delete only)"`
}

type BulkRerunOutput struct {
	Body BulkRerunBody
}

type BulkRerunBody struct {
	Triggered []TriggeredRunRef `json:"triggered" doc:"New runs spawned by the rerun, keyed by task"`
}

type TriggeredRunRef struct {
	TaskName string `json:"taskName"`
	RunID    string `json:"runId"`
}

type DaemonInfoOutput struct {
	Body model.DaemonInfo
}

type SystemStatsOutput struct {
	Body model.SystemStats
}

type MetricsHistoryOutput struct {
	Body MetricsHistoryBody
}

type MetricsHistoryBody struct {
	Items []model.MetricsSample `json:"items" doc:"Resource snapshots, oldest first"`
}

type RunSummaryOutput struct {
	Body model.RunSummary
}

type RunUsageInput struct {
	RunIDInput
	Since time.Time `query:"since" doc:"Leave out points ending at or before this, RFC3339; defaults to the run's start"`
}

type RunUsageOutput struct {
	Body RunUsageBody
}

type RunUsageBody struct {
	Points []model.UsagePoint `json:"points"`
}

type UsageHistoryInput struct {
	Since time.Time `query:"since" doc:"Start of the range, RFC3339; defaults to an hour before until"`
	Until time.Time `query:"until" doc:"End of the range, RFC3339; defaults to now"`
}

type UsageHistoryOutput struct {
	Body model.UsageHistory
}

type RunActivityInput struct {
	Since time.Time `query:"since" doc:"Start of the first hour, RFC3339; defaults to the hour hours-1 before the current one"`
	Hours int       `query:"hours" minimum:"1" maximum:"168" default:"24" doc:"Number of hourly buckets"`
}

type RunActivityOutput struct {
	Body model.RunActivity
}

type ReloadOutput struct {
	Body model.ReloadResult
}

type AuthStatusOutput struct {
	Body AuthStatusBody
}

type AuthStatusBody struct {
	AuthRequired  bool `json:"authRequired" doc:"Whether authentication is required"`
	Authenticated bool `json:"authenticated" doc:"Whether the current request is already authenticated via cookie"`
	ReadOnly      bool `json:"readOnly" doc:"Whether the caller has read-only access (the read-only password or a viewer API token): it can view everything and change nothing"`
}

type AuthChallengeOutput struct {
	Body AuthChallengeBody
}

type AuthChallengeBody struct {
	Nonce string `json:"nonce" doc:"Challenge nonce (hex)"`
}

// AuthStatusInput's cookie tag must match auth.CookieName; a tag can't name a
// constant.
type AuthStatusInput struct {
	Token string `cookie:"runwisp_jwt"`
}

type AuthLoginInput struct {
	Device string `cookie:"runwisp_device" doc:"Device token set by an earlier login; its logins are throttled per browser instead of per IP"`
	Body   AuthLoginRequest
}

type AuthLoginRequest struct {
	Nonce    string `json:"nonce" doc:"Challenge nonce returned by GET /api/auth/challenge"`
	Response string `json:"response" doc:"chap.Response(password, nonce) — proves knowledge of the password without sending it"`
}

// AuthLoginOutput carries the session as a cookie for browsers and in the body for
// clients that send it as a Bearer header.
type AuthLoginOutput struct {
	SetCookie []http.Cookie `header:"Set-Cookie"` // session, then device
	Body      AuthLoginBody
}

type AuthLoginBody struct {
	Token    string `json:"token" doc:"Session token, also set as the runwisp_jwt cookie"`
	ReadOnly bool   `json:"readOnly" doc:"True when the read-only password answered: the session can view but every write is rejected with 403"`
}

type LaunchTicketBody struct {
	Ticket string `json:"ticket" doc:"Single-use, short-TTL ticket. Redeem via GET /api/auth/launch-ticket?ticket=..."`
}

type LaunchTicketMintOutput struct {
	Body LaunchTicketBody
}

type LaunchTicketRedeemInput struct {
	Ticket   string `query:"ticket" required:"true" doc:"Single-use ticket minted by POST /api/auth/launch-ticket"`
	Redirect string `query:"redirect" doc:"Same-origin absolute path to land on after the session cookie is set; defaults to /"`
}

// LaunchTicketRedeemOutput has no Body, so huma writes none, as a redirect needs.
type LaunchTicketRedeemOutput struct {
	Status    int
	Location  string        `header:"Location"`
	SetCookie []http.Cookie `header:"Set-Cookie"`
}

// RunEventBody embeds model.Run, unlike events.RunEvent, so the stream matches the
// REST shape. huma/sse names events by Go type, so every event needs its own type.

type RunEventBody struct {
	Run   *model.Run `json:"run"`
	Error string     `json:"error,omitempty"`
}

type RunCreatedEvent RunEventBody
type RunStartedEvent RunEventBody
type RunCompletedEvent RunEventBody
type RunFailedEvent RunEventBody
type RunUpdatedEvent RunEventBody
type RunDeletedSSEEvent events.RunDeletedEvent
type PingEvent struct{}

// ResyncEvent tells a reconnecting client that events were lost, so it must
// refetch its state.
type ResyncEvent struct{}

type SystemSampleSSEEvent struct {
	Sample      model.MetricsSample            `json:"sample" doc:"Resource snapshot, same shape as a metrics-history entry"`
	Uptime      string                         `json:"uptime" doc:"Human-readable daemon uptime"`
	Tasks       map[string]model.ResourceUsage `json:"tasks,omitempty" doc:"Live CPU and memory use per task, keyed by task name; only tasks with a measured running shell run appear"`
	Runs        map[string]model.ResourceUsage `json:"runs,omitempty" doc:"Live CPU and memory use per running run, keyed by run ID; only measured shell runs appear"`
	OutputLines map[string]int64               `json:"outputLines,omitempty" doc:"Lines each running run has printed so far on stdout and stderr, keyed by run ID"`
}

type ConfigStaleSSEEvent struct {
	Stale bool `json:"stale" doc:"True when runwisp.toml changed on disk but isn't applied yet"`
}

// TasksChangedSSEEvent tells clients to refetch /api/tasks.
type TasksChangedSSEEvent struct{}

type DaemonLogLineEvent struct {
	Line string `json:"line" doc:"One captured daemon log line"`
}
