// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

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

// SanitizeTaskName replaces unsafe characters with underscores, making the
// name safe for use in file paths and other identifiers. Deliberately
// stricter than TaskNamePattern: characters like `:` and `.` are valid in
// task names but get flattened here so log directories stay portable
// (e.g. NTFS mounts under WSL reject colons).
func SanitizeTaskName(name string) string {
	return taskNameSanitizer.ReplaceAllString(name, "_")
}

// TaskNameMaxLength caps task names so they fit comfortably in filenames,
// log paths, and URL segments without further truncation.
const TaskNameMaxLength = 100

// TaskNamePatternString is the canonical regular expression that defines a
// valid task name. Kept in sync with the huma `pattern:` tags on REST
// request inputs so an operator who passes TOML validation can also call
// the API for the same name.
const TaskNamePatternString = `^[a-zA-Z0-9._:-]+$`

var TaskNamePattern = regexp.MustCompile(TaskNamePatternString)

// ValidateTaskName checks that a name is non-empty, within the length cap,
// and matches TaskNamePattern. It is the single source of truth for task
// name validation across the daemon (TOML loader, REST handlers, etc.).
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

// Task describes a runnable task loaded from configuration.
//
// Duration and size fields are parsed from their human-readable TOML form
// (e.g. "30m", "100mb") at config load time and stored as native Go types.
// JSON output therefore renders them as integer nanoseconds / bytes.
//
// Pointer-typed knobs (Jitter, CatchUp, Timeout, GracefulStop, RestartDelay,
// HealthyAfter, RestartAttempts, RetryDelay, KeepRuns) tell an explicit zero
// such as `timeout = "0s"` apart from an omitted key: nil inherits [defaults]
// and then the built-in default, while an explicit zero overrides both.
type Task struct {
	Name        string   `toml:"-"                     json:"name"`
	Kind        TaskKind `toml:"-"                     json:"kind,omitempty" enum:"task,service" doc:"Whether this is a scheduled task or an always-on service"`
	Group       string   `toml:"group,omitempty"       json:"group,omitempty"`
	Description string   `toml:"description,omitempty" json:"description,omitempty"`

	Cron     string `toml:"cron,omitempty"               json:"cron,omitempty"`
	Timezone string `toml:"timezone,omitempty"           json:"timezone,omitempty" doc:"IANA timezone for cron evaluation; falls back to daemon.timezone, then the daemon's resolved system timezone"`
	// Jitter caps how far a cron task's start may slip so tasks sharing a fire
	// time take turns instead of all stampeding the machine at once. Jittered
	// runs pass through a daemon-wide work-conserving gate that targets one run
	// in flight at a time: a task runs as soon as the gate frees (right at its
	// tick when nothing contends) and slips up to this window only under
	// contention, when each task is released on its own staggered slot. The
	// slots are computed at startup and on reload by leveling overlapping
	// windows on a 24-hour time-of-day dial (same TOML + clock yields the same
	// slots), but actual start times depend on run durations, like the queue
	// policy. Task-only (services start every instance at boot) and a no-op
	// without a cron. nil and *0 both mean "no jitter". Read via JitterValue.
	Jitter *time.Duration `toml:"-" json:"jitter,omitempty" doc:"Cap how far a cron task's start may slip so tasks sharing a fire time take turns through a daemon-wide one-at-a-time gate instead of stampeding; a run starts as soon as the gate frees and slips up to this window only under contention, in nanoseconds"`
	// ManualTrigger means different things by Kind: on a task, whether it can
	// be run outside its cron schedule (see Triggerable). On a service,
	// whether it can be stopped/restarted/started outside its restart policy
	// (see ManuallyControllable): false locks it to the supervisor, changeable
	// only by editing runwisp.toml and reloading. Defaults true either way.
	ManualTrigger bool `toml:"manual_trigger,omitempty"        json:"manualTrigger"`
	// CatchUp is the maximum number of missed cron ticks to re-run at startup
	// after downtime: 0 skips (re-run none), 1 re-runs only the most recent, N
	// re-runs up to the N most recent (older ticks are recorded as missed but not
	// re-fired). Cron-task concept; resolved to non-nil by the config loader.
	// Read via CatchUpValue, which falls back to DefaultCatchUp when nil.
	CatchUp *int `toml:"catch_up,omitempty" json:"catchUp,omitempty" doc:"Max missed cron ticks to re-run at startup after downtime: 0 skips, 1 re-runs only the most recent, N re-runs up to the N most recent"`
	// RunOnStart fires the task once at daemon boot, independent of cron and
	// catch-up. Task-only — services already start every instance at boot.
	// RunOnStartMode says which start counts; it is non-empty exactly when
	// RunOnStart is true. Both are kept so the REST boolean stays as it was.
	RunOnStart     bool           `toml:"-" json:"runOnStart" doc:"For tasks: fire once at daemon startup, in addition to any cron schedule"`
	RunOnStartMode RunOnStartMode `toml:"-" json:"runOnStartMode,omitempty" enum:"daemon,boot" doc:"For run_on_start tasks: daemon fires on every daemon start, boot once per machine (or container) boot"`

	// Timeout: nil and *0 both mean "no timeout". Read via TimeoutValue.
	Timeout *time.Duration `toml:"-"                       json:"timeout,omitempty" doc:"Per-run timeout in nanoseconds"`
	// WarnAfter is the soft counterpart to Timeout: a run still going this long
	// after it started raises one long_running notification and keeps running.
	// Task-only; nil and *0 both mean "no warning". Read via WarnAfterValue.
	WarnAfter *time.Duration `toml:"-" json:"warnAfter,omitempty" doc:"For tasks: send a long_running notification once when a run is still going after this long, without stopping it, in nanoseconds; 0 means no warning"`
	// GracefulStop of 0 kills immediately, with no grace window. Applies to
	// tasks and services. Config-loaded and station-declared tasks always have it
	// resolved (config.ApplyUnitDefaults); nil only occurs for tasks built in
	// tests and is read as 0 (immediate SIGKILL) via GracefulStopValue.
	GracefulStop  *time.Duration    `toml:"-"                       json:"gracefulStop,omitempty" doc:"Window between the stop signal and SIGKILL when a run is stopped, in nanoseconds; 0 means kill immediately"`
	StopSignal    string            `toml:"-"                       json:"stopSignal,omitempty" enum:"SIGTERM,SIGINT,SIGQUIT,SIGHUP,SIGKILL,SIGUSR1,SIGUSR2" doc:"Signal sent to stop a run before SIGKILL; defaults to SIGTERM"`
	Restart       RestartPolicy     `toml:"restart,omitempty"       json:"restart,omitempty" enum:"never,always,on_failure" doc:"For services: whether and when an instance is restarted (defaults to always). Tasks re-run a failed run via retry_* instead."`
	MaxConcurrent int               `toml:"max_concurrent,omitempty" json:"maxConcurrent,omitempty" doc:"Maximum overlapping runs allowed for this task"`
	MaxQueued     *int              `toml:"max_queued,omitempty"    json:"maxQueued,omitempty" doc:"Maximum runs that can wait when on_overlap = queue; 0 means none wait, so a trigger that finds every slot busy is dropped as queue_full"`
	OnOverlap     ConcurrencyPolicy `toml:"on_overlap,omitempty"    json:"onOverlap,omitempty" enum:"queue,skip,kill" doc:"How overlapping runs are handled"`

	Instances int `toml:"instances,omitempty"      json:"instances,omitempty" doc:"For services: number of always-running instances"`
	// RestartDelay of 0 restarts instantly. Service-only; always resolved to
	// non-nil by the config loader's defaulting pass.
	RestartDelay   *time.Duration `toml:"-"                        json:"restartDelay,omitempty" doc:"For services: base delay before each restart, in nanoseconds; 0 means restart instantly"`
	RestartBackoff BackoffCurve   `toml:"restart_backoff,omitempty" json:"restartBackoff,omitempty" enum:"constant,linear,exponential" doc:"Backoff curve between consecutive restarts"`
	// HealthyAfter is the uptime an instance must reach to count as healthy.
	// Reaching it both resets the restart-backoff counter and clears the
	// failed-start streak; fast failures below it accrue toward RestartAttempts.
	// With a HealthCheck it is instead the deadline for the first passing probe.
	// 0 means healthy the instant it starts. Service-only; always resolved to
	// non-nil by the config loader's defaulting pass.
	HealthyAfter *time.Duration `toml:"-" json:"healthyAfter,omitempty" doc:"For services: an instance that runs at least this long counts as healthy — resets the restart counter and clears the failed-start streak; fast exits below it count toward restart_attempts, in nanoseconds; 0 means healthy immediately on start. With a health_check, the deadline for its first pass instead."`
	// RestartAttempts is the number of consecutive fast failures a service
	// instance is allowed before the supervisor marks it FATAL. Service-only
	// (tasks re-run via retry_*). 0 gives up on the very first failure. Resolved
	// to non-nil for services by the config loader's defaulting pass.
	RestartAttempts *int `toml:"-" json:"restartAttempts,omitempty" doc:"For services: consecutive fast failures tolerated before the instance is marked FATAL; 0 means give up after the very first failure"`
	// Priority orders service start at boot only (lower starts first; ties break
	// on name). It is not a dependency or readiness gate. Service-only.
	Priority int `toml:"-" json:"priority,omitempty" doc:"For services: boot start order, lowest first (name breaks ties). Start order only — not a dependency."`
	// Autostart controls whether a unit starts on its own; config-loaded units
	// default to true. A service with false boots in the stopped state and must
	// be started via the API/UI; that is re-derived from TOML each boot. A cron
	// task with false gets its schedule paused the first time RunWisp registers
	// it, and once resumed stays resumed (see StartsPaused).
	Autostart bool `toml:"-" json:"autostart" doc:"For services: whether instances start at boot. False boots in the stopped state until started via API/UI. For cron tasks: false starts the schedule paused when the task is first registered, until it is resumed."`
	// DependsOn names other services that must become healthy before this one
	// starts at boot. Boot ordering only — not a workflow DAG: no cascade
	// restarts, no run-to-completion edges. Service-only. A dependent that
	// never sees its dep go healthy starts anyway after a bounded window.
	DependsOn []string `toml:"-" json:"dependsOn,omitempty" doc:"For services: service names that must be healthy before this one starts at boot — boot ordering only, not a workflow DAG"`
	// HealthCheck is the service's probe, mapped from [services.*.health_check].
	// It is a task in its own right — cron, timeout, failures, retry_* and the
	// exec keys all mean what they mean on [tasks.*] — but it is never
	// registered, scheduled, or persisted: the runtime runs it alongside each
	// live instance and its outcome only decides that instance's health.
	// Service-only; nil means health is judged by HealthyAfter uptime alone.
	HealthCheck *Task `toml:"-" json:"-"`

	RetryAttempts int `toml:"retry_attempts,omitempty" json:"retryAttempts,omitempty"`
	// RetryDelay of 0 retries with no delay; nil falls back to
	// config.DefaultRetryDelay in ComputeRetryDelay. Task-only.
	RetryDelay   *time.Duration `toml:"-"                        json:"retryDelay,omitempty" doc:"Base delay before each retry, in nanoseconds; 0 retries with no delay"`
	RetryBackoff BackoffCurve   `toml:"retry_backoff,omitempty"  json:"retryBackoff,omitempty" enum:"constant,linear,exponential" doc:"Backoff curve between consecutive retries"`

	LogMaxSize int64  `toml:"-"                     json:"logMaxSize,omitempty" doc:"Per-run log size cap in bytes"`
	LogOnFull  string `toml:"log_on_full,omitempty" json:"logOnFull,omitempty" enum:"drop_new,drop_old,kill" doc:"What to do when log output exceeds log_max_size"`

	KeepRuns *int `toml:"keep_runs,omitempty" json:"keepRuns,omitempty" doc:"Row-count retention cap on runs that weren't skipped; 0 keeps none, omitted inherits the [defaults] value (or no cap)"`
	// KeepSkips caps skipped runs (skipped, dst_skipped, queue_full that aren't
	// failures) on their own. Nil keeps them while newer than the oldest kept
	// real run, at most SkipsPerKeptRun × KeepRuns.
	KeepSkips *int          `toml:"keep_skips,omitempty" json:"keepSkips,omitempty" doc:"Row-count retention cap on skipped runs; 0 keeps none, omitted inherits the [defaults] value (or follows keep_runs)"`
	KeepFor   time.Duration `toml:"-"                    json:"keepFor,omitempty" doc:"Retention window in nanoseconds; 0 means no cap was configured"`

	Env     map[string]string `toml:"env,omitempty"      json:"env,omitempty"      doc:"Environment variables overlaid on the task's process env. Values are visible to authenticated operators in the API/UI; env_file values merge in beneath the inline entries."`
	EnvFile string            `toml:"env_file,omitempty" json:"envFile,omitempty" doc:"Path to a dotenv file whose KEY=VALUE pairs merge into env (inline entries win). Values are visible in the API/UI like inline env."`
	// Secrets holds [tasks.*.secrets] plus secrets_file-derived pairs. Hidden
	// from JSON/TOML so values never leak to API/UI/station serialization.
	Secrets     map[string]string `toml:"-" json:"-"`
	SecretsFile string            `toml:"secrets_file,omitempty" json:"secretsFile,omitempty" doc:"Path to a dotenv file whose KEY=VALUE pairs are injected into the task's process env. The path is visible in the API/UI; keys and values are not."`

	// Parameters declares per-execution inputs an operator may supply at manual
	// trigger time (env vars, positional args, options, flags). Scheduled
	// firings use the declared defaults. Declarations come from TOML only — the
	// API/UI supply values, never definitions. Mapped from [tasks.*.params].
	Parameters []TaskParam `toml:"-" json:"parameters,omitempty" doc:"Per-execution parameters an operator may supply at manual trigger time; scheduled runs use the declared defaults"`
	// HookTokens holds hook_tokens: bearer secrets that let a caller drive this
	// one unit via POST /api/hooks/tasks/{name}/<action> without a session.
	// Hidden from JSON/TOML so values never leak to API/UI/station
	// serialization.
	HookTokens []HookToken `toml:"-" json:"-"`

	// Agent is the AI agent that follows the task's command, or is the whole
	// task when there is no command. Task-only; nil for every other task.
	Agent *AgentSpec `toml:"-" json:"agent,omitempty" doc:"The AI agent this task runs; absent when it runs none"`

	Run          string          `toml:"run,omitempty" json:"-"`
	ExecutionDef ExecutionDef    `toml:"-"             json:"-"`
	Compose      *TaskComposeRef `toml:"-"             json:"compose,omitempty" doc:"Provenance metadata for tasks imported from a docker compose file"`

	// Source is where this task's definition came from, which is what the API/UI
	// "staged"/"cron" badge and the display-only Promote affordance are built on.
	// Derived from the entry's origin file at config load — re-derived every load,
	// so promoting a task into the root flips it to native automatically. Never a
	// TOML key.
	Source TaskSource `toml:"-" json:"source,omitempty" enum:"staged,cron" doc:"Where this task's definition came from: native (hand-authored TOML), staged (imported, not yet promoted), or cron (read live from a crontab via daemon.include_cron)"`
	// SourceFile is the absolute path of the file the definition came from, for
	// the sources where naming it is the useful part: which crontab a cron-sourced
	// task lives in, or which staging file to promote out of. Empty for native.
	SourceFile string `toml:"-" json:"sourceFile,omitempty" doc:"Absolute path of the crontab or staging file this task's definition was read from; empty for hand-authored TOML"`
	// HeldBy records that something other than RunWisp owns this task's schedule,
	// so the scheduler must not register it. Derived at config load from the
	// machine's state — currently only "a live cron daemon reads this crontab
	// itself" — and re-derived every load, so retiring cron and reloading clears
	// it. Never a TOML key: a hold is not something the operator configures.
	//
	// Unlike Source/SourceFile, this is NOT masked by config.sameDefinition: it
	// changes what fires, so a flip has to reach the reconciler as a schedule
	// change and get the cron entry registered (or dropped). Masking it would turn
	// "held, and visibly so" into "silently never runs".
	HeldBy HoldReason `toml:"-" json:"heldBy,omitempty" enum:"cron" doc:"Why this task is loaded but not on the scheduler: 'cron' means a live system cron daemon still reads the crontab it came from and is running it, so RunWisp stands down. Manual triggers still work. Empty means RunWisp owns the schedule."`
	// OutputRedirect is the file the run command sends its output to
	// (`>> /var/log/backup.log`), so a run with an empty log can say where its
	// output went instead of "no output". Derived from Run at config load, never
	// a TOML key; it changes only when Run does.
	OutputRedirect string `toml:"-" json:"outputRedirect,omitempty" doc:"File the run command redirects its output to (for example /var/log/backup.log or /dev/null), read from the command at config load; RunWisp can't capture output sent there. Absent when the command has no output redirect."`
	// WorkingDir is resolved to an absolute path at config load (relative to
	// the runwisp.toml directory). Empty inherits the daemon's working dir.
	//
	// One case stays literal: a `~` on a task that also sets RunUser means that
	// user's home, which the executor resolves per run from the credential it
	// looked up. See config.homeIsTheRunUsers and executor.resolveWorkingDir.
	WorkingDir string `toml:"-" json:"workingDir,omitempty" doc:"Resolved working directory for the task's process; empty inherits the daemon's working directory. A literal \"~\" means the run-as user's home, resolved at run time"`
	// Shell is the interpreter for `run` scripts, defaulting to /bin/sh. Must
	// be an absolute path. The invocation is `<shell> -e -c <script>` when the
	// interpreter is a recognised POSIX shell (ShellSupportsErrexit), so a
	// multi-line script stops at its first failing command, and
	// `<shell> -c <script>` otherwise.
	Shell string `toml:"-" json:"shell,omitempty" doc:"Absolute path to the shell interpreter for run scripts; defaults to /bin/sh"`
	// Umask is the canonical 4-digit octal file-creation mask applied in the
	// child before the run script executes. Empty inherits the daemon's umask.
	Umask string `toml:"-" json:"umask,omitempty" doc:"Octal file-creation mask applied to the run's process; empty inherits the daemon's umask"`
	// EnvBase selects what the run's environment starts from — the daemon's own
	// ("inherit", the default) or crond's minimal set ("clean"). Host shell runs
	// only; the container backends already build env from task.Env/Secrets alone.
	EnvBase EnvBase `toml:"-" json:"envBase,omitempty" doc:"What the run's environment starts from: 'inherit' (the daemon's, the default) or 'clean' (PATH, SHELL, HOME, USER/LOGNAME only, as crond gives a job)"`
	// RunUser drops the run's process to another OS user (and optionally group)
	// in `user` or `user:group` form; names or numeric ids are accepted on either
	// side. Empty runs as the daemon's own uid/gid. Switching users needs the
	// daemon running as root. Resolved at run time, not config load — the target
	// account may not exist when the config is validated. Rejected on
	// compose-backed tasks (the container runtime owns the container's user).
	RunUser string `toml:"-" json:"user,omitempty" doc:"Run the process as this OS user, in 'user' or 'user:group' form (name or numeric id). Empty runs as the daemon's user; switching users needs the daemon running as root."`
	// Failures is the task's resolved failure classification, parsed from the
	// `failures` TOML tokens by config's parse step (ParseFailures). It answers
	// "does a terminal run count as a failure?" for stats, UI attention,
	// notifications, and (intersected with the fixed retry.IsFailedExecution
	// ceiling) retry/restart eligibility; its output patterns also drive the
	// executor's per-line output matching. A nil Failures.Reasons map means "not
	// configured" (a Task built outside the config loader); IsFailureReason then
	// falls back to the built-in default set. Config-internal — never
	// serialized to API/UI/station.
	Failures FailureMatcher `toml:"-" json:"-"`

	// FailureSpec is the task's parsed but not-yet-resolved `failures` list,
	// carried from config's parse step to ApplyDefaults, which resolves it
	// against the inherited [defaults] matcher into Failures
	// and clears this back to nil. Config-load-only: nil on any task the loader
	// has finished with (and on Tasks built outside the loader).
	FailureSpec *FailureSpec `toml:"-" json:"-"`

	// FailureTokens is the `failures` list the task's own TOML set, rendered
	// by FailureSpec.Strings and kept after config load for tasks:sync (which
	// sends it as options.failures). nil when the TOML set none, so an
	// inherited [defaults] list is not sent.
	FailureTokens []string `toml:"-" json:"-"`

	// Ephemeral marks a task the daemon registered at runtime for a single
	// station-dispatched inline execution (never from TOML, never in the task
	// registry). The run manager reaps such a task — and its queue-drain
	// goroutine — once its last run retires with nothing queued, since reconcile
	// (which only ever sees registry/TOML tasks) has no path to remove it.
	// Runtime-only: never serialized to API/UI/station/TOML.
	Ephemeral bool `toml:"-" json:"-"`

	// StationTaskID is set on a service the control plane created at runtime via
	// service:apply (never from TOML, never in the config registry): the
	// station's taskId, which the station knows the service by. Only such a
	// service may be torn down by service:remove: a TOML-defined [services.*]
	// entry is owned by disk. Deliberately distinct from Ephemeral: that flag
	// hooks the run-manager's one-shot reaper, which would wrongly delete a
	// station service the moment it's idle (stopped) rather than only on an
	// explicit remove. Runtime-only: never serialized to API/UI/station/TOML.
	StationTaskID string `toml:"-" json:"-"`
}

