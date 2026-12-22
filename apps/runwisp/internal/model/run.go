// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"maps"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// RunPhase captures the high-level lifecycle phase of a run.
type RunPhase string

const (
	PhasePending RunPhase = "pending"
	PhaseRunning RunPhase = "running"
	PhaseEnded   RunPhase = "ended"
)

// IsTerminal reports whether the phase represents a completed run.
func (p RunPhase) IsTerminal() bool {
	return p == PhaseEnded
}

// EndReason describes why a run ended.
type EndReason string

const (
	ReasonSuccess EndReason = "succeeded"
	ReasonFailed  EndReason = "failed"
	ReasonStopped EndReason = "stopped"
	ReasonTimeout EndReason = "timeout"
	ReasonCrashed EndReason = "crashed"
	// ReasonSkipped marks runs that the concurrency policy rejected before
	// they ever executed (PolicySkip): in the daemon, or in the SDK app when
	// an sdk unit's previous callback ignored its stop and still runs.
	// Distinct from ReasonFailed so chronic overlap on a `* * * * *` health
	// probe doesn't pose as a real failure to retries, notifications, or
	// dashboards. Exit code is conventionally recorded as -1.
	ReasonSkipped EndReason = "skipped"
	// ReasonLogOverflow marks runs that log_on_full = "kill" cancelled
	// because output exceeded log_max_size. Treated as a failure for retry,
	// notification, and UI purposes — the run failed to stay inside its log
	// budget — but recorded as a distinct reason so operators can see the
	// specific cause without inspecting logs.
	ReasonLogOverflow EndReason = "log_overflow"
	// ReasonQueueFull marks runs the queue overflow policy rejected because
	// the per-task max_queued cap was already full when the firing arrived.
	// Distinct from ReasonSkipped (which only applies under PolicySkip) so
	// dashboards can call out queue saturation as its own signal.
	ReasonQueueFull EndReason = "queue_full"
	// ReasonDSTSkipped marks the suppressed half of a DST fall-back duplicate.
	// The first wall-clock-equal firing runs normally; the second is recorded
	// for visibility but never executes — so an operator can see the dedup
	// happened instead of guessing why the schedule "felt off".
	ReasonDSTSkipped EndReason = "dst_skipped"
	// ReasonDaemonStopped marks runs that were still in flight when the daemon
	// shut down and exceeded the [daemon] shutdown_timeout window before they
	// could clean up. Distinct from ReasonStopped (which is operator-initiated
	// per-run) and ReasonCrashed (which is reserved for unrecoverable kills).
	ReasonDaemonStopped EndReason = "daemon_stopped"
	// ReasonMissed marks a scheduled cron tick (or a run of consecutive ticks)
	// that never executed because the daemon was down during its window. It is
	// detected at restart from persisted history, not at the time of the miss —
	// a stopped process cannot observe its own absence. The row is a browsable
	// audit record of the gap, recorded independently of the catch_up re-run
	// policy (even catch_up = 0 records it). Exit code is conventionally
	// -1, like other never-executed reasons.
	ReasonMissed EndReason = "missed"
	// ReasonStartFailed marks the final, FATAL instance run of a service that
	// fast-failed more than `restart_attempts` times in a row without ever
	// becoming healthy (reaching `healthy_after` of uptime, or passing its
	// health_check). The supervisor stops restarting it;
	// this run row is the durable record of the give-up. Treated as a failure
	// for retry/notify/station classification.
	ReasonStartFailed EndReason = "start_failed"
	// ReasonUnhealthy marks a service instance its health_check stopped: the
	// probe never passed within healthy_after, or kept failing (through its
	// retry_* chain) after it had passed. Treated as a failure, so restart =
	// "on_failure" restarts it.
	ReasonUnhealthy EndReason = "unhealthy"
	// ReasonContainerDown marks a run whose command was to run in a container
	// that was not running (compose_service with run, while the stack is down
	// or a deploy is recreating it). Nothing executed. Treated as a failure by
	// default; `failures = ["-container_down"]` stops it paging.
	ReasonContainerDown EndReason = "container_down"
	// ReasonAgentFailed marks a run whose AI agent could not do its work: it is
	// signed out, over its usage limit, not installed, or it crashed. The task's
	// command, if it has one, had succeeded. It is a reason of its own so that
	// `failures = ["-failed"]`, for a command that often says no, still reports a
	// dead agent.
	ReasonAgentFailed EndReason = "agent_failed"
	// ReasonNeedsInput marks a run whose AI agent asked a person to allow
	// something and got no answer in time. Answering continues the chat in a new
	// run. Treated as a failure by default, and never retried: the next attempt
	// would only ask again.
	ReasonNeedsInput EndReason = "needs_input"
)

