// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// tomlConfig is the config as decoded from TOML.
//
// Compose is free-form because a [compose.<alias>] block mixes scalar keys with
// per-service sub-tables; parseComposeBlock splits them.
type tomlConfig struct {
	Daemon   daemonWire                `toml:"daemon,omitempty"`
	Storage  storageWire               `toml:"storage,omitempty"`
	Defaults defaultsWire              `toml:"defaults,omitempty"`
	Tasks    map[string]*taskWire      `toml:"tasks,omitempty"`
	Services map[string]*serviceWire   `toml:"services,omitempty"`
	Compose  map[string]map[string]any `toml:"compose,omitempty"`
	Notify   notifyWire                `toml:"notify,omitempty"`

	Notifiers map[string]*NotifierSpec `toml:"notifiers,omitempty"`
	Routes    []routeWire              `toml:"route,omitempty"`
}

// unitOverrideWire holds the keys accepted on [tasks.*], [services.*] and
// per-service compose overrides. The shared wire structs are embedded, so
// go-toml decodes their fields as if declared on the outer struct.
type unitOverrideWire struct {
	Group       string `toml:"group,omitempty"`
	Description string `toml:"description,omitempty"`

	// ManualTrigger gates manual runs of a task, and manual stop, restart and
	// start of a service.
	ManualTrigger *bool `toml:"manual_trigger,omitempty"`

	Timeout      string `toml:"timeout,omitempty"`
	GracefulStop string `toml:"graceful_stop,omitempty"`
	StopSignal   string `toml:"stop_signal,omitempty"`

	LogMaxSize string `toml:"log_max_size,omitempty"`
	LogOnFull  string `toml:"log_on_full,omitempty"`

	KeepRuns  *int   `toml:"keep_runs,omitempty"`
	KeepSkips *int   `toml:"keep_skips,omitempty"`
	KeepFor   string `toml:"keep_for,omitempty"`

	envWire

	// Notify lists the notifiers for this unit's alerts (see alertRoutes), each
	// optionally with a target override ("slack:#ops").
	Notify []string `toml:"notify,omitempty"`
}

// envWire holds the keys every unit and probe accepts.
type envWire struct {
	Env         map[string]string `toml:"env,omitempty"`
	EnvFile     string            `toml:"env_file,omitempty"`
	Secrets     map[string]string `toml:"secrets,omitempty"`
	SecretsFile string            `toml:"secrets_file,omitempty"`
}

type processWire struct {
	WorkingDir string `toml:"working_dir,omitempty"`
	Shell      string `toml:"shell,omitempty"`
	Umask      string `toml:"umask,omitempty"`
	EnvBase    string `toml:"env_base,omitempty"`
	User       string `toml:"user,omitempty"`

	// expand:"-" because the shell expands ${VAR} at run time, with secrets in
	// its env.
	Run string `toml:"run,omitempty" expand:"-"`

	// ComposeFile / ComposeService select the compose backend. ComposeMode
	// "exec" runs Run in the service's running container, "run" starts a fresh
	// one. See resolveComposeMode for empty.
	ComposeFile    string `toml:"compose_file,omitempty"`
	ComposeService string `toml:"compose_service,omitempty"`
	ComposeMode    string `toml:"compose_mode,omitempty"`
}

type limitsWire struct {
	MaxMemory string   `toml:"max_memory,omitempty"`
	MaxCPUs   *float64 `toml:"max_cpus,omitempty"`
}

// taskServiceWireCore holds the keys shared by [tasks.*] and [services.*] but
// not by compose overrides, whose backend is fixed by the parent block.
type taskServiceWireCore struct {
	unitOverrideWire

	processWire

	// Not in processWire, whose keys a health check takes too.
	limitsWire

	// SDK runs the unit in the connected app instead of as a process.
	SDK bool `toml:"sdk,omitempty"`

	// Failures is nil when unset (inherit); an empty list means nothing is a
	// failure.
	Failures []string `toml:"failures,omitempty"`

	// HookTokens is not accepted in [defaults] or compose overrides, where one
	// shared token would defeat per-unit scoping.
	HookTokens []hookTokenWire `toml:"hook_tokens,omitempty"`
}