// Held reports whether something other than RunWisp owns this task's firing.
// Checked directly (rather than via Schedulable) by the boot paths that fire a
// task without consulting a clock at all: a crontab's `@reboot` line becomes
// run_on_start with no cron, and cron fires it too.
func (t *Task) Held() bool { return t.HeldBy != HeldByNothing }

// GracefulStopValue returns the configured stop-signal-to-SIGKILL window, or 0
// (kill immediately) when unset. Config-loaded tasks always have it resolved by
// ApplyDefaults; nil only occurs for tasks built outside config.Load.
func (t *Task) GracefulStopValue() time.Duration { return OrDefault(t.GracefulStop, 0) }

// TimeoutValue returns the configured per-run timeout, or 0 ("no timeout") when
// unset or explicitly disabled with `timeout = "0s"`. Both nil and *0 mean the
// run manager arms no timeout timer.
func (t *Task) TimeoutValue() time.Duration { return OrDefault(t.Timeout, 0) }

// WarnAfterValue returns the configured long-running warning threshold, or 0
// ("no warning") when unset or explicitly disabled with `warn_after = "0s"`.
func (t *Task) WarnAfterValue() time.Duration { return OrDefault(t.WarnAfter, 0) }

// WithTimeout derives the context one execution of the task runs under: bounded
// by its timeout when one is set, otherwise only cancellable. The single place
// `timeout` is enforced, for runs and health-check probes alike, except a
// container run's: its clock starts once the container does, not with the
// image build before it, so the container backend arms it itself, and an
// agent task's: the wait for a free agent slot doesn't count, so the executor
// arms it per stage.
func (t *Task) WithTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	if _, ok := t.ResolvedExecutionDef().(*ContainerExecution); ok || t.Agent != nil {
		return context.WithCancel(parent)
	}
	if timeout := t.TimeoutValue(); timeout > 0 {
		return context.WithTimeout(parent, timeout)
	}
	return context.WithCancel(parent)
}

