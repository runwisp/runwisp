// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/auth"
)

func validateDefaults(d *Defaults) error {
	if err := cmp.Or(
		requireOneOf("defaults.log_on_full", d.LogOnFull, validLogOnFull, true),
		validateKeepRuns("defaults.keep_runs", d.KeepRuns),
		validateKeepRuns("defaults.keep_skips", d.KeepSkips),
		validateKeepFor("defaults.keep_for", d.KeepFor),
		checkNotNegative("defaults.timeout", d.Timeout),
	); err != nil {
		return err
	}
	if d.HealthyAfter != nil && *d.HealthyAfter < 0 {
		return fmt.Errorf("invalid defaults.healthy_after: must be a positive duration")
	}
	return cmp.Or(
		validateRestartAttempts("defaults.restart_attempts", d.RestartAttempts),
		// Checked here because these don't reach every unit, so a bad value would
		// otherwise load silently or be blamed on a unit.
		checkNotNegative("defaults.warn_after", d.WarnAfter),
		checkNotNegative("defaults.restart_delay", model.OrDefault(d.RestartDelay, 0)),
		checkNotNegative("defaults.graceful_stop", model.OrDefault(d.GracefulStop, 0)),
		checkRange("defaults.jitter", d.Jitter, JitterCap, zeroOrPositive),
		validateStopSignal("defaults.stop_signal", d.StopSignal),
	)
}

// validateTLS requires tls_cert and tls_key together and loads the pair, so a
// wrong path fails at boot rather than on the first HTTPS request.
func validateTLS(d *Daemon) error {
	// "" means not defaulted yet, so this works before ApplyDefaults too.
	switch d.TLS {
	case "", TLSModeAuto, TLSModeOff:
	default:
		return fmt.Errorf("invalid daemon.tls: %q (must be \"auto\" or \"off\")", d.TLS)
	}
	switch {
	case d.TLSCert == "" && d.TLSKey == "":
		return nil
	case d.TLSCert == "" || d.TLSKey == "":
		return fmt.Errorf("invalid [daemon]: tls_cert and tls_key must be set together")
	}
	// ApplyDefaults leaves an unset tls "" next to a cert/key pair, so "off"
	// here was written by the operator.
	if d.TLS == TLSModeOff {
		return fmt.Errorf("invalid [daemon]: tls = \"off\" cannot be combined with tls_cert/tls_key; remove tls_cert and tls_key, or set tls to \"auto\" or leave it unset")
	}
	if _, err := tls.LoadX509KeyPair(d.TLSCert, d.TLSKey); err != nil {
		return fmt.Errorf("invalid [daemon] tls_cert/tls_key: %w", err)
	}
	return nil
}

// Validate checks a config after defaults. It collects every problem instead of
// stopping at the first.
func Validate(cfg *Config) error {
	errs := []error{validateDefaults(&cfg.Defaults)}
	if cfg.Daemon.ShutdownTimeout < 0 {
		errs = append(errs, fmt.Errorf("invalid daemon.shutdown_timeout: must be a positive duration"))
	}
	_, tzErr := ResolveTimezone("daemon.timezone", cfg.Scheduler.Timezone)
	errs = append(errs, validateTLS(&cfg.Daemon), tzErr)

	seen := make(map[string]struct{}, len(cfg.Tasks))
	for i := range cfg.Tasks {
		errs = append(errs, validateTask(&cfg.Tasks[i], seen))
	}
	errs = append(errs, validateServiceDependencies(cfg), validateNotify(&cfg.Notify))
	return errors.Join(errs...)
}

// validateServiceDependencies checks that depends_on names other known services
// and has no cycle, which would deadlock the boot launcher.
func validateServiceDependencies(cfg *Config) error {
	byName := make(map[string]*model.Task, len(cfg.Tasks))
	for i := range cfg.Tasks {
		byName[cfg.Tasks[i].Name] = &cfg.Tasks[i]
	}
	for i := range cfg.Tasks {
		t := &cfg.Tasks[i]
		if !t.Kind.IsService() {
			continue
		}
		for _, dep := range t.DependsOn {
			if dep == t.Name {
				return fmt.Errorf("service %q depends_on itself", t.Name)
			}
			target, ok := byName[dep]
			if !ok {
				return fmt.Errorf("service %q depends_on unknown name %q", t.Name, dep)
			}
			if !target.Kind.IsService() {
				return fmt.Errorf("service %q depends_on %q, which is a task; depends_on may only reference services", t.Name, dep)
			}
		}
	}
	return detectDependencyCycle(byName)
}

