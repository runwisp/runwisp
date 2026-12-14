// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// resolveDispatchTask resolves a dispatch to a runnable task name: one of this
// daemon's TOML-defined tasks for a config execution, otherwise an ephemeral
// task synthesized from the inline definition. For a TOML task it also returns
// the run's overlay of the control plane's overrides (configOverlay).
func (h *InboundHandler) resolveDispatchTask(dispatch protocol.ExecutionDispatch) (string, func(*model.Task), error) {
	execDef, err := h.parseAvailableDef(dispatch.Spec)
	if err != nil {
		return "", nil, err
	}

	if cfg, ok := execDef.(*model.ConfigExecution); ok {
		// Config type means "resolve from this daemon's local tasks", whose
		// params are the TOML's: a dispatch can't declare its own.
		if len(dispatch.Params) > 0 {
			return "", nil, newError(protocol.ErrorCodeInvalid, "a config execution takes its params from runwisp.toml; params must be empty")
		}
		task, exists := h.taskManager.GetTask(cfg.TaskName)
		if !exists {
			return "", nil, newError(protocol.ErrorCodeNotFound, "config task '%s' not found", cfg.TaskName)
		}
		// [services.*] is never dispatched: naming a service here would reserve
		// it an extra instance outside its restart policy, bypassing the
		// RUNWISP_ALLOW=station-dispatch gate meant for that.
		// manual_trigger = false is not checked: in station mode the station
		// runs every schedule, retry and chained run through this dispatch, and
		// it is the one that refuses a run started by hand (it gets the flag
		// in tasks:sync as manualTrigger).
		if task.Kind.IsService() {
			return "", nil, newError(protocol.ErrorCodeForbidden, "config task '%s' is a service and cannot be triggered by the station", cfg.TaskName)
		}
		overlay, err := h.configOverlay(task, dispatch)
		if err != nil {
			return "", nil, err
		}
		return cfg.TaskName, overlay, nil
	}

	task, err := buildDynamicStationTask(dispatch, execDef)
	if err != nil {
		return "", nil, err
	}
	// stationTaskName only prefixes "station-"; the rest of the name is
	// peer-supplied, so an inline dispatch can land on a locally-defined task
	// named station-*. Upserting over it would let the peer replace a disk-defined
	// task's execution (and have the ephemeral reaper delete it afterwards),
	// violating "run= comes from disk only". resolveServiceTarget guards the
	// service path the same way.
	if existing, ok := h.taskManager.GetTask(task.Name); ok && !existing.Ephemeral {
		return "", nil, newError(protocol.ErrorCodeConflict, "task %q is defined locally; an inline station execution cannot overwrite it", task.Name)
	}
	h.taskManager.UpsertTask(task)
	return task.Name, nil, nil
}

// configOverlay applies the station's overrides of a TOML task to one run: the
// run options (failures, env, graceful stop, log cap) and the timeout, which
// the dispatch always carries (0 = none). The task's own definition is
// untouched, so the TOML's schedules and local triggers keep running it as
// written. The station sends back what the sync told it unless it overrode a
// value; env goes through the same RUNWISP_ALLOW=station-dispatch gate as a
// service's only when it differs from the TOML's, so that echo never trips
// it, and secrets always do. An invalid list rejects the dispatch here, before a run exists.
func (h *InboundHandler) configOverlay(task *model.Task, dispatch protocol.ExecutionDispatch) (func(*model.Task), error) {
	cfg, timeout := dispatch.Options, millisToDuration(dispatch.TimeoutMs)
	if err := h.checkOverrideAllowed(task, cfg); err != nil {
		return nil, err
	}
	probe := *task
	if err := applyRunOptions(&probe, cfg); err != nil {
		return nil, err
	}
	return func(t *model.Task) {
		_ = applyRunOptions(t, cfg) // validated on the probe above
		if timeout != nil {         // absent keeps the task's own
			t.Timeout = timeout
		}
	}, nil
}

// parseAvailableDef parses a station-supplied execution spec and rejects
// types this daemon doesn't know (unsupported) or won't run for the station
// (forbidden by local policy, or unavailable).
func (h *InboundHandler) parseAvailableDef(spec json.RawMessage) (model.ExecutionDef, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(spec, &head); err != nil {
		return nil, newError(protocol.ErrorCodeInvalid, "spec must be an object with a type: %v", err)
	}
	if _, known := featureForExecType(head.Type); !known {
		return nil, newError(protocol.ErrorCodeUnsupported, "execution type %q is not supported by this daemon", head.Type)
	}
	execDef, err := parseSpec(spec)
	if _, ok := errors.AsType[*StationError](err); ok {
		return nil, err
	}
	if err != nil {
		return nil, newError(protocol.ErrorCodeInvalid, "invalid spec: %v", err)
	}
	if err := checkSpecEnums(execDef); err != nil {
		return nil, err
	}
	if err := h.checkAvailable(execDef.ExecType(), fmt.Sprintf("execution type %q", execDef.ExecType())); err != nil {
		return nil, err
	}
	return execDef, nil
}