// JitterValue returns the configured start-spread window, or 0 ("no jitter")
// when unset or explicitly disabled with `jitter = "0s"`.
func (t *Task) JitterValue() time.Duration { return OrDefault(t.Jitter, 0) }

// DefaultCatchUp is the built-in catch_up value applied when the key is omitted:
// re-run only the most recent missed cron tick after downtime.
const DefaultCatchUp = 1

// CatchUpValue returns the maximum number of missed cron ticks to re-run, falling
// back to DefaultCatchUp when unset. Config-loaded tasks always have it resolved
// by ApplyDefaults; nil only occurs for tasks built outside config.Load.
func (t *Task) CatchUpValue() int { return OrDefault(t.CatchUp, DefaultCatchUp) }

// DefaultMaxConcurrent is the max_concurrent applied when the key is omitted.
const DefaultMaxConcurrent = 1

// MaxConcurrentValue returns how many runs may overlap, falling back to
// DefaultMaxConcurrent when unset.
func (t *Task) MaxConcurrentValue() int {
	if t.MaxConcurrent == 0 {
		return DefaultMaxConcurrent
	}
	return t.MaxConcurrent
}

// DefaultMaxQueued is the built-in max_queued applied when the key is omitted.
const DefaultMaxQueued = 100

// MaxQueuedValue returns how many runs may wait when on_overlap = "queue",
// falling back to DefaultMaxQueued when unset. 0 means no run waits.
func (t *Task) MaxQueuedValue() int { return OrDefault(t.MaxQueued, DefaultMaxQueued) }

