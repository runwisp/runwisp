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

// resolveDispatchTask returns the task to run: a TOML task for a config
// execution, plus the overlay of the station's overrides, else an ephemeral one
// built from the inline definition.
func (h *InboundHandler) resolveDispatchTask(dispatch protocol.ExecutionDispatch) (string, func(*model.Task), error) {
	execDef, err := h.parseAvailableDef(dispatch.Spec)
	if err != nil {
		return "", nil, err
	}

	if cfg, ok := execDef.(*model.ConfigExecution); ok {
		// A config dispatch runs a local task, whose params come from the TOML.
		if len(dispatch.Params) > 0 {
			return "", nil, newError(protocol.ErrorCodeInvalid, "a config execution takes its params from runwisp.toml; params must be empty")
		}
		task, exists := h.taskManager.GetTask(cfg.TaskName)
		if !exists {
			return "", nil, newError(protocol.ErrorCodeNotFound, "config task '%s' not found", cfg.TaskName)
		}
		// A service is never dispatched: that would add an instance outside its restart
		// policy and bypass RUNWISP_ALLOW=station-dispatch. manual_trigger = false
		// isn't checked: the station's schedules also arrive as dispatches, so it is
		// the one that refuses manual runs.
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
	// The peer picks the name after "station-", so it could match a local task.
	// Replacing that one would let the station change what a disk-defined task runs
	// (and have the reaper delete it), so refuse.
	if existing, ok := h.taskManager.GetTask(task.Name); ok && !existing.Ephemeral {
		return "", nil, newError(protocol.ErrorCodeConflict, "task %q is defined locally; an inline station execution cannot overwrite it", task.Name)
	}
	h.taskManager.UpsertTask(task)
	return task.Name, nil, nil
}

// configOverlay applies the station's overrides to one run and leaves the
// task's definition alone. The station echoes back what it wasn't told to
// override, so env goes through the station-dispatch gate only when it differs
// from the TOML's. Secrets always do.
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

// parseAvailableDef parses a station-supplied spec and refuses a type this
// daemon doesn't know or won't run for the station.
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

// checkAvailable refuses an execution type: forbidden when RUNWISP_ALLOW keeps
// it off, unsupported when the host lacks its backend. what names it in the
// message.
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
		// The station already enforced the concurrency limits. A cap of 1 here would
		// queue overlapping dispatches while the station's deadline for them runs.
		MaxConcurrent: config.MaxConcurrentCap,
		OnOverlap:     model.PolicyQueue,
		// The run manager reaps this task once the run retires, so a long-running
		// daemon doesn't leak state per dispatched name.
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

// dispatchParams converts an inline dispatch's params, keeping their order. An
// env param's key lands in the run's environment, so it is checked like any
// station key.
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

// paramKind refuses a missing kind as invalid and an unknown one as
// unsupported.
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

// Environment variables a station input may not set: each changes how the
// dynamic loader, the shell or an interpreter starts, so it hijacks the run
// whatever the script says. TOML env belongs to the host's owner and isn't
// checked.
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

// checkStationEnvKey refuses a station-supplied key that is not a valid name or
// is reserved. what names its kind in the message.
func checkStationEnvKey(what, key string) error {
	if !config.EnvKeyPattern.MatchString(key) {
		return newError(protocol.ErrorCodeInvalid, "%s %q is not a valid environment variable name", what, key)
	}
	if slices.Contains(reservedInputEnvKeys, key) || slices.ContainsFunc(reservedInputEnvPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
		return newError(protocol.ErrorCodeInvalid, "%s %q names a reserved environment variable and cannot be set by the station", what, key)
	}
	return nil
}

// applyRunOptions overlays the knobs the station sent; an absent one keeps the
// daemon's value. Backends and the log redactor both read task.Secrets, so
// merging them there also masks them in output. An invalid failures list
// rejects the message; an empty one means no end counts as failed.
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

// mergeSecrets puts the station's secrets over the task's own, in a fresh map
// so the TOML task's is never written.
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

const stationTaskPrefix = "station-"

// stationIDPattern is a subset of model.TaskNamePattern, short enough that the
// prefixed name stays within model.TaskNameMaxLength.
var stationIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func checkStationID(field, id string) error {
	if !stationIDPattern.MatchString(id) {
		return newError(protocol.ErrorCodeInvalid, "%s %q must match %s", field, id, stationIDPattern)
	}
	return nil
}

// stationTaskName keeps the id as it is, so serviceRefOf can take the prefix
// off.
func stationTaskName(taskID string) (string, error) {
	if err := checkStationID("taskId", taskID); err != nil {
		return "", err
	}
	return stationTaskPrefix + taskID, nil
}
