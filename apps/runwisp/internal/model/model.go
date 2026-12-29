// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package model holds the types the daemon's packages share: tasks, runs and what
// the API reports about them. It has the rules that belong to them, such as which
// runs count as failed, and does no I/O.
package model

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var taskNameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// SanitizeTaskName makes a name safe for file paths. It is stricter than
// TaskNamePattern: `:` and `.` go too, since NTFS mounts under WSL reject colons.
func SanitizeTaskName(name string) string {
	return taskNameSanitizer.ReplaceAllString(name, "_")
}

// TaskNameMaxLength keeps names short enough for filenames and URL segments.
const TaskNameMaxLength = 100

// TaskNamePatternString must match the huma `pattern:` tags on the REST inputs,
// or a name that TOML accepts can't be used over the API.
const TaskNamePatternString = `^[a-zA-Z0-9._:-]+$`

var TaskNamePattern = regexp.MustCompile(TaskNamePatternString)

func ValidateTaskName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("task name is required")
	}
	if len(trimmed) > TaskNameMaxLength {
		return fmt.Errorf("task name %q exceeds the %d-character limit", trimmed, TaskNameMaxLength)
	}
	if !TaskNamePattern.MatchString(trimmed) {
		return fmt.Errorf("invalid task name %q: must match %s", trimmed, TaskNamePatternString)
	}
	return nil
}