// RetryDelayValue returns the configured base retry delay, or 0 when unset. Note
// the 5s builtin fallback lives in retry.ComputeRetryDelay, which reads the
// pointer directly so an explicit "0s" stays 0.
func (t *Task) RetryDelayValue() time.Duration { return OrDefault(t.RetryDelay, 0) }

// OrDefault returns *p, or fallback when p is nil. A nil pointer reaches a
// runtime consumer only for tasks built without Load (test literals, station
// ad-hoc dispatch); Load always resolves defaults to concrete pointers, so the
// fallback should be the protective built-in default, not a bare zero.
func OrDefault[T any](p *T, fallback T) T {
	if p == nil {
		return fallback
	}
	return *p
}

// Schedulable reports whether the scheduler should fire this task on a clock.
// The one predicate every clock-driven site consults, so "has no schedule" and
// "something else owns the schedule" can never drift apart: a task that is not
// schedulable gets no cron entry, no jitter plan, and no missed-tick accounting —
// while staying fully visible and manually triggerable.
func (t *Task) Schedulable() bool { return t.Cron != "" && !t.Held() }

// Triggerable reports whether this task can be started via the API/UI/CLI
// trigger path. A service is never ad-hoc runnable this way regardless of
// ManualTrigger; see ManuallyControllable for what ManualTrigger gates on a
// service.
func (t *Task) Triggerable() bool { return !t.Kind.IsService() && t.ManualTrigger }

