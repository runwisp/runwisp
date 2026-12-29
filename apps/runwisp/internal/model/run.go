// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"maps"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type RunPhase string

const (
	PhasePending RunPhase = "pending"
	PhaseRunning RunPhase = "running"
	PhaseEnded   RunPhase = "ended"
)

func (p RunPhase) IsTerminal() bool {
	return p == PhaseEnded
}

type EndReason string

const (
	ReasonSuccess EndReason = "succeeded"
	ReasonFailed  EndReason = "failed"
	ReasonStopped EndReason = "stopped"
	ReasonTimeout EndReason = "timeout"
	// ReasonCrashed: whatever ran it went away first. The daemon was killed (found at
	// the next boot), or the SDK app disconnected.
	ReasonCrashed EndReason = "crashed"
	// ReasonSkipped: the concurrency policy rejected the run before it executed,
	// in the daemon or in an SDK app whose previous callback ignored its stop, or
	// no app was connected to run it.
	// Apart from ReasonFailed so overlap doesn't count as a failure. Its exit code
	// is -1, as for every reason where nothing executed.
	ReasonSkipped EndReason = "skipped"
	// ReasonLogOverflow: log_on_full = "kill" cancelled a run that printed more
	// than log_max_size.
	ReasonLogOverflow EndReason = "log_overflow"
	// ReasonQueueFull: the task's max_queued was already reached.
	ReasonQueueFull EndReason = "queue_full"
	// ReasonDSTSkipped: the second half of a DST fall-back duplicate, recorded so
	// the operator can see it was dropped, never executed.
	ReasonDSTSkipped EndReason = "dst_skipped"
	// ReasonDaemonStopped: still in flight when [daemon] shutdown_timeout ran out.
	// ReasonStopped is an operator stopping one run.
	ReasonDaemonStopped EndReason = "daemon_stopped"
	// ReasonMissed: one or more cron ticks passed while the daemon was down. Found
	// at the next boot and recorded whatever catch_up says, 0 included.
	ReasonMissed EndReason = "missed"
	// ReasonStartFailed: the last run of a service instance that failed fast more
	// than restart_attempts times in a row without getting healthy. The supervisor
	// no longer restarts it.
	ReasonStartFailed EndReason = "start_failed"
	// ReasonUnhealthy: the health_check stopped the instance. It never passed
	// within healthy_after, or kept failing through its retry_* chain later on.
	ReasonUnhealthy EndReason = "unhealthy"
	// ReasonContainerDown: a compose_service command had no running container to
	// run in, e.g. during a deploy. Nothing executed.
	ReasonContainerDown EndReason = "container_down"
	// ReasonAgentFailed: the AI agent couldn't work (signed out, over its limit,
	// not installed, crashed) though the task's command succeeded. Its own reason,
	// so `failures = ["-failed"]` still reports a dead agent.
	ReasonAgentFailed EndReason = "agent_failed"
	// ReasonNeedsInput: the agent asked a person to allow something and got no
	// answer in time. Answering continues the chat in a new run. Never retried,
	// since the next attempt would only ask again.
	ReasonNeedsInput EndReason = "needs_input"
	// ReasonOutOfMemory: the run used more than max_memory and was killed.
	ReasonOutOfMemory EndReason = "out_of_memory"
)

// AllEndReasons is ordered: it sets the enum order in the OpenAPI schema and the
// TypeScript types made from it. Add new values at the end.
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
	ReasonOutOfMemory,
}

const endReasonSchemaName = "EndReason"

// Schema makes EndReason one named enum in the OpenAPI document instead of an
// inline copy at every use.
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

type TriggeredBy string

const (
	TriggeredByCron    TriggeredBy = "cron"
	TriggeredByAPI     TriggeredBy = "api"
	TriggeredByUI      TriggeredBy = "ui"
	TriggeredByCLI     TriggeredBy = "cli"
	TriggeredByStation TriggeredBy = "station"
	TriggeredByService TriggeredBy = "service"
	TriggeredByStartup TriggeredBy = "startup"
	// TriggeredByHook: a caller used one of the unit's hook_tokens.
	TriggeredByHook TriggeredBy = "hook"
)