// hookTokenWire is one hook_tokens entry: a bare string (the token, granting
// every action) or a { token, allow } table. go-toml hands the string form to
// UnmarshalText.
type hookTokenWire struct {
	Token string   `toml:"token"`
	Allow []string `toml:"allow,omitempty"`
}

func (h *hookTokenWire) UnmarshalText(text []byte) error {
	h.Token = string(text)
	return nil
}

// toHookTokens keeps Allow nil (every action) when allow is omitted.
// validateTaskHookTokens checks the values later.
func toHookTokens(ws []hookTokenWire) []model.HookToken {
	if ws == nil {
		return nil
	}
	out := make([]model.HookToken, len(ws))
	for i, w := range ws {
		out[i].Token = w.Token
		if w.Allow != nil {
			out[i].Allow = make([]model.HookAction, len(w.Allow))
			for j, a := range w.Allow {
				out[i].Allow[j] = model.HookAction(a)
			}
		}
	}
	return out
}

// serviceSupervisionWire holds the supervision keys shared by [services.*] and
// compose overrides.
type serviceSupervisionWire struct {
	// Restart defaults to "always".
	Restart        model.RestartPolicy `toml:"restart,omitempty"`
	RestartDelay   string              `toml:"restart_delay,omitempty"`
	RestartBackoff model.BackoffCurve  `toml:"restart_backoff,omitempty"`
	HealthyAfter   string              `toml:"healthy_after,omitempty"`

	// Nil when omitted; an explicit 0 gives up on the first failure.
	RestartAttempts *int `toml:"restart_attempts,omitempty"`

	Priority int `toml:"priority,omitempty"`
	// Nil (omitted) means true.
	Autostart *bool `toml:"autostart,omitempty"`
}

// toTaskCore parses the shared wire fields into a model.Task. label ("task" or
// "service") is for error messages.
func (w *taskServiceWireCore) toTaskCore(name, label string, kind model.TaskKind) (model.Task, error) {
	forUnit := fmt.Sprintf(" for %s %q", label, name)
	var err error
	timeout := parseField(&err, "timeout"+forUnit, parseDurationPtr, w.Timeout)
	gracefulStop := parseField(&err, "graceful_stop"+forUnit, parseDurationPtr, w.GracefulStop)
	keepFor := parseField(&err, "keep_for"+forUnit, parseKeepFor, w.KeepFor)
	keepRuns := parseField(&err, "keep_runs"+forUnit, parseKeepRuns, w.KeepRuns)
	keepSkips := parseField(&err, "keep_skips"+forUnit, parseKeepRuns, w.KeepSkips)
	logMaxSize := parseField(&err, "log_max_size"+forUnit, parseLogMaxSize, w.LogMaxSize)
	umask := parseField(&err, "umask"+forUnit, parseUmask, w.Umask)
	envBase := parseField(&err, "env_base"+forUnit, parseEnvBase, w.EnvBase)
	maxMemory := parseField(&err, "max_memory"+forUnit, parseMaxMemory, w.MaxMemory)
	maxCPUs := parseField(&err, "max_cpus"+forUnit, parseMaxCPUs, w.MaxCPUs)
	if err != nil {
		return model.Task{}, err
	}
	// Resolved in ApplyDefaults, because a delta needs the [defaults] base.
	var failureSpec *model.FailureSpec
	if w.Failures != nil {
		failureSpec, err = model.ParseFailures(w.Failures)
		if err != nil {
			return model.Task{}, fmt.Errorf("invalid %s %q: %w", label, name, err)
		}
	}
	task := model.Task{
		Name:          name,
		Kind:          kind,
		Group:         w.Group,
		Description:   w.Description,
		ManualTrigger: model.OrDefault(w.ManualTrigger, true),
		Timeout:       timeout,
		GracefulStop:  gracefulStop,
		StopSignal:    w.StopSignal,
		LogMaxSize:    logMaxSize,
		LogOnFull:     w.LogOnFull,
		KeepRuns:      keepRuns,
		KeepSkips:     keepSkips,
		KeepFor:       keepFor,
		WorkingDir:    w.WorkingDir,
		Shell:         w.Shell,
		Umask:         umask,
		EnvBase:       envBase,
		RunUser:       w.User,
		MaxMemory:     maxMemory,
		MaxCPUs:       maxCPUs,
		FailureSpec:   failureSpec,
		Run:           w.Run,
		Env:           w.Env,
		EnvFile:       w.EnvFile,
		Secrets:       w.Secrets,
		SecretsFile:   w.SecretsFile,
		HookTokens:    toHookTokens(w.HookTokens),
	}
	if err := w.applyComposeBackend(&task, name, label); err != nil {
		return model.Task{}, err
	}
	if err := w.applySDK(&task, name, label); err != nil {
		return model.Task{}, err
	}
	return task, nil
}