// Task is a unit from the config. Durations and sizes are parsed at load, so
// JSON shows nanoseconds and bytes.
//
// A nil pointer means the key was omitted and inherits [defaults], then the
// built-in default. An explicit zero such as `timeout = "0s"` overrides both.
type Task struct {
	Name        string   `toml:"-"                     json:"name"`
	Kind        TaskKind `toml:"-"                     json:"kind,omitempty" enum:"task,service" doc:"Whether this is a scheduled task or an always-on service"`
	Group       string   `toml:"group,omitempty"       json:"group,omitempty"`
	Description string   `toml:"description,omitempty" json:"description,omitempty"`

	Cron     string `toml:"cron,omitempty"               json:"cron,omitempty"`
	Timezone string `toml:"timezone,omitempty"           json:"timezone,omitempty" doc:"IANA timezone for cron evaluation; falls back to daemon.timezone, then the daemon's resolved system timezone"`
	// Jitter caps how far a cron task's start may slip, so tasks with the same
	// fire time take turns: a task starts at once when the jitter gate is free
	// and by its own slot when it isn't (see jitterGate). Task-only; nil and *0
	// mean none.
	Jitter *time.Duration `toml:"-" json:"jitter,omitempty" doc:"Cap how far a cron task's start may slip so tasks sharing a fire time take turns through a daemon-wide one-at-a-time gate instead of stampeding; a run starts as soon as the gate frees and slips up to this window only under contention, in nanoseconds"`
	// ManualTrigger is, on a task, whether it can run outside its schedule (see
	// Triggerable). On a service it is whether it can be started and stopped by
	// hand at all (see ManuallyControllable). Defaults to true.
	ManualTrigger bool `toml:"manual_trigger,omitempty"        json:"manualTrigger"`
	// CatchUp caps how many missed ticks are re-run; older ones are only
	// recorded as missed.
	CatchUp *int `toml:"catch_up,omitempty" json:"catchUp,omitempty" doc:"Max missed cron ticks to re-run at startup after downtime: 0 skips, 1 re-runs only the most recent, N re-runs up to the N most recent"`
	// RunOnStartMode is non-empty exactly when RunOnStart is true.
	RunOnStart     bool           `toml:"-" json:"runOnStart" doc:"For tasks: fire once at daemon startup, in addition to any cron schedule"`
	RunOnStartMode RunOnStartMode `toml:"-" json:"runOnStartMode,omitempty" enum:"daemon,boot" doc:"For run_on_start tasks: daemon fires on every daemon start, boot once per machine (or container) boot"`

	// Timeout nil and *0 both mean none.
	Timeout *time.Duration `toml:"-"                       json:"timeout,omitempty" doc:"Per-run timeout in nanoseconds"`
	// WarnAfter raises one long_running notification and lets the run go on.
	// Task-only; nil and *0 both mean none.
	WarnAfter *time.Duration `toml:"-" json:"warnAfter,omitempty" doc:"For tasks: send a long_running notification once when a run is still going after this long, without stopping it, in nanoseconds; 0 means no warning"`
	// GracefulStop 0 kills at once.
	GracefulStop  *time.Duration    `toml:"-"                       json:"gracefulStop,omitempty" doc:"Window between the stop signal and SIGKILL when a run is stopped, in nanoseconds; 0 means kill immediately"`
	StopSignal    string            `toml:"-"                       json:"stopSignal,omitempty" enum:"SIGTERM,SIGINT,SIGQUIT,SIGHUP,SIGKILL,SIGUSR1,SIGUSR2" doc:"Signal sent to stop a run before SIGKILL; defaults to SIGTERM"`
	Restart       RestartPolicy     `toml:"restart,omitempty"       json:"restart,omitempty" enum:"never,always,on_failure" doc:"For services: whether and when an instance is restarted (defaults to always). Tasks re-run a failed run via retry_* instead."`
	MaxConcurrent int               `toml:"max_concurrent,omitempty" json:"maxConcurrent,omitempty" doc:"Maximum overlapping runs allowed for this task"`
	MaxQueued     *int              `toml:"max_queued,omitempty"    json:"maxQueued,omitempty" doc:"Maximum runs that can wait when on_overlap = queue; 0 means none wait, so a trigger that finds every slot busy is dropped as queue_full"`
	OnOverlap     ConcurrencyPolicy `toml:"on_overlap,omitempty"    json:"onOverlap,omitempty" enum:"queue,skip,kill" doc:"How overlapping runs are handled"`

	Instances      int            `toml:"instances,omitempty"      json:"instances,omitempty" doc:"For services: number of always-running instances"`
	RestartDelay   *time.Duration `toml:"-"                        json:"restartDelay,omitempty" doc:"For services: base delay before each restart, in nanoseconds; 0 means restart instantly"`
	RestartBackoff BackoffCurve   `toml:"restart_backoff,omitempty" json:"restartBackoff,omitempty" enum:"constant,linear,exponential" doc:"Backoff curve between consecutive restarts"`
	// HealthyAfter is the uptime that makes an instance healthy, which resets
	// the restart backoff and the failed-start streak. With a HealthCheck it is
	// the deadline for the first pass instead. Service-only.
	HealthyAfter *time.Duration `toml:"-" json:"healthyAfter,omitempty" doc:"For services: an instance that runs at least this long counts as healthy — resets the restart counter and clears the failed-start streak; fast exits below it count toward restart_attempts, in nanoseconds; 0 means healthy immediately on start. With a health_check, the deadline for its first pass instead."`
	// RestartAttempts is how many fast failures in a row are allowed before the
	// instance goes FATAL; 0 gives up on the first. Service-only.
	RestartAttempts *int `toml:"-" json:"restartAttempts,omitempty" doc:"For services: consecutive fast failures tolerated before the instance is marked FATAL; 0 means give up after the very first failure"`
	Priority        int  `toml:"-" json:"priority,omitempty" doc:"For services: boot start order, lowest first (name breaks ties). Start order only — not a dependency."`
	// Autostart false boots a service stopped, on every boot. A cron task's
	// schedule is paused only when it is first registered (see StartsPaused).
	Autostart bool `toml:"-" json:"autostart" doc:"For services: whether instances start at boot. False boots in the stopped state until started via API/UI. For cron tasks: false starts the schedule paused when the task is first registered, until it is resumed."`
	// DependsOn orders the boot only: no cascading restarts. A dependent whose
	// dependency never gets healthy still starts after a bounded wait.
	DependsOn []string `toml:"-" json:"dependsOn,omitempty" doc:"For services: service names that must be healthy before this one starts at boot — boot ordering only, not a workflow DAG"`
	// HealthCheck is a task in its own right (cron, timeout, failures, retry_*
	// all apply), but it is never registered, scheduled or stored: it only
	// decides an instance's health. nil means HealthyAfter alone does.
	HealthCheck *Task `toml:"-" json:"-"`

	RetryAttempts int `toml:"retry_attempts,omitempty" json:"retryAttempts,omitempty"`
	// RetryDelay nil means config.DefaultRetryDelay.
	RetryDelay   *time.Duration `toml:"-"                        json:"retryDelay,omitempty" doc:"Base delay before each retry, in nanoseconds; 0 retries with no delay"`
	RetryBackoff BackoffCurve   `toml:"retry_backoff,omitempty"  json:"retryBackoff,omitempty" enum:"constant,linear,exponential" doc:"Backoff curve between consecutive retries"`

	LogMaxSize int64  `toml:"-"                     json:"logMaxSize,omitempty" doc:"Per-run log size cap in bytes"`
	LogOnFull  string `toml:"log_on_full,omitempty" json:"logOnFull,omitempty" enum:"drop_new,drop_old,kill" doc:"What to do when log output exceeds log_max_size"`

	KeepRuns *int `toml:"keep_runs,omitempty" json:"keepRuns,omitempty" doc:"Row-count retention cap on runs that weren't skipped; 0 keeps none, omitted inherits the [defaults] value (or no cap)"`
	// KeepSkips nil keeps skipped runs newer than the oldest kept real run, at
	// most SkipsPerKeptRun x KeepRuns.
	KeepSkips *int          `toml:"keep_skips,omitempty" json:"keepSkips,omitempty" doc:"Row-count retention cap on skipped runs; 0 keeps none, omitted inherits the [defaults] value (or follows keep_runs)"`
	KeepFor   time.Duration `toml:"-"                    json:"keepFor,omitempty" doc:"Retention window in nanoseconds; 0 means no cap was configured"`

	Env     map[string]string `toml:"env,omitempty"      json:"env,omitempty"      doc:"Environment variables overlaid on the task's process env. Values are visible to authenticated operators in the API/UI; env_file values merge in beneath the inline entries."`
	EnvFile string            `toml:"env_file,omitempty" json:"envFile,omitempty" doc:"Path to a dotenv file whose KEY=VALUE pairs merge into env (inline entries win). Values are visible in the API/UI like inline env."`
	// Secrets must never reach the API, UI or station, so it has no JSON or TOML.
	Secrets     map[string]string `toml:"-" json:"-"`
	SecretsFile string            `toml:"secrets_file,omitempty" json:"secretsFile,omitempty" doc:"Path to a dotenv file whose KEY=VALUE pairs are injected into the task's process env. The path is visible in the API/UI; keys and values are not."`

	// Parameters are declared in TOML only; the API and UI supply values.
	Parameters []TaskParam `toml:"-" json:"parameters,omitempty" doc:"Per-execution parameters an operator may supply at manual trigger time; scheduled runs use the declared defaults"`
	// HookTokens are bearer secrets for this unit's /api/hooks routes. Like
	// Secrets, they must never be serialized.
	HookTokens []HookToken `toml:"-" json:"-"`

	// Agent follows the task's command, or is the whole task without one.
	Agent *AgentSpec `toml:"-" json:"agent,omitempty" doc:"The AI agent this task runs; absent when it runs none"`

	Run          string          `toml:"run,omitempty" json:"-"`
	ExecutionDef ExecutionDef    `toml:"-"             json:"-"`
	Compose      *TaskComposeRef `toml:"-"             json:"compose,omitempty" doc:"Provenance metadata for tasks imported from a docker compose file"`

	// Source is derived at every config load, so a promoted task turns native by
	// itself. Never a TOML key.
	Source     TaskSource `toml:"-" json:"source,omitempty" enum:"staged,cron" doc:"Where this task's definition came from: native (hand-authored TOML), staged (imported, not yet promoted), or cron (read live from a crontab via daemon.include_cron)"`
	SourceFile string     `toml:"-" json:"sourceFile,omitempty" doc:"Absolute path of the crontab or staging file this task's definition was read from; empty for hand-authored TOML"`
	// HeldBy says something else owns this schedule, so the scheduler must not
	// register it. It is derived at every config load, never a TOML key.
	// config.sameDefinition must not mask it: a flip has to reach the reconciler,
	// or a released task would silently never run.
	HeldBy HoldReason `toml:"-" json:"heldBy,omitempty" enum:"cron" doc:"Why this task is loaded but not on the scheduler: 'cron' means a live system cron daemon still reads the crontab it came from and is running it, so RunWisp stands down. Manual triggers still work. Empty means RunWisp owns the schedule."`
	// OutputRedirect is derived from Run at config load, so an empty log can say
	// where the output went.
	OutputRedirect string `toml:"-" json:"outputRedirect,omitempty" doc:"File the run command redirects its output to (for example /var/log/backup.log or /dev/null), read from the command at config load; RunWisp can't capture output sent there. Absent when the command has no output redirect."`
	// WorkingDir is absolute, or empty for the daemon's own. The exception is `~`
	// with a RunUser: that user's home, resolved per run. See
	// config.homeIsTheRunUsers and executor.resolveWorkingDir.
	WorkingDir string `toml:"-" json:"workingDir,omitempty" doc:"Resolved working directory for the task's process; empty inherits the daemon's working directory. A literal \"~\" means the run-as user's home, resolved at run time"`
	// Shell runs scripts with -e when it is a known POSIX shell (see
	// ShellSupportsErrexit), so they stop at the first failing command.
	Shell string `toml:"-" json:"shell,omitempty" doc:"Absolute path to the shell interpreter for run scripts; defaults to /bin/sh"`
	// Umask is 4-digit octal; empty inherits the daemon's.
	Umask string `toml:"-" json:"umask,omitempty" doc:"Octal file-creation mask applied to the run's process; empty inherits the daemon's umask"`
	// EnvBase only matters for host shell runs: container backends start from
	// task.Env and Secrets alone.
	EnvBase EnvBase `toml:"-" json:"envBase,omitempty" doc:"What the run's environment starts from: 'inherit' (the daemon's, the default) or 'clean' (PATH, SHELL, HOME, USER/LOGNAME only, as crond gives a job)"`
	// RunUser is resolved at run time, since the account may not exist when the
	// config is validated. Rejected on compose tasks, whose user the container
	// runtime owns.
	RunUser string `toml:"-" json:"user,omitempty" doc:"Run the process as this OS user, in 'user' or 'user:group' form (name or numeric id). Empty runs as the daemon's user; switching users needs the daemon running as root."`
	// MaxMemory and MaxCPUs hold for each run on its own; nil and *0 both mean no
	// limit.
	MaxMemory *int64   `toml:"-" json:"maxMemory,omitempty" doc:"Most memory one run may use, over all its processes, in bytes; a run that uses more is killed and ends as out_of_memory. 0 means no limit"`
	MaxCPUs   *float64 `toml:"-" json:"maxCpus,omitempty" doc:"Most CPU one run may use, in cores (1.5 is one and a half); a run that wants more is slowed down. 0 means no limit"`
	// Failures decides which ends count as a failure (see IsFailureReason). Its
	// output patterns also drive the executor's line matching.
	Failures FailureMatcher `toml:"-" json:"-"`

	// FailureSpec is the parsed `failures` list until ApplyDefaults resolves it
	// into Failures; nil after loading.
	FailureSpec *FailureSpec `toml:"-" json:"-"`

	// FailureTokens is the task's own `failures` list, for tasks:sync. nil when
	// its TOML set none, so an inherited [defaults] list isn't sent.
	FailureTokens []string `toml:"-" json:"-"`

	// Ephemeral marks a task registered for one station-dispatched run. The run
	// manager reaps it after its last run, since reconcile only sees TOML tasks.
	Ephemeral bool `toml:"-" json:"-"`

	// StationTaskID is the station's taskId of a service it created with
	// service:apply. Only such a service may be removed by service:remove; TOML
	// owns the rest. It must not be Ephemeral, whose reaper would delete the
	// service as soon as it is stopped.
	StationTaskID string `toml:"-" json:"-"`
}