// AllEndReasons is the canonical, ordered list of end-reason values. The order
// is load-bearing: it determines the enum order in the generated OpenAPI
// schema and downstream TypeScript types (`packages/common`). Keep new values
// at the end unless intentionally reordering the API surface.
var AllEndReasons = []EndReason{
	ReasonSuccess,
	ReasonFailed,
	ReasonStopped,
	ReasonTimeout,
	ReasonCrashed,
	ReasonSkipped,
	ReasonLogOverflow,
	ReasonQueueFull,
	ReasonDSTSkipped,
	ReasonDaemonStopped,
	ReasonMissed,
	ReasonStartFailed,
	ReasonUnhealthy,
	ReasonContainerDown,
	ReasonAgentFailed,
	ReasonNeedsInput,
}

const endReasonSchemaName = "EndReason"

// Schema implements huma.SchemaProvider so EndReason appears as a named enum
// (`components.schemas.EndReason`) in the generated OpenAPI document instead
// of an inline `enum` repeated at every usage site. Downstream codegen
// (openapi-typescript → packages/common) picks this up as a single shared
// type alias.
func (EndReason) Schema(r huma.Registry) *huma.Schema {
	if _, ok := r.Map()[endReasonSchemaName]; !ok {
		enum := make([]any, len(AllEndReasons))
		for i, v := range AllEndReasons {
			enum[i] = string(v)
		}
		r.Map()[endReasonSchemaName] = &huma.Schema{
			Type:        huma.TypeString,
			Description: "Why a run ended. Set when status=ended.",
			Enum:        enum,
		}
	}
	return &huma.Schema{Ref: "#/components/schemas/" + endReasonSchemaName}
}

// EndReasonPtr returns a pointer to the given EndReason value.
func EndReasonPtr(r EndReason) *EndReason { return &r }

// TriggeredBy identifies how a run started.
type TriggeredBy string

const (
	TriggeredByCron    TriggeredBy = "cron"
	TriggeredByAPI     TriggeredBy = "api"
	TriggeredByUI      TriggeredBy = "ui"
	TriggeredByCLI     TriggeredBy = "cli"
	TriggeredByStation TriggeredBy = "station"
	TriggeredByService TriggeredBy = "service"
	TriggeredByStartup TriggeredBy = "startup"
	// TriggeredByHook: a caller presented one of the unit's hook_tokens to a
	// POST /api/hooks/tasks/{name}/<action> route.
	TriggeredByHook TriggeredBy = "hook"
)