type taskWire struct {
	taskServiceWireCore

	// OnOverlap is task-only: a service never runs a second overlapping
	// instance.
	OnOverlap model.ConcurrencyPolicy `toml:"on_overlap,omitempty"`

	Params []paramWire `toml:"params,omitempty"`

	Cron     string `toml:"cron,omitempty"`
	Timezone string `toml:"timezone,omitempty"`
	Jitter   string `toml:"jitter,omitempty"`
	// WarnAfter is task-only: a service has no end to run long past.
	WarnAfter string `toml:"warn_after,omitempty"`
	// Nil when omitted; an explicit 0 skips missed ticks.
	CatchUp *int `toml:"catch_up,omitempty"`
	// RunOnStart is a boolean or a mode string, see parseRunOnStart. The
	// expander can't write through an `any`, hence expand:"-".
	RunOnStart any `toml:"run_on_start,omitempty" expand:"-"`
	// Nil (omitted) means true.
	Autostart *bool `toml:"autostart,omitempty"`

	MaxConcurrent int  `toml:"max_concurrent,omitempty"`
	MaxQueued     *int `toml:"max_queued,omitempty"`

	RetryAttempts int                `toml:"retry_attempts,omitempty"`
	RetryDelay    string             `toml:"retry_delay,omitempty"`
	RetryBackoff  model.BackoffCurve `toml:"retry_backoff,omitempty"`

	// The agent keys start an AI agent CLI after the command, or instead of
	// one.
	Agent string `toml:"agent,omitempty"`
	// Prompt keeps ${NAME} for the task's own env params (expandPrompt).
	Prompt           string `toml:"prompt,omitempty" expand:"-"`
	AgentWhen        string `toml:"agent_when,omitempty"`
	AgentPermissions string `toml:"agent_permissions,omitempty"`
	AgentModel       string `toml:"agent_model,omitempty"`
	AgentEffort      string `toml:"agent_effort,omitempty"`
}