// Held reports whether something else fires this task. Boot paths without a clock
// check it instead of Schedulable: a crontab's @reboot line has no cron, and cron
// fires it too.
func (t *Task) Held() bool { return t.HeldBy != HeldByNothing }

// GracefulStopValue is 0 (kill at once) when unset, which only happens to tasks
// built outside config.Load.
func (t *Task) GracefulStopValue() time.Duration { return OrDefault(t.GracefulStop, 0) }

// TimeoutValue is 0 for no timeout.
func (t *Task) TimeoutValue() time.Duration { return OrDefault(t.Timeout, 0) }

// MaxMemoryValue is 0 for no limit.
func (t *Task) MaxMemoryValue() int64 { return OrDefault(t.MaxMemory, 0) }

// MaxCPUsValue is 0 for no limit.
func (t *Task) MaxCPUsValue() float64 { return OrDefault(t.MaxCPUs, 0) }

// WarnAfterValue is 0 for no warning.
func (t *Task) WarnAfterValue() time.Duration { return OrDefault(t.WarnAfter, 0) }

// WithTimeout is the one place `timeout` is enforced, for runs and health probes.
// Two kinds arm it themselves: a container run, whose clock starts after the
// image build, and an agent task, whose wait for a free slot doesn't count.
func (t *Task) WithTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	if _, ok := t.ResolvedExecutionDef().(*ContainerExecution); ok || t.Agent != nil {
		return context.WithCancel(parent)
	}
	if timeout := t.TimeoutValue(); timeout > 0 {
		return context.WithTimeout(parent, timeout)
	}
	return context.WithCancel(parent)
}