// Run is the domain representation of an execution. The storage layer keeps a
// row-shaped twin (sqlcdb.Run with DeletedAt) and converts at the boundary so
// no consumer outside storage sees row-internal fields.
type Run struct {
	ID          string     `json:"id"`
	ExecutionID *string    `json:"executionId,omitempty"`
	TaskName    string     `json:"taskName"`
	Status      RunPhase   `json:"status" enum:"pending,running,ended" doc:"Run lifecycle phase"`
	EndReason   *EndReason `json:"endReason,omitempty"`
	// IsFailure is the task's failure classification for this run, resolved once
	// at termination from the task's `failures` policy (Task.IsFailureReason) and
	// persisted. Every failure-aware consumer — the failed metric, UI attention
	// badges, notification routing/severity — reads this bit rather than
	// re-deriving from EndReason, so the classification lives in exactly one place.
	IsFailure bool `json:"isFailure"`
	// ExitCode is -1 when the process never ran or was killed by a signal. Signal
	// is that signal's number, set only for a process killed by one (0 = none).
	// Persisted for the control plane's execution:update; not exposed over REST.
	ExitCode      int         `json:"exitCode"`
	Signal        int         `json:"-"`
	StartedAt     *time.Time  `json:"startedAt,omitempty"`
	EndedAt       *time.Time  `json:"endedAt,omitempty"`
	TriggeredBy   TriggeredBy `json:"triggeredBy" enum:"cron,api,ui,cli,station,service,startup,hook" doc:"How the run was triggered"`
	CreatedAt     time.Time   `json:"createdAt"`
	RetryAttempt  int         `json:"retryAttempt"`
	RetryOfRunID  *string     `json:"retryOfRunId,omitempty"`
	InstanceIndex int         `json:"instanceIndex"`
	// Params holds the resolved per-execution parameter values used for this
	// run (identity key → value). Nil for tasks without declared parameters, so
	// it is omitted from JSON/storage and adds no behaviour for the common case.
	Params map[string]string `json:"params,omitempty"`
	// PeakMemoryBytes and CPUTimeMs are measured for shell runs only (one
	// process group); nil for other backends, for runs too short to sample,
	// and for runs recorded before they existed.
	PeakMemoryBytes *int64 `json:"peakMemoryBytes,omitempty" doc:"Highest resident memory of the run's process group, in bytes. Shell runs only; absent when not measured."`
	CPUTimeMs       *int64 `json:"cpuTimeMs,omitempty" doc:"User plus system CPU time of the run's processes, in milliseconds. Shell runs only; absent when not measured."`
	// StdoutLines and StderrLines count the lines the run printed on each
	// stream, including any the log dropped; nil for runs that never executed
	// and for runs recorded before they existed.
	StdoutLines *int64 `json:"stdoutLines,omitempty" doc:"Lines the run printed on stdout, including any the log dropped. Absent for runs that never executed."`
	StderrLines *int64 `json:"stderrLines,omitempty" doc:"Lines the run printed on stderr, including any the log dropped. Absent for runs that never executed."`
	// OutputMatched records that a captured output line matched one of the
	// task's `failures` output patterns. Transient: set by the run manager from
	// the executor result just before End, which folds it into the persisted
	// IsFailure bit; never stored or serialized.
	OutputMatched bool `json:"-"`
	// Pgid is the process group the run's process leads and ProcessStart that
	// leader's boot-qualified start time (bootid.Process), recorded once the
	// process is up. A daemon booting after a crash uses them to kill a group
	// the dead daemon left running. Zero/empty for backends without one.
	Pgid         int    `json:"-"`
	ProcessStart string `json:"-"`
	// StreakID is set on a skipped run (IsSkip): the ID of the first run of
	// the streak of consecutive skipped runs it belongs to, so lists can show
	// the streak as one entry. Nil for every other run.
	StreakID *string `json:"streakId,omitempty" doc:"On a skipped run: the ID of the first run in its streak of consecutive skipped runs. Absent on other runs."`
	// SkipReason is why the app skipped the run, as an SDK reported it.
	SkipReason *string `json:"skipReason,omitempty" doc:"Why the app skipped the run, as the SDK reported it. Absent when the daemon skipped it."`
	// ChatID is set once an agent worked in the run: the ID of the run that
	// started the chat, which is the run itself unless it is a reply.
	ChatID *string `json:"chatId,omitempty" doc:"Set when an AI agent worked in this run: the ID of the run that started the chat. Equals the run's own ID unless it is a reply."`
	// AgentSession is the agent CLI's own session ID, which resumes it.
	AgentSession *string `json:"-"`
	// Message is what the operator wrote in an agent chat. Such a run is talk
	// about the task's work, so it says nothing about the task's health. A late
	// answer to the agent's question has none: it lets the work itself go on.
	Message *string `json:"message,omitempty" doc:"On a reply to an agent chat: what the operator wrote. Absent on other runs, also on one that goes on after a late answer."`
	// WaitingSince is when the run's agent stopped to ask a person something,
	// while it waits for the answer.
	WaitingSince *time.Time `json:"waitingSince,omitempty" doc:"Set while the run's agent waits for a person to allow or refuse something: since when. See the run's chat."`
	// Reply is what continues the chat in a reply run. Kept only in memory: an
	// answer the daemon didn't get to is asked for again.
	Reply *ChatReply `json:"-"`
	// SkipStreak summarizes the streak this run stands for in a list that
	// collapses skips (GET /api/runs?collapseSkips=true). Never stored.
	SkipStreak *SkipStreak `json:"skipStreak,omitempty" doc:"Set when a collapsed list shows this run for a streak of more than one skipped run."`
	// Overlay adjusts a copy of the task for this run only: the control plane's
	// overrides of a TOML task (failures, env, log knobs, timeout). Transient
	// like OutputMatched: never stored, so a run still queued when the daemon
	// restarts resumes with the TOML values. Nil for every other run.
	Overlay func(*Task) `json:"-"`
}