// Run is one execution. Storage keeps a row-shaped twin (sqlcdb.Run) and converts
// at its boundary.
type Run struct {
	ID          string     `json:"id"`
	ExecutionID *string    `json:"executionId,omitempty"`
	TaskName    string     `json:"taskName"`
	Status      RunPhase   `json:"status" enum:"pending,running,ended" doc:"Run lifecycle phase"`
	EndReason   *EndReason `json:"endReason,omitempty"`
	// IsFailure is the verdict of the task's `failures` policy, set once by End
	// and stored. Everything that cares about failures reads this bit instead of
	// judging EndReason again.
	IsFailure bool `json:"isFailure"`
	// Exit is nil until the run ended; read it with ExitCode. Signal is the number
	// of the signal that killed it, 0 for none. Station only, not in REST.
	Exit          *int        `json:"exitCode,omitempty" doc:"The process's exit code, -1 when it never ran or a signal killed it. Absent until the run has ended."`
	Signal        int         `json:"-"`
	StartedAt     *time.Time  `json:"startedAt,omitempty"`
	EndedAt       *time.Time  `json:"endedAt,omitempty"`
	TriggeredBy   TriggeredBy `json:"triggeredBy" enum:"cron,api,ui,cli,station,service,startup,hook" doc:"How the run was triggered"`
	CreatedAt     time.Time   `json:"createdAt"`
	RetryAttempt  int         `json:"retryAttempt"`
	RetryOfRunID  *string     `json:"retryOfRunId,omitempty"`
	InstanceIndex int         `json:"instanceIndex"`
	// Params are the resolved values by parameter key, nil without declared
	// parameters.
	Params map[string]string `json:"params,omitempty"`
	// PeakMemoryBytes and CPUTimeMs exist for shell runs only; nil when the run
	// was too short to sample.
	PeakMemoryBytes *int64 `json:"peakMemoryBytes,omitempty" doc:"Highest resident memory of the run's process group, in bytes. Shell runs only; absent when not measured."`
	CPUTimeMs       *int64 `json:"cpuTimeMs,omitempty" doc:"User plus system CPU time of the run's processes, in milliseconds. Shell runs only; absent when not measured."`
	// MemoryKiBSeconds is the memory held times how long. Only the station is told, when
	// the run ends, so it isn't stored.
	MemoryKiBSeconds *int64 `json:"-"`
	// StdoutLines and StderrLines include lines the log dropped; nil for runs
	// that never executed.
	StdoutLines *int64 `json:"stdoutLines,omitempty" doc:"Lines the run printed on stdout, including any the log dropped. Absent for runs that never executed."`
	StderrLines *int64 `json:"stderrLines,omitempty" doc:"Lines the run printed on stderr, including any the log dropped. Absent for runs that never executed."`
	// OutputMatched: an output line matched one of the task's `failures` patterns.
	// Never stored: the run manager sets it just before End, which folds it into
	// IsFailure.
	OutputMatched bool `json:"-"`
	// Pgid is the run's process group and ProcessStart its leader's start time
	// qualified by the boot (bootid.Process). After a crash the next daemon uses
	// them to kill a group left running. Zero for backends without one.
	Pgid         int    `json:"-"`
	ProcessStart string `json:"-"`
	// StreakID is the first run of the streak a skipped run (IsSkip) belongs to;
	// nil for every other run.
	StreakID   *string `json:"streakId,omitempty" doc:"On a skipped run: the ID of the first run in its streak of consecutive skipped runs. Absent on other runs."`
	SkipReason *string `json:"skipReason,omitempty" doc:"Why the run was skipped: what the SDK reported, or that no app was connected. Absent when the daemon skipped it for another reason."`
	// ChatID is set once an agent worked in the run: the run that started the
	// chat, which is this run unless it is a reply.
	ChatID *string `json:"chatId,omitempty" doc:"Set when an AI agent worked in this run: the ID of the run that started the chat. Equals the run's own ID unless it is a reply."`
	// AgentSession is the agent CLI's own session ID, which resumes it.
	AgentSession *string `json:"-"`
	// Message is what the operator wrote in an agent chat. Such a run says nothing
	// about the task's health. A late answer to the agent's question has none,
	// since it lets the work itself go on.
	Message *string `json:"message,omitempty" doc:"On a reply to an agent chat: what the operator wrote. Absent on other runs, also on one that goes on after a late answer."`
	// WaitingSince is when the agent asked a person something; nil once answered.
	WaitingSince *time.Time `json:"waitingSince,omitempty" doc:"Set while the run's agent waits for a person to allow or refuse something: since when. See the run's chat."`
	// RetryAt is when a failed run is tried again; nil once that is settled.
	RetryAt *time.Time `json:"-"`
	// Reply continues the chat in a reply run. In memory only: an answer the
	// daemon didn't get to is asked for again.
	Reply *ChatReply `json:"-"`
	// SkipStreak is set only in lists that collapse skips; never stored.
	SkipStreak *SkipStreak `json:"skipStreak,omitempty" doc:"Set when a collapsed list shows this run for a streak of more than one skipped run."`
	// Overlay adjusts a copy of the task for this run: the station's overrides of
	// a TOML task. Never stored, so a run still queued at a restart resumes with
	// the TOML values.
	Overlay func(*Task) `json:"-"`
}

// TaskFor returns the task this run executes as: task, or a copy with Overlay
// applied.
func (r *Run) TaskFor(task *Task) *Task {
	if r.Overlay == nil || task == nil {
		return task
	}
	cpy := *task
	r.Overlay(&cpy)
	return &cpy
}

// Duration's ok is false until the run has both a start and an end.
func (r *Run) Duration() (d time.Duration, ok bool) {
	if r.StartedAt == nil || r.EndedAt == nil {
		return 0, false
	}
	return r.EndedAt.Sub(*r.StartedAt), true
}