// detectDependencyCycle returns an error naming the path, e.g. "a -> b -> a".
func detectDependencyCycle(byName map[string]*model.Task) error {
	walk := &depCycleWalk{byName: byName, state: make(map[string]int, len(byName))}

	// Sorted, so the reported cycle is deterministic.
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if walk.state[name] == depStateUnseen {
			if err := walk.visit(name); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	depStateUnseen   = 0
	depStateVisiting = 1
	depStateDone     = 2
)

// depCycleWalk is the DFS state for detectDependencyCycle.
type depCycleWalk struct {
	byName map[string]*model.Task
	state  map[string]int
	stack  []string
}

// visit fails when it reaches a node already on the active stack.
func (w *depCycleWalk) visit(name string) error {
	w.state[name] = depStateVisiting
	w.stack = append(w.stack, name)
	t, ok := w.byName[name]
	if ok && t.Kind.IsService() {
		for _, dep := range t.DependsOn {
			switch w.state[dep] {
			case depStateVisiting:
				cycle := w.stack[slices.Index(w.stack, dep):]
				return fmt.Errorf("service dependency cycle: %s -> %s", strings.Join(cycle, " -> "), dep)
			case depStateDone:
				continue
			default:
				if err := w.visit(dep); err != nil {
					return err
				}
			}
		}
	}
	w.stack = w.stack[:len(w.stack)-1]
	w.state[name] = depStateDone
	return nil
}

func unitKind(task *model.Task) string {
	if task.Kind.IsService() {
		return "service"
	}
	return "task"
}

func validateTask(task *model.Task, seen map[string]struct{}) error {
	if err := validateTaskIdentity(task, seen); err != nil {
		return err
	}
	return validateUnit(task)
}

// validateUnit runs every check but identity (name shape and uniqueness), so it
// also fits a health_check probe, which has no name of its own.
func validateUnit(task *model.Task) error {
	for _, check := range []func(*model.Task) error{
		validateTaskCommand,
		validateTaskShell,
		validateTaskStopSignal,
		validateTaskRunUser,
		validateTaskLimits,
		validateTaskEnums,
		validateCatchUpOverlap,
		validateTaskEnv,
		validateTaskParams,
		validateTaskHookTokens,
		validateServiceTask,
		validateTaskRetention,
		validateTaskCron,
	} {
		if err := check(task); err != nil {
			return err
		}
	}
	return nil
}

// validateTaskCron rejects what the scheduler would refuse at boot. It runs
// after validateTaskRetention, whose timezone error is friendlier than a CRON_TZ
// parse failure. An empty cron is a trigger-only task.
func validateTaskCron(task *model.Task) error {
	if task.Cron == "" {
		return nil
	}
	if err := cronspec.Validate(task.Cron, task.Timezone); err != nil {
		return fmt.Errorf(
			"invalid cron for task %q: %q — %w; expected 5 fields \"min hour day month weekday\" (e.g. \"0 3 * * *\" = 03:00 daily), an optional leading seconds field for 6 fields \"sec min hour day month weekday\" (e.g. \"*/30 * * * * *\" = every 30s on the :00 and :30), a descriptor like @hourly/@daily/@weekly, or @every for fixed intervals (e.g. @every 30s, @every 1h30m)",
			task.Name, task.Cron, err)
	}
	return nil
}

// minTokenLength makes guessing a token over HTTP infeasible, so the per-IP
// failure limiters only have to stop scanners.
const minTokenLength = 32

// checkToken rejects a short token, or one with whitespace (a pasted newline
// would never match a header). The error never contains the token.
func checkToken(where, token string) error {
	if len(token) < minTokenLength {
		return fmt.Errorf("%s is %d characters; use at least %d (e.g. `openssl rand -hex 32`)",
			where, len(token), minTokenLength)
	}
	if strings.IndexFunc(token, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%s contains whitespace", where)
	}
	return nil
}

// validateAPITokens also rejects a token listed twice, and one shaped like a
// session token: the server doesn't count failures of that shape toward its API
// token lockout, so that an expired session never locks a client out.
func validateAPITokens(operator, viewer []string) error {
	seen := make(map[string]string)
	for _, list := range []struct {
		key    string
		tokens []string
	}{{"daemon.api_tokens", operator}, {"daemon.viewer_api_tokens", viewer}} {
		for i, tok := range list.tokens {
			where := fmt.Sprintf("%s[%d]", list.key, i)
			if err := checkToken(where, tok); err != nil {
				return err
			}
			if auth.LooksLikeSessionToken(tok) {
				return fmt.Errorf("%s starts like a session token (digits, then a dot); use another value (e.g. `openssl rand -hex 32`)", where)
			}
			if first, dup := seen[tok]; dup {
				return fmt.Errorf("%s repeats %s; every API token must be unique", where, first)
			}
			seen[tok] = where
		}
	}
	return nil
}

// validateTaskHookTokens rejects weak tokens and actions the unit doesn't
// support. manual_trigger does not gate hooks. Errors name a token by its
// position, never by value.
func validateTaskHookTokens(task *model.Task) error {
	supported := model.HookActionsFor(task.Kind)
	for i, h := range task.HookTokens {
		if err := checkToken(fmt.Sprintf("hook_tokens[%d] for %s %q", i, unitKind(task), task.Name), h.Token); err != nil {
			return err
		}
		if h.Allow != nil && len(h.Allow) == 0 {
			return fmt.Errorf("hook_tokens[%d] for %s %q has an empty allow list; omit allow to grant every action", i, unitKind(task), task.Name)
		}
		for _, a := range h.Allow {
			if !slices.Contains(supported, a) {
				return fmt.Errorf("hook_tokens[%d] for %s %q allows %q; valid actions are %v", i, unitKind(task), task.Name, a, supported)
			}
		}
	}
	return nil
}

// EnvKeyPattern is the shape of an environment variable name.
var EnvKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateTaskEnv counts env and secrets against one combined cap, since they
// end up in the same process env.
func validateTaskEnv(task *model.Task) error {
	scope := fmt.Sprintf("env for %s %s", unitKind(task), task.Name)
	if err := validateEnvMap(scope, task.Env); err != nil {
		return err
	}
	secretScope := fmt.Sprintf("secrets for %s %s", unitKind(task), task.Name)
	if err := validateEnvMap(secretScope, task.Secrets); err != nil {
		return err
	}
	if total := len(task.Env) + len(task.Secrets); total > EnvMaxEntries {
		return fmt.Errorf("invalid env for %s %s: %d entries exceeds the cap of %d", unitKind(task), task.Name, total, EnvMaxEntries)
	}
	return nil
}

// validateEnvMap checks one map; scope names it in errors ("env for task foo").
func validateEnvMap(scope string, env map[string]string) error {
	if len(env) > EnvMaxEntries {
		return fmt.Errorf("invalid %s: %d entries exceeds the cap of %d", scope, len(env), EnvMaxEntries)
	}
	for key, value := range env {
		if !EnvKeyPattern.MatchString(key) {
			return fmt.Errorf("invalid %s: key %q must match %s", scope, key, EnvKeyPattern.String())
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid %s: value for %q contains a NUL byte", scope, key)
		}
		if len(value) > EnvMaxValueLen {
			return fmt.Errorf("invalid %s: value for %q is %d bytes; cap is %d", scope, key, len(value), EnvMaxValueLen)
		}
	}
	return nil
}

// validateTaskParams runs after validateTaskEnv, so env and secrets are fully
// merged when it checks for collisions. The single-identity rule is already
// enforced in toTaskParams.
func validateTaskParams(task *model.Task) error {
	if len(task.Parameters) == 0 {
		return nil
	}
	autoScheduled := task.Cron != "" || task.RunOnStart
	seen := make(map[string]struct{}, len(task.Parameters))
	optionalPositionalSeen := false
	for i := range task.Parameters {
		p := &task.Parameters[i]
		scope := fmt.Sprintf("params[%d] (%s) for %s %s", i, p.Key, unitKind(task), task.Name)
		if _, dup := seen[p.Key]; dup {
			return fmt.Errorf("invalid %s: duplicate parameter key %q", scope, p.Key)
		}
		seen[p.Key] = struct{}{}

		if err := validateParamEntry(scope, p, task, autoScheduled, optionalPositionalSeen); err != nil {
			return err
		}
		if p.Kind == model.ParamArg && !p.Required {
			optionalPositionalSeen = true
		}
	}
	return nil
}

// validateParamEntry checks one parameter. optionalPositionalSeen means an
// earlier positional was optional, which makes a later required one ambiguous.
func validateParamEntry(scope string, p *model.TaskParam, task *model.Task, autoScheduled, optionalPositionalSeen bool) error {
	if err := cmp.Or(
		validateParamIdentity(scope, p),
		validateParamModifiers(scope, p),
		validateParamDefault(scope, p),
		validateParamEnvCollision(scope, p, task),
	); err != nil {
		return err
	}
	if p.Kind == model.ParamArg && p.Required && optionalPositionalSeen {
		return fmt.Errorf("invalid %s: a required positional arg cannot follow an optional one (omitting the optional one would shift this value)", scope)
	}
	if p.Required && p.Default == nil && autoScheduled {
		return fmt.Errorf("invalid %s: required parameters need a default on cron / run_on_start tasks — a scheduled firing has no operator to supply a value", scope)
	}
	return nil
}

func validateParamIdentity(scope string, p *model.TaskParam) error {
	switch p.Kind {
	case model.ParamEnv, model.ParamArg:
		if !EnvKeyPattern.MatchString(p.Key) {
			return fmt.Errorf("invalid %s: %s name %q must match %s", scope, p.Kind, p.Key, EnvKeyPattern.String())
		}
	case model.ParamOption, model.ParamFlag:
		if !strings.HasPrefix(p.Key, "-") {
			return fmt.Errorf("invalid %s: %s %q must start with '-' (e.g. --name)", scope, p.Kind, p.Key)
		}
		if strings.ContainsAny(p.Key, " \t\n\x00") {
			return fmt.Errorf("invalid %s: %s %q must not contain whitespace or NUL", scope, p.Kind, p.Key)
		}
	}
	return nil
}

func validateParamModifiers(scope string, p *model.TaskParam) error {
	if p.Type != "" && p.Type != model.ParamTypeString && p.Type != model.ParamTypeNumber {
		return fmt.Errorf("invalid %s: type %q must be %q or %q", scope, p.Type, model.ParamTypeString, model.ParamTypeNumber)
	}
	if p.Kind == model.ParamFlag {
		return validateFlagModifiers(scope, p)
	}
	if len(p.Choices) == 0 && p.AllowCustom {
		return fmt.Errorf("invalid %s: allow_custom is only meaningful with choices", scope)
	}
	return validateChoiceValues(scope, p)
}

func validateFlagModifiers(scope string, p *model.TaskParam) error {
	if p.Type != "" {
		return fmt.Errorf("invalid %s: type is not valid on a flag (boolean is implied)", scope)
	}
	if len(p.Choices) > 0 {
		return fmt.Errorf("invalid %s: choices is not valid on a flag", scope)
	}
	if p.AllowCustom {
		return fmt.Errorf("invalid %s: allow_custom is not valid on a flag", scope)
	}
	if p.Required {
		return fmt.Errorf("invalid %s: required is not valid on a flag (it always resolves true/false; set a default to start it on)", scope)
	}
	return nil
}

// validateChoiceValues rejects NUL bytes, and non-numbers for a number param, so
// matching a choice at run time implies the value is numeric.
func validateChoiceValues(scope string, p *model.TaskParam) error {
	for _, c := range p.Choices {
		if strings.ContainsRune(c, 0) {
			return fmt.Errorf("invalid %s: choice %q contains a NUL byte", scope, c)
		}
		if p.Type == model.ParamTypeNumber {
			if _, err := strconv.ParseFloat(c, 64); err != nil {
				return fmt.Errorf("invalid %s: choice %q is not a number but type is %q", scope, c, model.ParamTypeNumber)
			}
		}
	}
	return nil
}

func validateParamDefault(scope string, p *model.TaskParam) error {
	if p.Default == nil {
		return nil
	}
	def := *p.Default
	if strings.ContainsRune(def, 0) {
		return fmt.Errorf("invalid %s: default contains a NUL byte", scope)
	}
	if len(def) > EnvMaxValueLen {
		return fmt.Errorf("invalid %s: default is %d bytes; cap is %d", scope, len(def), EnvMaxValueLen)
	}
	switch {
	case p.Kind == model.ParamFlag:
		if _, err := strconv.ParseBool(def); err != nil {
			return fmt.Errorf("invalid %s: flag default %q must be a boolean", scope, def)
		}
	case len(p.Choices) > 0 && !p.AllowCustom:
		if slices.Contains(p.Choices, def) {
			return nil
		}
		return fmt.Errorf("invalid %s: default %q is not one of %s", scope, def, strings.Join(p.Choices, ", "))
	case p.Type == model.ParamTypeNumber:
		if _, err := strconv.ParseFloat(def, 64); err != nil {
			return fmt.Errorf("invalid %s: number default %q must parse as a number", scope, def)
		}
	}
	return nil
}

// validateParamEnvCollision rejects an env parameter that is also set in the
// task's env or secrets: two sources would silently write one variable.
func validateParamEnvCollision(scope string, p *model.TaskParam, task *model.Task) error {
	if p.Kind != model.ParamEnv {
		return nil
	}
	if _, ok := task.Env[p.Key]; ok {
		return fmt.Errorf("invalid %s: env parameter %q is also defined in env", scope, p.Key)
	}
	if _, ok := task.Secrets[p.Key]; ok {
		return fmt.Errorf("invalid %s: env parameter %q is also defined in secrets", scope, p.Key)
	}
	return nil
}