// TaskFor returns the task this run executes as: task itself, or a copy with
// the run's Overlay applied.
func (r *Run) TaskFor(task *Task) *Task {
	if r.Overlay == nil || task == nil {
		return task
	}
	cpy := *task
	r.Overlay(&cpy)
	return &cpy
}

// Duration is EndedAt minus StartedAt; ok is false until the run has both
// (never started, or still running).
func (r *Run) Duration() (d time.Duration, ok bool) {
	if r.StartedAt == nil || r.EndedAt == nil {
		return 0, false
	}
	return r.EndedAt.Sub(*r.StartedAt), true
}

// NeverStarted reports a failed run whose process never started: the working
// directory, user or shell couldn't be set up, so there is no exit code (the
// stored -1 is a placeholder). Displays say "didn't start" instead of a
// made-up exit code. Only a run whose process started gets line counts, so a
// process killed by a signal (also -1) still reads as an exit, even silent.
// ponytail: rows recorded before line counts existed also have none, so an
// old signal kill reads "didn't start"; they age out with retention.
func (r *Run) NeverStarted() bool {
	if r.Status != PhaseEnded || r.ExitCode >= 0 || r.EndReason == nil || r.StdoutLines != nil {
		return false
	}
	return *r.EndReason == ReasonFailed || *r.EndReason == ReasonStartFailed
}

// OutputLines is the number of lines the run printed on stdout and stderr
// together; ok is false until a finished run has counts.
func (r *Run) OutputLines() (total int64, ok bool) {
	if r.Status != PhaseEnded || r.StdoutLines == nil || r.StderrLines == nil {
		return 0, false
	}
	return *r.StdoutLines + *r.StderrLines, true
}

// clone copies what p points to. nil stays nil.
func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

// Copy creates a deep copy of the Run to prevent data races.
func (r *Run) Copy() *Run {
	if r == nil {
		return nil
	}
	cpy := *r
	cpy.ExecutionID = clone(r.ExecutionID)
	cpy.EndReason = clone(r.EndReason)
	cpy.StartedAt = clone(r.StartedAt)
	cpy.EndedAt = clone(r.EndedAt)
	cpy.RetryOfRunID = clone(r.RetryOfRunID)
	cpy.PeakMemoryBytes = clone(r.PeakMemoryBytes)
	cpy.CPUTimeMs = clone(r.CPUTimeMs)
	cpy.StdoutLines = clone(r.StdoutLines)
	cpy.StderrLines = clone(r.StderrLines)
	cpy.StreakID = clone(r.StreakID)
	cpy.SkipReason = clone(r.SkipReason)
	cpy.ChatID = clone(r.ChatID)
	cpy.AgentSession = clone(r.AgentSession)
	cpy.Message = clone(r.Message)
	cpy.WaitingSince = clone(r.WaitingSince)
	cpy.SkipStreak = clone(r.SkipStreak)
	cpy.Params = maps.Clone(r.Params)
	return &cpy
}

// End transitions a run to the ended phase with the given reason and records the
// task's failure classification (IsFailure) in the same step, so a run can never
// reach a terminal state without being classified. task may be nil only for a run
// finalized without an owning task (an orphaned pending run whose task was
// removed); IsFailure then stays false, which is correct for its ReasonSkipped.
func (r *Run) End(task *Task, reason EndReason, exitCode int, endedAt time.Time) {
	r.Status = PhaseEnded
	r.EndReason = &reason
	r.ExitCode = exitCode
	r.EndedAt = &endedAt
	r.WaitingSince = nil
	if task != nil {
		r.IsFailure = task.IsFailureReason(reason, exitCode, r.OutputMatched)
	}
}