// NeverStarted reports a failed run whose process never started, because the
// working directory, user or shell couldn't be set up. The stored -1 is then a
// placeholder, not an exit code to show. Only a started process gets line counts,
// which tells it from one killed by a signal (also -1).
// ponytail: rows recorded before line counts existed also have none, so an
// old signal kill reads "didn't start"; they age out with retention.
func (r *Run) NeverStarted() bool {
	if r.Status != PhaseEnded || r.ExitCode() >= 0 || r.EndReason == nil || r.StdoutLines != nil {
		return false
	}
	return *r.EndReason == ReasonFailed || *r.EndReason == ReasonStartFailed
}

// OutputLines counts both streams; ok is false until a finished run has counts.
func (r *Run) OutputLines() (total int64, ok bool) {
	if r.Status != PhaseEnded || r.StdoutLines == nil || r.StderrLines == nil {
		return 0, false
	}
	return *r.StdoutLines + *r.StderrLines, true
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

// Copy is a deep copy, so a reader can't race with the run manager.
func (r *Run) Copy() *Run {
	if r == nil {
		return nil
	}
	cpy := *r
	cpy.ExecutionID = clone(r.ExecutionID)
	cpy.EndReason = clone(r.EndReason)
	cpy.Exit = clone(r.Exit)
	cpy.StartedAt = clone(r.StartedAt)
	cpy.EndedAt = clone(r.EndedAt)
	cpy.RetryOfRunID = clone(r.RetryOfRunID)
	cpy.PeakMemoryBytes = clone(r.PeakMemoryBytes)
	cpy.CPUTimeMs = clone(r.CPUTimeMs)
	cpy.MemoryKiBSeconds = clone(r.MemoryKiBSeconds)
	cpy.StdoutLines = clone(r.StdoutLines)
	cpy.StderrLines = clone(r.StderrLines)
	cpy.StreakID = clone(r.StreakID)
	cpy.SkipReason = clone(r.SkipReason)
	cpy.ChatID = clone(r.ChatID)
	cpy.AgentSession = clone(r.AgentSession)
	cpy.Message = clone(r.Message)
	cpy.WaitingSince = clone(r.WaitingSince)
	cpy.RetryAt = clone(r.RetryAt)
	cpy.SkipStreak = clone(r.SkipStreak)
	cpy.Params = maps.Clone(r.Params)
	return &cpy
}

// ExitCode is -1 when the process never ran or a signal killed it, and 0 while
// the run is still in progress. A method, so an operator's template_path file can
// keep comparing {{ .Run.ExitCode }} as a number.
func (r *Run) ExitCode() int { return OrDefault(r.Exit, 0) }

// End ends the run and records IsFailure in one step, so no run ends without being
// classified. task is nil only for an orphaned pending run whose task was removed;
// IsFailure then stays false, which is right for its ReasonSkipped.
func (r *Run) End(task *Task, reason EndReason, exitCode int, endedAt time.Time) {
	r.Status = PhaseEnded
	r.EndReason = &reason
	r.Exit = &exitCode
	r.EndedAt = &endedAt
	r.WaitingSince = nil
	if task != nil {
		r.IsFailure = task.IsFailureReason(reason, exitCode, r.OutputMatched)
	}
}

// SkipsPerKeptRun caps a task's skipped runs per run keep_runs keeps, when
// keep_skips isn't set.
const SkipsPerKeptRun = 10

// IsSkip reports a run that a policy or the app chose not to execute and that the
// task doesn't count as a failure. Retention counts these apart, and consecutive
// ones form a streak. runs_retention.sql, runs.sql and migration 0013 spell out
// the same set.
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

type SkipStreak struct {
	Count   int64     `json:"count" doc:"Skipped runs in the streak that match the list's filters."`
	FirstAt time.Time `json:"firstAt" doc:"When the first of them was created."`
	LastAt  time.Time `json:"lastAt" doc:"When the last of them was created."`
}

// IsRetryable reports whether running again makes sense. Skipped and queue-full
// runs are out because the policy already refused the firing; missed runs because
// nothing was attempted, and catch_up decides about those.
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

// DisplayStatus is the end reason, or the phase of a run that hasn't ended. A run
// whose agent waits for an answer reads like one that gave up on it.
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

// RunActivity counts the runs created in each hour. Buckets[i] is the hour
// starting Since + i hours.
type RunActivity struct {
	Since   time.Time           `json:"since" doc:"Start of the first bucket"`
	Buckets []RunActivityBucket `json:"buckets" doc:"One bucket per hour, oldest first"`
}

type RunActivityBucket struct {
	Succeeded int64 `json:"succeeded" doc:"Runs that succeeded"`
	Failed    int64 `json:"failed" doc:"Runs that failed (as in the run summary, missed runs excluded)"`
	Other     int64 `json:"other" doc:"Every other run: running, skipped, missed, stopped"`
}

type RunSummary struct {
	Total       int64      `json:"total" doc:"Total number of runs"`
	Success     int64      `json:"success" doc:"Number of successful runs"`
	Failed      int64      `json:"failed" doc:"Number of failed runs"`
	Missed      int64      `json:"missed" doc:"Number of scheduled runs missed during downtime"`
	LastFailure *time.Time `json:"lastFailure,omitempty" doc:"Timestamp of most recent failure"`
}