// ManuallyControllable reports whether start/stop/restart may act on this
// task or service outside its own policy (restart policy for a service, cron
// schedule for a task), via the Web UI, TUI, CLI, REST API, or the station
// control plane. false locks it to hands-off supervision: only a
// runwisp.toml edit + reload can change its running state.
func (t *Task) ManuallyControllable() bool { return t.ManualTrigger }

// Pausable reports whether an operator may pause this task's cron schedule at
// runtime: a cron task (not a service) whose ManualTrigger allows manual
// control. Held is deliberately not consulted, so a pause survives a cron hold
// coming and going; pausing a task that is currently held is refused
// separately. A pause on a task that stops being Pausable (a reload removes
// its cron or sets manual_trigger = false) is cleared: TOML wins.
func (t *Task) Pausable() bool { return !t.Kind.IsService() && t.Cron != "" && t.ManualTrigger }

// StartsPaused reports whether this task's schedule is paused when RunWisp
// registers it for the first time: autostart = false on a pausable cron task.
func (t *Task) StartsPaused() bool { return !t.Autostart && t.Pausable() }

// TriggerBlockReason identifies which of Triggerable's two conditions fails,
// so a manual-trigger surface (REST, standalone CLI run) can
// report a precise error without re-deriving the rule itself. CheckTrigger is
// the one place that decides the order the two conditions are checked in.
type TriggerBlockReason int