// JitterValue is 0 for no jitter.
func (t *Task) JitterValue() time.Duration { return OrDefault(t.Jitter, 0) }

const DefaultCatchUp = 1

func (t *Task) CatchUpValue() int { return OrDefault(t.CatchUp, DefaultCatchUp) }

const DefaultMaxConcurrent = 1

func (t *Task) MaxConcurrentValue() int {
	if t.MaxConcurrent == 0 {
		return DefaultMaxConcurrent
	}
	return t.MaxConcurrent
}

const DefaultMaxQueued = 100

func (t *Task) MaxQueuedValue() int { return OrDefault(t.MaxQueued, DefaultMaxQueued) }

// OrDefault returns *p, or fallback when p is nil. Only tasks built without Load
// have nil here, so pass the protective built-in default, not a bare zero.
func OrDefault[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}

// Schedulable is the one check for every clock-driven site. A task that isn't
// gets no cron entry, no jitter plan and no missed ticks, but stays visible and
// can be run by hand.
func (t *Task) Schedulable() bool { return t.Cron != "" && !t.Held() }

// Triggerable reports whether the task can be run by hand. A service never can;
// see ManuallyControllable.
func (t *Task) Triggerable() bool { return !t.Kind.IsService() && t.ManualTrigger }

// ManuallyControllable reports whether anyone may start, stop or restart this
// unit by hand, over any surface. false leaves only editing runwisp.toml.
func (t *Task) ManuallyControllable() bool { return t.ManualTrigger }