func (w *taskWire) toTask(name string) (model.Task, error) {
	task, err := w.toTaskCore(name, "task", model.KindTask)
	if err != nil {
		return model.Task{}, err
	}
	forTask := fmt.Sprintf(" for task %q", name)
	retryDelay := parseField(&err, "retry_delay"+forTask, parseDurationPtr, w.RetryDelay)
	jitter := parseField(&err, "jitter"+forTask, parseDurationPtr, w.Jitter)
	warnAfter := parseField(&err, "warn_after"+forTask, parseDurationPtr, w.WarnAfter)
	if err != nil {
		return model.Task{}, err
	}
	params, err := toTaskParams(w.Params, name)
	if err != nil {
		return model.Task{}, err
	}
	runOnStart, err := parseRunOnStart(w.RunOnStart)
	if err != nil {
		return model.Task{}, fmt.Errorf("task %q has invalid run_on_start: %w", name, err)
	}
	task.OnOverlap = w.OnOverlap
	task.Parameters = params
	task.Cron = w.Cron
	task.Timezone = w.Timezone
	task.Jitter = jitter
	task.WarnAfter = warnAfter
	task.CatchUp = w.CatchUp
	task.RunOnStart = runOnStart != ""
	task.RunOnStartMode = runOnStart
	task.Autostart = w.Autostart == nil || *w.Autostart
	if err := checkTaskAutostart(&task); err != nil {
		return model.Task{}, err
	}
	task.MaxConcurrent = w.MaxConcurrent
	task.MaxQueued = w.MaxQueued
	task.RetryAttempts = w.RetryAttempts
	task.RetryDelay = retryDelay
	task.RetryBackoff = w.RetryBackoff
	if err := w.applyAgent(&task); err != nil {
		return model.Task{}, err
	}
	return task, nil
}

// checkTaskAutostart rejects autostart = false where a paused schedule can't
// exist, could never be resumed, or is undercut by a run at every start. It runs
// at decode time, where false is known to come from the operator rather than
// from a zero-valued Task.
func checkTaskAutostart(task *model.Task) error {
	if task.Autostart {
		return nil
	}
	switch {
	case task.Cron == "":
		return fmt.Errorf("task %q sets autostart = false but has no cron; autostart = false only pauses a cron schedule", task.Name)
	case !task.ManualTrigger:
		return fmt.Errorf("task %q sets autostart = false with manual_trigger = false; its paused schedule could never be resumed", task.Name)
	case task.RunOnStart:
		return fmt.Errorf("task %q sets autostart = false with run_on_start; a task that starts paused should not run at start, remove one of them", task.Name)
	}
	return nil
}

// parseRunOnStart: true is shorthand for "daemon"; false and absent mean off.
func parseRunOnStart(v any) (model.RunOnStartMode, error) {
	switch v := v.(type) {
	case nil:
		return "", nil
	case bool:
		if v {
			return model.RunOnStartDaemon, nil
		}
		return "", nil
	case string:
		if m := model.RunOnStartMode(v); m == model.RunOnStartDaemon || m == model.RunOnStartBoot {
			return m, nil
		}
		return "", fmt.Errorf("got %q; %s", v, runOnStartValid)
	}
	return "", fmt.Errorf("got %v; %s", v, runOnStartValid)
}

const runOnStartValid = `valid values are true, false, "daemon", and "boot"`

type serviceWire struct {
	taskServiceWireCore
	serviceSupervisionWire

	Instances int `toml:"instances,omitempty"`

	// DependsOn names services that must become healthy before this one starts
	// at boot.
	DependsOn []string `toml:"depends_on,omitempty"`

	HealthCheck *healthCheckWire `toml:"health_check,omitempty"`
}

// healthCheckWire declares exactly the [tasks.*] keys a probe accepts, so strict
// decoding rejects the others.
type healthCheckWire struct {
	processWire
	envWire

	Cron     string   `toml:"cron,omitempty"`
	Timezone string   `toml:"timezone,omitempty"`
	Timeout  string   `toml:"timeout,omitempty"`
	Failures []string `toml:"failures,omitempty"`

	// Nil when omitted, which resolves to DefaultHealthCheckRetryAttempts; an
	// explicit 0 means unhealthy on the first failed check.
	RetryAttempts *int               `toml:"retry_attempts,omitempty"`
	RetryDelay    string             `toml:"retry_delay,omitempty"`
	RetryBackoff  model.BackoffCurve `toml:"retry_backoff,omitempty"`
}