const (
	TriggerAllowed TriggerBlockReason = iota
	TriggerBlockedService
	TriggerBlockedManualDisabled
)

// CheckTrigger reports why t is not Triggerable, or TriggerAllowed when it is.
func (t *Task) CheckTrigger() TriggerBlockReason {
	if t.Kind.IsService() {
		return TriggerBlockedService
	}
	if !t.ManualTrigger {
		return TriggerBlockedManualDisabled
	}
	return TriggerAllowed
}

// IsFailureReason reports whether a terminal run ending with the given reason
// and exit code — and whether its output matched one of the task's output
// patterns — counts as a failure under this task's `failures` policy. It is
// the single source of truth for failure classification: stats, UI attention,
// and notifications all resolve through it (and the persisted run.IsFailure bit
// it produces). retry/restart eligibility also consults it, intersected with
// the fixed runtime/retry.IsFailedExecution ceiling.
//
// A nil Failures.Reasons map (a Task literal built outside the config loader —
// tests, ad-hoc dispatch) falls back to the built-in default set. Exit ranges
// and output matches only apply to the `failed` reason (a run that actually
// exited; the executor ends an output-matched exit-0 run as `failed`); a
// non-`failed` reason with an incidental exit code (a SIGTERM'd `stopped` run)
// is classified purely by its reason.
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

// ResolvedExecutionDef returns the runtime execution definition for the task.
func (t *Task) ResolvedExecutionDef() ExecutionDef {
	if t.ExecutionDef != nil {
		return t.ExecutionDef
	}
	if strings.TrimSpace(t.Run) == "" {
		return nil
	}
	return &ShellExecution{Script: t.Run, Shell: t.Shell, WorkingDir: t.WorkingDir, Umask: t.Umask, EnvBase: t.EnvBase}
}

// RunOnStartMode selects which start fires a run_on_start task.
type RunOnStartMode string

const (
	// RunOnStartDaemon fires on every daemon start (`run_on_start = true`).
	RunOnStartDaemon RunOnStartMode = "daemon"
	// RunOnStartBoot fires once per machine or container boot, the cron
	// @reboot rule: a daemon restart within the same boot does not re-fire.
	RunOnStartBoot RunOnStartMode = "boot"
)

// ConcurrencyPolicy controls how overlapping runs are handled.
type ConcurrencyPolicy string