// checkAvailable refuses an execution type this daemon can't run for the
// station: forbidden when local policy (RUNWISP_ALLOW) keeps it off,
// unsupported when the host lacks its backend (no Docker, no local tasks),
// matching the feature's state in hello. what names it in the message.
func (h *InboundHandler) checkAvailable(execType, what string) error {
	status := h.liveAvailability().ForType(execType)
	if status.Available {
		return nil
	}
	code := protocol.ErrorCodeUnsupported
	if status.Policy {
		code = protocol.ErrorCodeForbidden
	}
	return newError(code, "%s not available: %s", what, status.Reason)
}

func buildDynamicStationTask(dispatch protocol.ExecutionDispatch, execDef model.ExecutionDef) (*model.Task, error) {
	taskName, err := stationTaskName(dispatch.TaskID)
	if err != nil {
		return nil, err
	}

	task := &model.Task{
		Name:         taskName,
		ExecutionDef: execDef,
		// The station already enforced the task's and the runner's concurrency
		// limits before it dispatched, so the daemon must not add a second
		// limit of its own: a cap of 1 here queued every overlapping dispatch
		// locally while the station's deadline for it kept counting.
		MaxConcurrent: config.MaxConcurrentCap,
		OnOverlap:     model.PolicyQueue,
		// MaxQueued is left unset: MaxQueuedValue bounds the queue at the same
		// default a TOML queue task gets.
		// One-shot station dispatch: the run manager reaps this task (and its
		// queue-drain goroutine) once the run retires, so a long-running daemon
		// doesn't leak state per distinct dispatched name.
		Ephemeral: true,
	}

	if ms := dispatch.TimeoutMs; ms != nil && *ms > 0 {
		task.Timeout = millisToDuration(ms)
	}

	if err := applyRunOptions(task, dispatch.Options); err != nil {
		return nil, err
	}
	config.ApplyUnitDefaults(task, config.Defaults{})

	params, err := dispatchParams(dispatch.Params)
	if err != nil {
		return nil, err
	}
	task.Parameters = params
	return task, nil
}

// dispatchParams converts an inline dispatch's declared params, in declaration
// order, into the run's task params. An env param's key lands in the run's
// environment, so it is checked like any station input key. An unknown kind or
// type is refused as unsupported; a missing or repeated key, or a missing kind
// or type, as invalid.
func dispatchParams(params []protocol.TaskParam) ([]model.TaskParam, error) {
	if len(params) == 0 {
		return nil, nil
	}
	out := make([]model.TaskParam, 0, len(params))
	seen := make(map[string]struct{}, len(params))
	for _, p := range params {
		if p.Key == "" {
			return nil, newError(protocol.ErrorCodeInvalid, "a param's key is required")
		}
		if _, dup := seen[p.Key]; dup {
			return nil, newError(protocol.ErrorCodeInvalid, "param %q is declared twice", p.Key)
		}
		seen[p.Key] = struct{}{}
		kind, err := paramKind(p.Kind)
		if err != nil {
			return nil, err
		}
		if kind == model.ParamEnv {
			if err := checkStationEnvKey("input", p.Key); err != nil {
				return nil, err
			}
		}
		typ, err := paramType(p.Type)
		if err != nil {
			return nil, err
		}
		out = append(out, model.TaskParam{
			Kind:        kind,
			Key:         p.Key,
			Type:        typ,
			Default:     p.Default,
			Required:    p.Required,
			Choices:     p.Choices,
			AllowCustom: p.AllowCustom,
			Description: p.Description,
		})
	}
	return out, nil
}

// paramKind maps a wire param kind to the model's. A missing kind is invalid;
// one this daemon doesn't know is unsupported.
func paramKind(k protocol.ParamKind) (model.ParamKind, error) {
	switch k {
	case protocol.ParamKindEnv:
		return model.ParamEnv, nil
	case protocol.ParamKindArg:
		return model.ParamArg, nil
	case protocol.ParamKindOption:
		return model.ParamOption, nil
	case protocol.ParamKindFlag:
		return model.ParamFlag, nil
	case "":
		return "", newError(protocol.ErrorCodeInvalid, "a param's kind is required")
	}
	return "", newError(protocol.ErrorCodeUnsupported, "param kind %q is not supported by this daemon", k)
}

// paramType maps a wire param type to the model's, with the same missing and
// unknown rules as paramKind.
func paramType(t protocol.ParamType) (string, error) {
	switch t {
	case protocol.ParamTypeString:
		return model.ParamTypeString, nil
	case protocol.ParamTypeNumber:
		return model.ParamTypeNumber, nil
	case "":
		return "", newError(protocol.ErrorCodeInvalid, "a param's type is required")
	}
	return "", newError(protocol.ErrorCodeUnsupported, "param type %q is not supported by this daemon", t)
}