// SkipsPerKeptRun bounds a task's skipped runs when keep_runs is set and
// keep_skips isn't: at most this many per run keep_runs keeps.
const SkipsPerKeptRun = 10

// IsSkip reports a run that ended without executing because a policy or the
// app chose not to run it (skipped, dst_skipped, queue_full) and that the
// task doesn't count as a failure. Retention counts these apart from real
// runs, and consecutive ones form a streak. The SQL in runs_retention.sql,
// runs.sql and migration 0013 spells out the same set.
func (r *Run) IsSkip() bool {
	if r.Status != PhaseEnded || r.EndReason == nil || r.IsFailure {
		return false
	}
	switch *r.EndReason {
	case ReasonSkipped, ReasonDSTSkipped, ReasonQueueFull:
		return true
	default:
		return false
	}
}

// SkipStreak is one collapsed streak of consecutive skipped runs.
type SkipStreak struct {
	Count   int64     `json:"count" doc:"Skipped runs in the streak that match the list's filters."`
	FirstAt time.Time `json:"firstAt" doc:"When the first of them was created."`
	LastAt  time.Time `json:"lastAt" doc:"When the last of them was created."`
}

// IsRetryable reports whether a run ended with a reason that warrants
// re-running it. Skipped runs are excluded — the policy already decided
// the firing was redundant; another retry just races the original again.
// Missed runs are excluded too — they never executed, so there is no failed
// attempt to retry; catch_up already governs whether the tick is re-fired.
// Queue-full runs are excluded for the same reason as skipped: the queue
// overflow policy rejected the firing before it ever ran.
func (r *Run) IsRetryable() bool {
	if r.Status != PhaseEnded || r.EndReason == nil {
		return false
	}
	switch *r.EndReason {
	case ReasonSuccess, ReasonSkipped, ReasonDSTSkipped, ReasonMissed, ReasonQueueFull:
		return false
	default:
		return true
	}
}

// IsReply reports a run that continues another run's agent chat. It doesn't run
// the task's command or count towards its concurrency.
func (r *Run) IsReply() bool { return r.ChatID != nil && *r.ChatID != r.ID }

// DisplayStatus returns the end reason string when ended, otherwise the phase. A
// run whose agent waits for an answer reads the same as one that gave up on it.
func (r *Run) DisplayStatus() string {
	if r.WaitingSince != nil {
		return string(ReasonNeedsInput)
	}
	if r.Status == PhaseEnded {
		if r.EndReason != nil {
			return string(*r.EndReason)
		}
		return string(ReasonStopped)
	}
	return string(r.Status)
}

// RunActivity counts the runs created in each hour of a window, by outcome,
// for the dashboard's activity chart. Buckets[i] covers the hour starting
// Since + i hours.
type RunActivity struct {
	Since   time.Time           `json:"since" doc:"Start of the first bucket"`
	Buckets []RunActivityBucket `json:"buckets" doc:"One bucket per hour, oldest first"`
}

// RunActivityBucket is one hour of RunActivity.
type RunActivityBucket struct {
	Succeeded int64 `json:"succeeded" doc:"Runs that succeeded"`
	Failed    int64 `json:"failed" doc:"Runs that failed (as in the run summary, missed runs excluded)"`
	Other     int64 `json:"other" doc:"Every other run: running, skipped, missed, stopped"`
}

// RunSummary holds aggregate run statistics surfaced by the GET /api/runs
// summary endpoint.
type RunSummary struct {
	Total       int64      `json:"total" doc:"Total number of runs"`
	Success     int64      `json:"success" doc:"Number of successful runs"`
	Failed      int64      `json:"failed" doc:"Number of failed runs"`
	Missed      int64      `json:"missed" doc:"Number of scheduled runs missed during downtime"`
	LastFailure *time.Time `json:"lastFailure,omitempty" doc:"Timestamp of most recent failure"`
}