const (
	PolicyQueue ConcurrencyPolicy = "queue"
	PolicySkip  ConcurrencyPolicy = "skip"
	PolicyKill  ConcurrencyPolicy = "kill"
)

// EnvBase selects what a host shell run's environment starts from, before the
// task's own env, secrets, and parameters are layered on top.
//
// It exists because the two schedulers RunWisp replaces disagree: crond hands a
// job a near-empty environment, while a supervisord program — and RunWisp
// itself, until a task says otherwise — inherits the supervisor's. Inheriting
// is the friendlier default (a task sees the PATH you tested it with), but it
// also means a job's behaviour depends on how the daemon happened to be
// started, which is exactly the surprise an operator migrating off cron does
// not want.
type EnvBase string

const (
	// EnvBaseInherit starts from the daemon's own environment, minus its
	// RUNWISP_* internals. The default.
	EnvBaseInherit EnvBase = "inherit"
	// EnvBaseClean starts from the minimal set crond guarantees a job — PATH,
	// SHELL, HOME, USER/LOGNAME — and nothing the daemon was started with.
	EnvBaseClean EnvBase = "clean"
)

// CleanEnvPath is the PATH an env_base = "clean" run starts with: crond's own
// compiled-in default (_PATH_DEFPATH). Deliberately not the daemon's PATH: the
// whole point of a clean base is that the run doesn't depend on how the daemon
// was launched. A task that needs more sets PATH in its own env, which layers
// over this.
const CleanEnvPath = "/usr/bin:/bin"

// Valid reports whether b is a value the executor knows how to honor. The empty
// string is not valid: the config loader resolves it to EnvBaseInherit, so a
// zero value reaching this check means it bypassed the loader.
func (b EnvBase) Valid() bool { return b == EnvBaseInherit || b == EnvBaseClean }

// RestartPolicy controls whether and when a task is restarted after completion.
type RestartPolicy string

const (
	RestartNever     RestartPolicy = "never"
	RestartAlways    RestartPolicy = "always"
	RestartOnFailure RestartPolicy = "on_failure"
)

// TaskKind distinguishes scheduled/manual tasks from always-on services. The
// value is always explicit ("task" or "service"): it is emitted verbatim on the
// sync wire and stored verbatim by station, so neither side infers a missing kind.
type TaskKind string

const (
	KindTask    TaskKind = "task"
	KindService TaskKind = "service"
)

// IsService reports whether the task is an always-on service.
func (k TaskKind) IsService() bool { return k == KindService }

// TaskSource is where a task's definition came from. It is derived provenance,
// not part of the definition: the same task reads as SourceStaged before
// `runwisp promote` and SourceNative after, with nothing about what runs having
// changed. config.sameDefinition masks it for exactly that reason.
//
// A string enum rather than a pair of bools so the three cases stay mutually
// exclusive by construction — "staged and cron" is not a state that exists, and a
// bool pair would let it be represented.
type TaskSource string

const (
	// SourceNative is a task the operator wrote in their own TOML. The zero value,
	// so a Task nobody stamped reads as native — which is the honest answer for a
	// compose-generated task, and the one that offers no Promote affordance.
	SourceNative TaskSource = ""
	// SourceStaged is a task whose definition lives in the machine-owned staging
	// file (runwisp.d/imported.toml, written by `runwisp import` and rewritten by
	// `runwisp promote`): imported, not yet promoted to native TOML.
	SourceStaged TaskSource = "staged"
	// SourceCron is a task read live from a real crontab via [daemon] include_cron.
	// The crontab is the definition — RunWisp never writes to it — so the task
	// changes when the operator runs `crontab -e`, not when they edit TOML.
	SourceCron TaskSource = "cron"
)

// Promotable reports whether this source has a `runwisp promote` path into the
// operator's own TOML.
func (s TaskSource) Promotable() bool { return s == SourceStaged || s == SourceCron }

// HoldReason names why a task is loaded and visible but deliberately not on the
// scheduler. Derived at config load like TaskSource, never a TOML key: the
// operator does not ask for a hold, the machine's state produces one.
//
// A hold withholds *automatic firing only*. A held task still appears in the task
// list with its schedule, and `runwisp run` / the API trigger still run it — the
// point of a migration is to be able to check a job works under RunWisp before
// handing the schedule over.
type HoldReason string

const (
	// HeldByNothing is the zero value: this task is the scheduler's to fire.
	HeldByNothing HoldReason = ""
	// HeldByCron is a task read from a crontab that a live system cron daemon is
	// still reading itself. Both schedulers firing the same job is invisible
	// until a non-idempotent one runs twice, so RunWisp stands down and says so
	// rather than racing cron for it. Cleared by retiring cron: `runwisp
	// takeover`, or stopping and disabling cron (the hold watcher notices).
	HeldByCron HoldReason = "cron"
)

// Service instance/roll-up state strings reported to station. They mirror the
// asyncapi ServiceInstanceState / ServiceState enums so the station bridge maps
// them without translation.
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

// ServiceSnapshot is the supervisor + live-run view of one service, built by
// the runtime manager and forwarded to station as a service:status message.
type ServiceSnapshot struct {
	TaskName         string
	State            string
	DesiredInstances int
	RunningInstances int
	Instances        []ServiceInstanceStatus
}