// Pausable reports whether an operator may pause the cron schedule. It ignores
// Held, so a pause survives a cron hold coming and going. A task that stops being
// Pausable has its pause cleared: TOML wins.
func (t *Task) Pausable() bool { return !t.Kind.IsService() && t.Cron != "" && t.ManualTrigger }

// StartsPaused reports whether the schedule is paused when the task is first
// registered.
func (t *Task) StartsPaused() bool { return !t.Autostart && t.Pausable() }

// TriggerBlockReason says why a task isn't Triggerable, for precise errors.
type TriggerBlockReason int

const (
	TriggerAllowed TriggerBlockReason = iota
	TriggerBlockedService
	TriggerBlockedManualDisabled
)

func (t *Task) CheckTrigger() TriggerBlockReason {
	if t.Kind.IsService() {
		return TriggerBlockedService
	}
	if !t.ManualTrigger {
		return TriggerBlockedManualDisabled
	}
	return TriggerAllowed
}

// IsFailureReason is the one place a run is classified as failed, for stats, UI,
// notifications and (within retry.IsFailedExecution) retries and restarts.
//
// Exit ranges and output matches only judge `failed` runs: a SIGTERM'd `stopped`
// run also has an exit code but is judged by its reason. A nil Failures.Reasons
// means the built-in set.
func (t *Task) IsFailureReason(reason EndReason, exitCode int, outputMatched bool) bool {
	if reason == ReasonSuccess {
		return false
	}
	reasons := t.Failures.Reasons
	if reasons == nil {
		reasons = defaultFailureReasons
	}
	if _, ok := reasons[reason]; ok {
		return true
	}
	if reason == ReasonFailed {
		if outputMatched {
			return true
		}
		for _, r := range t.Failures.ExitRanges {
			if exitCode >= r[0] && exitCode <= r[1] {
				return true
			}
		}
	}
	return false
}

func (t *Task) ResolvedExecutionDef() ExecutionDef {
	if t.ExecutionDef != nil {
		return t.ExecutionDef
	}
	if strings.TrimSpace(t.Run) == "" {
		return nil
	}
	return &ShellExecution{Script: t.Run, Shell: t.Shell, WorkingDir: t.WorkingDir, Umask: t.Umask, EnvBase: t.EnvBase}
}

type RunOnStartMode string