// healthCheckTask builds the probe through the same toTask as every [tasks.*]
// entry. A host probe inherits the service's exec keys it leaves unset, so it
// runs where and as the service does. A compose probe inherits nothing.
func (w *serviceWire) healthCheckTask(name string) (*model.Task, error) {
	hc := w.HealthCheck
	if hc == nil {
		return nil, nil
	}
	// `run` mode would check a fresh container instead of the service's own.
	if hc.ComposeMode == model.ComposeModeRun {
		return nil, fmt.Errorf("health_check for service %q: compose_mode = %q is not supported; a probe execs into a running container (compose_mode = %q)",
			name, model.ComposeModeRun, model.ComposeModeExec)
	}
	core := taskServiceWireCore{
		unitOverrideWire: unitOverrideWire{Timeout: hc.Timeout, envWire: hc.envWire},
		processWire:      hc.processWire,
		Failures:         hc.Failures,
	}
	if hc.ComposeFile == "" {
		core.WorkingDir = cmp.Or(hc.WorkingDir, w.WorkingDir)
		core.Shell = cmp.Or(hc.Shell, w.Shell)
		core.Umask = cmp.Or(hc.Umask, w.Umask)
		core.EnvBase = cmp.Or(hc.EnvBase, w.EnvBase)
		core.User = cmp.Or(hc.User, w.User)
	}
	probe, err := (&taskWire{
		taskServiceWireCore: core,
		Cron:                hc.Cron,
		Timezone:            hc.Timezone,
		RetryAttempts:       model.OrDefault(hc.RetryAttempts, DefaultHealthCheckRetryAttempts),
		RetryDelay:          hc.RetryDelay,
		RetryBackoff:        hc.RetryBackoff,
	}).toTask(name + healthCheckSuffix)
	if err != nil {
		return nil, err
	}
	return &probe, nil
}

func (w *serviceWire) toTask(name string) (model.Task, error) {
	task, err := w.toTaskCore(name, "service", model.KindService)
	if err != nil {
		return model.Task{}, err
	}
	forService := fmt.Sprintf(" for service %q", name)
	restartDelay := parseField(&err, "restart_delay"+forService, parseDurationPtr, w.RestartDelay)
	healthyAfter := parseField(&err, "healthy_after"+forService, parseDurationPtr, w.HealthyAfter)
	if err != nil {
		return model.Task{}, err
	}
	healthCheck, err := w.healthCheckTask(name)
	if err != nil {
		return model.Task{}, err
	}
	task.Restart = cmp.Or(w.Restart, model.RestartAlways)
	task.Instances = w.Instances
	task.RestartDelay = restartDelay
	task.RestartBackoff = w.RestartBackoff
	task.HealthyAfter = healthyAfter
	task.RestartAttempts = w.RestartAttempts
	task.Priority = w.Priority
	task.Autostart = w.Autostart == nil || *w.Autostart
	task.DependsOn = w.DependsOn
	task.HealthCheck = healthCheck
	return task, nil
}

// notifyWire's GlobalNotifiers is a pointer because an omitted key means
// ["inapp"], while an explicit [] turns the global channels off.
type notifyWire struct {
	RetryBudget       string    `toml:"retry_budget,omitempty"`
	GlobalNotifiers   *[]string `toml:"global_notifiers,omitempty"`
	KeepNotifications int       `toml:"keep_notifications,omitempty"`
	KeepFor           string    `toml:"keep_for,omitempty"`
	CoalesceWindow    string    `toml:"coalesce_window,omitempty"`
	CoalesceLimit     int       `toml:"coalesce_limit,omitempty"`
}

type routeWire struct {
	Match     routeMatchWire `toml:"match"`
	Notifiers []string       `toml:"notifiers"`
}

type routeMatchWire struct {
	Kinds   []string `toml:"kinds,omitempty"`
	Failure bool     `toml:"failure,omitempty"`
	Task    string   `toml:"task,omitempty"`
}