// BackoffCurve is the shape of delay growth between consecutive restarts
// (restart_backoff) or retries (retry_backoff).
type BackoffCurve string

const (
	BackoffConstant    BackoffCurve = "constant"
	BackoffLinear      BackoffCurve = "linear"
	BackoffExponential BackoffCurve = "exponential"
)

// Log overflow behavior when task output exceeds log_max_size.
const (
	LogOverflowDropNew = "drop_new" // stop writing; keep older output (task keeps running)
	LogOverflowDropOld = "drop_old" // rotate: keep recent output (task keeps running)
	LogOverflowKill    = "kill"     // kill the task
)

// DaemonInfo holds static identity/config data exposed via /api/daemon.
//
// ResolvedTimezone is the IANA zone the scheduler is actually using; it equals
// either the operator's explicit [daemon] timezone or — when omitted — the
// system zone the daemon detected at boot. TimezoneSource ("config" or
// "system") tells the UI which path produced the value, so the Web UI header
// can label the chip without re-implementing the resolver.
// ServiceManaged is true when the daemon process was started by an init
// system (systemd / launchd) rather than by hand. UIs use it to steer the
// operator toward `runwisp stop` / `runwisp restart` instead of raw signals
// that would desync the service manager.
//
// ConfigLoadedAt is when the daemon read runwisp.toml; ConfigStale flips to
// true when the file (or a referenced env_file) has changed on disk since.
// ConfigStale is recomputed per request, not cached. So is ConfigWarnings, which
// carries what the daemon would print at boot: a skipped crontab job has no runs,
// so this is one of the few places it can be seen at all.
//
// SchedulingActive is false when the local scheduler is inactive — e.g.
// `runwisp station`, where the Station owns scheduling — so UIs hide next-run
// affordances rather than mislabel scheduled tasks as unscheduled. It is
// distinct from StationEnabled, which only reports that a station connection is
// configured.
type DaemonInfo struct {
	Version string `json:"version"`
	// Name mirrors [daemon] name: the display label shown in place of the
	// fingerprint. Empty when unset.
	Name              string    `json:"name"`
	Fingerprint       string    `json:"fingerprint"`
	Port              int       `json:"port"`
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
	// UpdateAvailable is true when the background update check found a newer
	// published release than this build. Re-derived per request from the live
	// checker; false when the check is disabled, offline, or up to date.
	UpdateAvailable bool `json:"updateAvailable"`
	// LatestVersion is the newest release the update check has seen (e.g.
	// "v0.3.0"), or empty before the first successful check, when the check is
	// disabled, or when already up to date. Always present so the shape is stable.
	LatestVersion string `json:"latestVersion"`
	// CheckUpdates mirrors [daemon] check_updates. The Web UI also gates its
	// concierge feedback prompt on it, so false keeps the dashboard silent too.
	CheckUpdates bool `json:"checkUpdates"`
	// StartedAt is when this daemon's HTTP server came up, the same instant the
	// formatted uptime in /api/system counts from.
	StartedAt time.Time `json:"startedAt"`
}

// InstanceInfo is the local-only identity of a running daemon, returned by
// GET /api/daemon/identity. It lets a second `runwisp` launching against an
// already-occupied port discover which daemon holds it — and where that
// daemon's datadir/config/socket live — so it can offer to connect or stop it.
// The endpoint is reachable only over the Unix socket or a loopback TCP peer,
// so these filesystem paths never reach the network.
type InstanceInfo struct {
	App         string `json:"app" doc:"Always \"runwisp\"; lets a caller confirm the port-holder is a RunWisp daemon."`
	Version     string `json:"version"`
	Fingerprint string `json:"fingerprint"`
	Pid         int    `json:"pid"`
	DataDir     string `json:"dataDir"`
	ConfigPath  string `json:"configPath"`
	// ConfigSource is "app" when an app supplies the config (`daemon --app`)
	// and ConfigPath only anchors its relative paths; "file" otherwise.
	ConfigSource string `json:"configSource" enum:"file,app"`
	SocketPath   string `json:"socketPath"`
}

// TaskComposeRef identifies the compose file and service backing a task.
// Used by the UI to render the "compose" provenance badge.
type TaskComposeRef struct {
	File        string `json:"file"`
	Service     string `json:"service,omitempty"`
	ProjectName string `json:"projectName"`
}

// CapInfo describes a daemon capability.
type CapInfo struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

// TaskRegistration is a one-to-one per-task record for metadata that has no
// natural home in the run log (first-seen timestamp, pause state).
type TaskRegistration struct {
	TaskName    string
	FirstSeenAt time.Time
	// PausedAt is set while an operator has the task's cron schedule paused.
	PausedAt *time.Time
	// ResumedAt is the last time a pause was lifted; missed-tick catch-up
	// anchors no earlier than this so a paused window never counts as missed.
	ResumedAt *time.Time
	// LastRunAt is the newest CreatedAt of any run the task had, kept even
	// after retention or an operator deletes that run, so catch-up never
	// anchors further back than the task actually ran.
	LastRunAt *time.Time
}