const (
	RunOnStartDaemon RunOnStartMode = "daemon"
	// RunOnStartBoot fires once per machine or container boot, like cron's
	// @reboot: a daemon restart doesn't fire it again.
	RunOnStartBoot RunOnStartMode = "boot"
)

type ConcurrencyPolicy string

const (
	PolicyQueue ConcurrencyPolicy = "queue"
	PolicySkip  ConcurrencyPolicy = "skip"
	PolicyKill  ConcurrencyPolicy = "kill"
)

// EnvBase is what a host shell run's environment starts from. cron gives a job a
// near-empty one, supervisord its own. Inheriting is friendlier but makes a job
// depend on how the daemon was started.
type EnvBase string

const (
	// EnvBaseInherit is the daemon's environment minus its RUNWISP_* internals.
	EnvBaseInherit EnvBase = "inherit"
	// EnvBaseClean is the minimal set crond guarantees: PATH, SHELL, HOME and
	// USER/LOGNAME.
	EnvBaseClean EnvBase = "clean"
)

// CleanEnvPath is crond's own compiled-in PATH (_PATH_DEFPATH), on purpose not
// the daemon's. A task that needs more sets PATH in its env.
const CleanEnvPath = "/usr/bin:/bin"

// Valid is false for "", which the config loader always resolves.
func (b EnvBase) Valid() bool { return b == EnvBaseInherit || b == EnvBaseClean }

type RestartPolicy string

const (
	RestartNever     RestartPolicy = "never"
	RestartAlways    RestartPolicy = "always"
	RestartOnFailure RestartPolicy = "on_failure"
)

// TaskKind is always explicit: the station stores it as sent, so neither side
// guesses a missing kind.
type TaskKind string

const (
	KindTask    TaskKind = "task"
	KindService TaskKind = "service"
)

func (k TaskKind) IsService() bool { return k == KindService }

// TaskSource is where a definition came from. config.sameDefinition masks it,
// since `runwisp promote` changes it without changing what runs.
type TaskSource string

const (
	// SourceNative is the operator's own TOML. As the zero value it also covers
	// compose-generated tasks, which have nothing to promote.
	SourceNative TaskSource = ""
	// SourceStaged comes from the machine-owned staging file
	// (runwisp.d/imported.toml): imported, not promoted yet.
	SourceStaged TaskSource = "staged"
	// SourceCron is read live from a crontab through [daemon] include_cron, which
	// RunWisp never writes to.
	SourceCron TaskSource = "cron"
)

func (s TaskSource) Promotable() bool { return s == SourceStaged || s == SourceCron }

// HoldReason is why a loaded task is not on the scheduler, derived like
// TaskSource. A hold stops only automatic firing: the task stays visible and can
// be run by hand, so a migration can be tried before the handover.
type HoldReason string

const (
	HeldByNothing HoldReason = ""
	// HeldByCron: a live system cron still reads this crontab. RunWisp stands
	// down, or both would fire the job. It clears when cron is stopped and
	// disabled, or with `runwisp takeover`.
	HeldByCron HoldReason = "cron"
)

// Service states as reported to the station; they must match the asyncapi
// ServiceInstanceState and ServiceState enums.
const (
	ServiceInstanceRunning    = "running"
	ServiceInstanceRestarting = "restarting"
	ServiceInstanceStopped    = "stopped"
	ServiceInstanceFatal      = "fatal"

	ServiceRunning  = "running"
	ServiceDegraded = "degraded"
	ServiceStopped  = "stopped"
	ServiceFatal    = "fatal"
)

// ServiceSnapshot is a service's state, sent to the station as service:status.
type ServiceSnapshot struct {
	TaskName         string
	State            string
	DesiredInstances int
	RunningInstances int
	Instances        []ServiceInstanceStatus
}

type BackoffCurve string

const (
	BackoffConstant    BackoffCurve = "constant"
	BackoffLinear      BackoffCurve = "linear"
	BackoffExponential BackoffCurve = "exponential"
)

const (
	LogOverflowDropNew = "drop_new" // stop writing; keep older output (task keeps running)
	LogOverflowDropOld = "drop_old" // rotate: keep recent output (task keeps running)
	LogOverflowKill    = "kill"     // kill the task
)

