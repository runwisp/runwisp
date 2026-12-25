// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/proxycidr"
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

// paramWire is one [tasks.*.params] entry. Exactly one of env/arg/option/flag
// names its kind and key.
type paramWire struct {
	Env    string `toml:"env,omitempty"`
	Arg    string `toml:"arg,omitempty"`
	Option string `toml:"option,omitempty"`
	Flag   string `toml:"flag,omitempty"`

	// expand:"-" because the expander can't write through an `any`, so ${VAR}
	// does not work in a param default.
	Default     any      `toml:"default,omitempty" expand:"-"`
	Required    bool     `toml:"required,omitempty"`
	Type        string   `toml:"type,omitempty"`
	Choices     []string `toml:"choices,omitempty"`
	AllowCustom bool     `toml:"allow_custom,omitempty"`
	Description string   `toml:"description,omitempty"`
}

// toTaskParams derives Kind and Key and canonicalises the default. The other
// rules live in validateTaskParams.
func toTaskParams(params []paramWire, taskName string) ([]model.TaskParam, error) {
	if len(params) == 0 {
		return nil, nil
	}
	out := make([]model.TaskParam, 0, len(params))
	for i, w := range params {
		kind, key, err := w.identity()
		if err != nil {
			return nil, fmt.Errorf("invalid params[%d] for task %q: %w", i, taskName, err)
		}
		def, err := canonicalizeParamDefault(w.Default)
		if err != nil {
			return nil, fmt.Errorf("invalid params[%d] (%s) for task %q: %w", i, key, taskName, err)
		}
		// Every consumer compares a flag default with exactly "true", so "1" or
		// "TRUE" would read as off.
		if kind == model.ParamFlag && def != nil {
			b, perr := strconv.ParseBool(*def)
			if perr != nil {
				return nil, fmt.Errorf("invalid params[%d] (%s) for task %q: flag default %q must be a boolean", i, key, taskName, *def)
			}
			canon := strconv.FormatBool(b)
			def = &canon
		}
		out = append(out, model.TaskParam{
			Kind:        kind,
			Key:         key,
			Type:        w.Type,
			Default:     def,
			Required:    w.Required,
			Choices:     w.Choices,
			AllowCustom: w.AllowCustom,
			Description: w.Description,
		})
	}
	return out, nil
}

// identity requires exactly one of env/arg/option/flag.
func (w *paramWire) identity() (model.ParamKind, string, error) {
	type identity struct {
		kind model.ParamKind
		key  string
	}
	candidates := []identity{
		{model.ParamEnv, w.Env},
		{model.ParamArg, w.Arg},
		{model.ParamOption, w.Option},
		{model.ParamFlag, w.Flag},
	}
	var set identity
	n := 0
	for _, c := range candidates {
		if c.key != "" {
			set = c
			n++
		}
	}
	if n != 1 {
		return "", "", fmt.Errorf("each param must set exactly one of env/arg/option/flag")
	}
	return set.kind, set.key, nil
}