// reservedInputEnvPrefixes and reservedInputEnvKeys name the environment
// variables a station input may not set: each changes how the dynamic loader,
// the shell, or a common interpreter starts, so setting one hijacks the run
// (or anything it spawns) regardless of what the script says. TOML env is the
// host owner's and isn't checked against this list.
var (
	reservedInputEnvPrefixes = []string{
		"LD_",        // glibc/musl loader: LD_PRELOAD, LD_LIBRARY_PATH, LD_AUDIT
		"DYLD_",      // macOS loader: DYLD_INSERT_LIBRARIES, DYLD_LIBRARY_PATH
		"BASH_FUNC_", // exported bash functions, run before the script
		"GIT_CONFIG", // GIT_CONFIG_GLOBAL, GIT_CONFIG_COUNT/KEY_n/VALUE_n: arbitrary git config
	}
	reservedInputEnvKeys = []string{
		"PATH",                                // which binary every bare command resolves to
		"IFS", "ENV", "BASH_ENV", "SHELLOPTS", // sh/bash startup and word splitting
		"BASHOPTS", "PS4", "PROMPT_COMMAND", // bash options and xtrace/prompt command expansion
		"PERL5OPT", "PERL5LIB", "PERLLIB", // perl
		"PYTHONPATH", "PYTHONSTARTUP", "PYTHONHOME", // python
		"NODE_OPTIONS", "NODE_PATH", // node
		"RUBYOPT", "RUBYLIB", // ruby
		"GIT_SSH_COMMAND", "GIT_SSH", "GIT_EXEC_PATH", // git
	}
)

// checkStationEnvKey rejects a station-supplied environment key (what names
// its kind: an input, a secret) that isn't a valid environment variable name
// or that names a reserved variable.
func checkStationEnvKey(what, key string) error {
	if !config.EnvKeyPattern.MatchString(key) {
		return newError(protocol.ErrorCodeInvalid, "%s %q is not a valid environment variable name", what, key)
	}
	if slices.Contains(reservedInputEnvKeys, key) || slices.ContainsFunc(reservedInputEnvPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
		return newError(protocol.ErrorCodeInvalid, "%s %q names a reserved environment variable and cannot be set by the station", what, key)
	}
	return nil
}

// applyRunOptions overlays the optional per-run/per-process knobs the station
// carries in options (execution:dispatch and service:apply) onto task. Every
// backend and the log redactor read task.Secrets, so merging options.secrets
// there is all it takes for them to reach the env and be masked in output. Each
// field is honored only when set; an omitted/zero value leaves the daemon
// default in place. failures uses the TOML `failures` grammar resolved against
// the built-in default; an invalid list rejects the whole message. As in TOML,
// an empty failures list (unlike an absent one) means no end counts as failed.
func applyRunOptions(task *model.Task, cfg *protocol.RunOptions) error {
	if cfg == nil {
		return nil
	}
	if cfg.Failures != nil {
		spec, err := model.ParseFailures(cfg.Failures)
		if errors.Is(err, model.ErrUnknownEndReason) {
			return newError(protocol.ErrorCodeUnsupported, "options.failures: %v", err)
		}
		if err != nil {
			return newError(protocol.ErrorCodeInvalid, "invalid options.failures: %v", err)
		}
		task.Failures = spec.Resolve(model.DefaultFailures())
	}
	// An empty env, unlike an absent one, clears the task's own.
	if cfg.Env != nil {
		task.Env = cfg.Env
	}
	if err := mergeSecrets(task, cfg.Secrets); err != nil {
		return err
	}
	if cfg.GracefulStopMs != nil {
		task.GracefulStop = millisToDuration(cfg.GracefulStopMs)
	}
	if cfg.LogMaxBytes > 0 {
		task.LogMaxSize = cfg.LogMaxBytes
	}
	if err := knownEnum("options.logOnFull", cfg.LogOnFull, protocol.LogOnFullValues); err != nil {
		return err
	}
	if cfg.LogOnFull != "" {
		task.LogOnFull = string(cfg.LogOnFull)
	}
	return nil
}

// mergeSecrets merges the station's secrets over the task's own: a name in
// both takes the station's value. A fresh map, so the TOML task's map is
// never written.
func mergeSecrets(task *model.Task, secrets map[string]string) error {
	if len(secrets) == 0 {
		return nil
	}
	for name := range secrets {
		if err := checkStationEnvKey("secret", name); err != nil {
			return err
		}
	}
	merged := make(map[string]string, len(task.Secrets)+len(secrets))
	maps.Copy(merged, task.Secrets)
	maps.Copy(merged, secrets)
	task.Secrets = merged
	return nil
}

// stationTaskPrefix starts the local name of every task the station declares.
const stationTaskPrefix = "station-"

// stationIDPattern is the grammar of the station's executionId and taskId. It
// is a subset of model.TaskNamePattern and short enough that
// stationTaskPrefix+id stays within model.TaskNameMaxLength.
var stationIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// checkStationID refuses an id outside stationIDPattern as invalid; field
// names it in the message.
func checkStationID(field, id string) error {
	if !stationIDPattern.MatchString(id) {
		return newError(protocol.ErrorCodeInvalid, "%s %q must match %s", field, id, stationIDPattern)
	}
	return nil
}

// stationTaskName is the local name of the station task taskID. It is
// "station-" plus the id as is, so serviceRefOf can take the prefix back off.
func stationTaskName(taskID string) (string, error) {
	if err := checkStationID("taskId", taskID); err != nil {
		return "", err
	}
	return stationTaskPrefix + taskID, nil
}