// DaemonInfo is what /api/daemon reports about the daemon.
//
// ServiceManaged: an init system started the daemon, so UIs suggest `runwisp
// stop` and `restart` instead of raw signals. SchedulingActive is false where the
// station schedules (`runwisp station`), so UIs hide next runs. ConfigStale and
// ConfigWarnings are computed per request; a skipped crontab job has no runs, so
// the warnings are one of the few places it shows.
type DaemonInfo struct {
	Version           string    `json:"version"`
	Name              string    `json:"name"`
	Fingerprint       string    `json:"fingerprint"`
	Port              int       `json:"port"`
	BasePath          string    `json:"basePath,omitempty" doc:"Public URL path prefix for the Web UI and API, e.g. /apps/runwisp. Absent at the root."`
	ExternalURL       string    `json:"externalUrl" doc:"Web UI base used for notification links: [daemon] external_url, else the address of the latest Web UI password sign-in. Empty when neither is known."`
	ExternalURLSource string    `json:"externalUrlSource,omitempty" enum:"config,detected" doc:"Where externalUrl came from. Omitted when externalUrl is empty."`
	StationEnabled    bool      `json:"stationEnabled"`
	StationURL        string    `json:"stationUrl,omitempty" doc:"This runner's page on the station once the station has named it, else the station's runner list. Omitted when no station is configured."`
	SchedulingActive  bool      `json:"schedulingActive"`
	ServiceManaged    bool      `json:"serviceManaged"`
	RunsAsRoot        bool      `json:"runsAsRoot" doc:"True when the daemon runs as root, so a shell on the host needs sudo to reach it (sudo runwisp reload)."`
	AuthDisabled      bool      `json:"authDisabled"`
	ConfigLoadedAt    time.Time `json:"configLoadedAt"`
	ConfigStale       bool      `json:"configStale"`
	ConfigWarnings    []string  `json:"configWarnings,omitempty" doc:"Non-fatal findings in the live config, e.g. crontab jobs include_cron could not schedule. Re-derived per request, so it tracks reloads."`
	CronChanged       []string  `json:"cronChanged,omitempty" doc:"Crontabs read via include_cron that changed on disk (edited, added or removed) since the config was loaded; a reload applies them. Re-derived per request; absent when none changed."`
	ResolvedTimezone  string    `json:"resolvedTimezone"`
	TimezoneSource    string    `json:"timezoneSource" enum:"config,system"`
	Tasks             []Task    `json:"tasks"`
	Capabilities      []CapInfo `json:"capabilities"`
	// UpdateAvailable is false when the check is off, offline or up to date.
	UpdateAvailable bool `json:"updateAvailable"`
	// LatestVersion is empty when there is no update or no check has succeeded.
	LatestVersion string `json:"latestVersion"`
	// CheckUpdates also gates the Web UI's feedback prompt.
	CheckUpdates bool `json:"checkUpdates"`
	// StartedAt is when the HTTP server came up; /api/system's uptime counts from
	// it.
	StartedAt time.Time `json:"startedAt"`
}

// InstanceInfo answers GET /api/daemon/identity, so a second `runwisp` on a taken
// port can tell which daemon holds it. Only the Unix socket and loopback peers
// may read it: these paths must not reach the network.
type InstanceInfo struct {
	App         string `json:"app" doc:"Always \"runwisp\"; lets a caller confirm the port-holder is a RunWisp daemon."`
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
	Pid         int    `json:"pid"`
	DataDir     string `json:"dataDir"`
	ConfigPath  string `json:"configPath"`
	// ConfigSource is "app" under `daemon --app`, where ConfigPath only anchors
	// relative paths.
	ConfigSource string `json:"configSource" enum:"file,app"`
	SocketPath   string `json:"socketPath"`
}

// TaskComposeRef is the compose file and service behind a task.
type TaskComposeRef struct {
	File        string `json:"file"`
	Service     string `json:"service,omitempty"`
	ProjectName string `json:"projectName"`
}

type CapInfo struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

// TaskRegistration is per-task state that outlives the task's runs.
type TaskRegistration struct {
	TaskName    string
	FirstSeenAt time.Time
	// PausedAt is nil unless the cron schedule is paused.
	PausedAt *time.Time
	// ResumedAt keeps catch-up from counting a paused window as missed.
	ResumedAt *time.Time
	// LastRunAt is the newest CreatedAt of any run, kept after that run is
	// deleted, so catch-up never anchors earlier than the task really ran.
	LastRunAt *time.Time
}