// canonicalizeParamDefault returns nil when no default is declared.
func canonicalizeParamDefault(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	var s string
	switch t := v.(type) {
	case string:
		s = t
	case bool:
		s = strconv.FormatBool(t)
	case int64:
		s = strconv.FormatInt(t, 10)
	case float64:
		// 'f' rather than 'g', so the program gets plain digits and not "1e+21".
		s = strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return nil, fmt.Errorf("default must be a string, number, or bool")
	}
	return &s, nil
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

// applySDK rejects the keys that only shape a process RunWisp starts. It runs
// here because ApplyDefaults later fills in shell, which would hide whether the
// operator set it.
func (w *taskServiceWireCore) applySDK(task *model.Task, name, label string) error {
	if !w.SDK {
		return nil
	}
	for _, k := range []struct {
		key string
		set bool
	}{
		{"run", w.Run != ""},
		{"compose_file", w.ComposeFile != ""},
		{"shell", w.Shell != ""},
		{"umask", w.Umask != ""},
		{"user", w.User != ""},
		{"env_base", w.EnvBase != ""},
		{"working_dir", w.WorkingDir != ""},
		{"stop_signal", w.StopSignal != ""},
		{"max_memory", w.MaxMemory != ""},
		{"max_cpus", w.MaxCPUs != nil},
	} {
		if k.set {
			return fmt.Errorf("%s %q sets both sdk and %s; %s applies only to a process RunWisp starts", label, name, k.key, k.key)
		}
	}
	task.ExecutionDef = &model.SDKExecution{}
	return nil
}

// applyComposeBackend rejects the host-only keys (shell, umask); like
// applySDK it needs their raw values. compose_service without compose_file
// execs into the compose project RunWisp itself runs in, so it needs `run`.
func (w *taskServiceWireCore) applyComposeBackend(task *model.Task, name, label string) error {
	if w.ComposeFile == "" && w.ComposeService == "" {
		return nil
	}
	if w.Shell != "" {
		return fmt.Errorf("shell is not supported on compose-backed %s %q; it applies only to host shell runs", label, name)
	}
	if w.Umask != "" {
		return fmt.Errorf("umask is not supported on compose-backed %s %q; it applies only to host shell runs", label, name)
	}
	if w.User != "" {
		return fmt.Errorf("user is not supported on compose-backed %s %q; the container runtime owns the container's user", label, name)
	}
	if w.EnvBase != "" {
		return fmt.Errorf("env_base is not supported on compose-backed %s %q; a container never inherits the daemon's environment, so there is no base to choose", label, name)
	}
	svc := w.ComposeService
	if svc == "" {
		svc = name
	}
	mode, err := w.resolveComposeMode(name, label)
	if err != nil {
		return err
	}
	if w.ComposeFile == "" && mode != model.ComposeModeExec {
		return fmt.Errorf("%s %q sets compose_service without compose_file; that form runs `run` inside the running service, so set `run`, or set compose_file to start a fresh container", label, name)
	}
	command := ""
	if mode == model.ComposeModeExec {
		if w.MaxMemory != "" || w.MaxCPUs != nil {
			return fmt.Errorf("%s %q sets max_memory or max_cpus, but its command runs in a container that is already running and shares that container's limits; "+
				"set mem_limit and cpus on service %q in the compose file", label, name, svc)
		}
		command = w.Run
	}
	// No project name: compose resolves it as for a hand-typed `docker compose
	// -f`, so the unit lands in the stack the file describes. A name of our own
	// would isolate it from the stack's network and named volumes.
	task.ExecutionDef = &model.ComposeExecution{
		File:    w.ComposeFile,
		Service: svc,
		Mode:    mode,
		Command: command,
	}
	task.Compose = &model.TaskComposeRef{
		File:    w.ComposeFile,
		Service: svc,
	}
	return nil
}

// resolveComposeMode defaults to exec when there is a `run` command, else to a
// fresh container running the service's own command.
func (w *taskServiceWireCore) resolveComposeMode(name, label string) (string, error) {
	hasRun := strings.TrimSpace(w.Run) != ""

	switch w.ComposeMode {
	case "":
		if hasRun {
			return model.ComposeModeExec, nil
		}
		return model.ComposeModeRun, nil
	case model.ComposeModeExec:
		if !hasRun {
			return "", fmt.Errorf(
				"%s %q sets compose_mode = %q but no `run` command; exec needs a command to run inside the container",
				label, name, model.ComposeModeExec)
		}
		return model.ComposeModeExec, nil
	case model.ComposeModeRun:
		return model.ComposeModeRun, nil
	default:
		return "", fmt.Errorf(
			"%s %q has invalid compose_mode %q; valid values are %q and %q",
			label, name, w.ComposeMode, model.ComposeModeExec, model.ComposeModeRun)
	}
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

type defaultsWire struct {
	Timeout      string `toml:"timeout,omitempty"`
	Jitter       string `toml:"jitter,omitempty"`
	WarnAfter    string `toml:"warn_after,omitempty"`
	Shell        string `toml:"shell,omitempty"`
	StopSignal   string `toml:"stop_signal,omitempty"`
	LogMaxSize   string `toml:"log_max_size,omitempty"`
	LogOnFull    string `toml:"log_on_full,omitempty"`
	KeepRuns     *int   `toml:"keep_runs,omitempty"`
	KeepSkips    *int   `toml:"keep_skips,omitempty"`
	KeepFor      string `toml:"keep_for,omitempty"`
	HealthyAfter string `toml:"healthy_after,omitempty"`
	// Nil when omitted, as in serviceSupervisionWire.
	RestartAttempts *int   `toml:"restart_attempts,omitempty"`
	RestartDelay    string `toml:"restart_delay,omitempty"`
	RestartBackoff  string `toml:"restart_backoff,omitempty"`

	CatchUp      *int   `toml:"catch_up,omitempty"`
	GracefulStop string `toml:"graceful_stop,omitempty"`

	limitsWire

	Failures []string `toml:"failures,omitempty"`

	Env         map[string]string `toml:"env,omitempty"`
	EnvFile     string            `toml:"env_file,omitempty"`
	Secrets     map[string]string `toml:"secrets,omitempty"`
	SecretsFile string            `toml:"secrets_file,omitempty"`
}

func (w *defaultsWire) toDefaults() (Defaults, error) {
	var err error
	timeout := parseField(&err, "defaults.timeout", parseDuration, w.Timeout)
	jitter := parseField(&err, "defaults.jitter", parseDuration, w.Jitter)
	warnAfter := parseField(&err, "defaults.warn_after", parseDuration, w.WarnAfter)
	keepFor := parseField(&err, "defaults.keep_for", parseKeepFor, w.KeepFor)
	keepRuns := parseField(&err, "defaults.keep_runs", parseKeepRuns, w.KeepRuns)
	keepSkips := parseField(&err, "defaults.keep_skips", parseKeepRuns, w.KeepSkips)
	logMaxSize := parseField(&err, "defaults.log_max_size", parseLogMaxSize, w.LogMaxSize)
	healthyAfter := parseField(&err, "defaults.healthy_after", parseDurationPtr, w.HealthyAfter)
	restartDelay := parseField(&err, "defaults.restart_delay", parseDurationPtr, w.RestartDelay)
	gracefulStop := parseField(&err, "defaults.graceful_stop", parseDurationPtr, w.GracefulStop)
	maxMemory := parseField(&err, "defaults.max_memory", parseMaxMemory, w.MaxMemory)
	maxCPUs := parseField(&err, "defaults.max_cpus", parseMaxCPUs, w.MaxCPUs)
	if err != nil {
		return Defaults{}, err
	}
	// Always resolved, so tasks without `failures` have something to inherit.
	failures := model.DefaultFailures()
	if w.Failures != nil {
		spec, perr := model.ParseFailures(w.Failures)
		if perr != nil {
			return Defaults{}, fmt.Errorf("invalid defaults.%w", perr)
		}
		failures = spec.Resolve(failures)
	}
	return Defaults{
		Timeout:         timeout,
		Jitter:          jitter,
		WarnAfter:       warnAfter,
		Shell:           w.Shell,
		StopSignal:      w.StopSignal,
		LogMaxSize:      logMaxSize,
		LogOnFull:       w.LogOnFull,
		KeepRuns:        keepRuns,
		KeepSkips:       keepSkips,
		KeepFor:         keepFor,
		HealthyAfter:    healthyAfter,
		RestartAttempts: w.RestartAttempts,
		RestartDelay:    restartDelay,
		RestartBackoff:  model.BackoffCurve(w.RestartBackoff),
		CatchUp:         w.CatchUp,
		GracefulStop:    gracefulStop,
		MaxMemory:       maxMemory,
		MaxCPUs:         maxCPUs,
		Failures:        failures,
		Env:             w.Env,
		EnvFile:         w.EnvFile,
		Secrets:         w.Secrets,
		SecretsFile:     w.SecretsFile,
	}, nil
}

type storageWire struct {
	MaxSize      string `toml:"max_size,omitempty"`
	MinFreeSpace string `toml:"min_free_space,omitempty"`
}

func (w *storageWire) toStorage() (Storage, error) {
	maxSize, err := parseScopedByteSize("storage.max_size", w.MaxSize)
	if err != nil {
		return Storage{}, err
	}
	minFree, err := parseScopedByteSize("storage.min_free_space", w.MinFreeSpace)
	if err != nil {
		return Storage{}, err
	}
	return Storage{
		MaxSize:      maxSize,
		MinFreeSpace: minFree,
	}, nil
}

// daemonWire is the [daemon] table.
//
// Include and IncludeCron are deliberately absent from the Daemon model:
// runtime.CheckNonReloadable compares Daemon structs, so a field there would make adding
// a crontab require a restart.
type daemonWire struct {
	Name            string `toml:"name,omitempty"`
	ShutdownTimeout string `toml:"shutdown_timeout,omitempty"`
	ExternalURL     string `toml:"external_url,omitempty"`
	// Nil (omitted) means true.
	CheckUpdates *bool  `toml:"check_updates,omitempty"`
	HeartbeatURL string `toml:"heartbeat_url,omitempty"`
	LogOutput    bool   `toml:"log_output,omitempty"`
	// Nil (omitted) means implied by metrics_listen.
	MetricsEnabled  *bool    `toml:"metrics_enabled,omitempty"`
	MetricsListen   string   `toml:"metrics_listen,omitempty"`
	TLS             string   `toml:"tls,omitempty"`
	TLSCert         string   `toml:"tls_cert,omitempty"`
	TLSKey          string   `toml:"tls_key,omitempty"`
	TrustedProxies  []string `toml:"trusted_proxies,omitempty"`
	APITokens       []string `toml:"api_tokens,omitempty"`
	ViewerAPITokens []string `toml:"viewer_api_tokens,omitempty"`
	Include         []string `toml:"include,omitempty"`
	IncludeCron     []string `toml:"include_cron,omitempty"`
	// Nil when omitted, so an explicit 0 can be rejected.
	MaxAgents *int   `toml:"max_agents,omitempty"`
	Timezone  string `toml:"timezone,omitempty"`
}

func (w *daemonWire) toDaemon() (Daemon, error) {
	shutdown, err := parseDuration(w.ShutdownTimeout)
	if err != nil {
		return Daemon{}, fmt.Errorf("invalid daemon.shutdown_timeout: %w", err)
	}
	externalURL, err := parseExternalURL(w.ExternalURL)
	if err != nil {
		return Daemon{}, err
	}
	heartbeatURL, err := parseHTTPURL("daemon.heartbeat_url", w.HeartbeatURL)
	if err != nil {
		return Daemon{}, err
	}
	metricsListen, err := parseMetricsListen(w.MetricsListen)
	if err != nil {
		return Daemon{}, err
	}
	// metrics_listen implies metrics are enabled, so an explicit false next to
	// it is a contradiction rather than a silent winner.
	if w.MetricsEnabled != nil && !*w.MetricsEnabled && metricsListen != "" {
		return Daemon{}, fmt.Errorf("invalid [daemon]: metrics_enabled = false cannot be combined with metrics_listen; remove metrics_listen, or drop metrics_enabled to let it stay implied")
	}
	tlsMode, err := parseTLSMode(w.TLS)
	if err != nil {
		return Daemon{}, err
	}
	trustedProxies, err := parseTrustedProxies(w.TrustedProxies)
	if err != nil {
		return Daemon{}, fmt.Errorf("invalid daemon.trusted_proxies: %w", err)
	}
	if err := validateAPITokens(w.APITokens, w.ViewerAPITokens); err != nil {
		return Daemon{}, err
	}
	if w.MaxAgents != nil && *w.MaxAgents < 1 {
		return Daemon{}, fmt.Errorf("invalid daemon.max_agents: %d (must be at least 1)", *w.MaxAgents)
	}
	return Daemon{
		Name:            strings.TrimSpace(w.Name),
		ShutdownTimeout: shutdown,
		ExternalURL:     externalURL,
		CheckUpdates:    model.OrDefault(w.CheckUpdates, true),
		MaxAgents:       model.OrDefault(w.MaxAgents, 0),
		HeartbeatURL:    heartbeatURL,
		LogOutput:       w.LogOutput,
		MetricsEnabled:  model.OrDefault(w.MetricsEnabled, metricsListen != ""),
		MetricsListen:   metricsListen,
		TLS:             tlsMode,
		TLSCert:         strings.TrimSpace(w.TLSCert),
		TLSKey:          strings.TrimSpace(w.TLSKey),
		TrustedProxies:  trustedProxies,
		APITokens:       w.APITokens,
		ViewerAPITokens: w.ViewerAPITokens,
	}, nil
}

// parseTrustedProxies returns the normalised CIDRs, dropping blanks. Catch-all
// ranges are rejected here so `runwisp validate` finds them.
func parseTrustedProxies(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(entries))
	for _, raw := range entries {
		cidr, err := proxycidr.Normalize(raw)
		if err != nil {
			return nil, err
		}
		if cidr != "" {
			out = append(out, cidr)
		}
	}
	return out, nil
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
