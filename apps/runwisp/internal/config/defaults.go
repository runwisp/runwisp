// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"maps"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// TLS modes for [daemon] tls. TLSModeAuto serves HTTP on loopback and
// self-signed HTTPS on any other bind; TLSModeOff (the default) is always plain
// HTTP.
const (
	TLSModeAuto = "auto"
	TLSModeOff  = "off"
)

const (
	DefaultGracefulStop   = 5 * time.Second
	DefaultRetryDelay     = 5 * time.Second
	DefaultDaemonShutdown = 8 * time.Second
	// DefaultMaxAgents is low because one agent CLI takes 200 to 400 MB.
	DefaultMaxAgents    = 2
	DefaultHealthyAfter = 60 * time.Second
	// DefaultStartRetries is how many consecutive fast failures mark a service
	// FATAL. With the default backoff (1s, doubling to 60s) that is about 5
	// minutes, long enough to ride out a database restart.
	DefaultStartRetries = 10
	DefaultStopSignal   = "SIGTERM"
)

// ApplyDefaults fills in omitted fields. An unset timezone falls back to the
// host's system zone.
func ApplyDefaults(cfg *Config) {
	if cfg.Scheduler.Timezone == "" {
		cfg.Scheduler.Timezone = ResolveSystemTimezone()
		cfg.Scheduler.Source = TimezoneSourceSystem
	} else {
		cfg.Scheduler.Source = TimezoneSourceConfig
	}

	cfg.Daemon.ShutdownTimeout = cmp.Or(cfg.Daemon.ShutdownTimeout, DefaultDaemonShutdown)
	cfg.Daemon.MaxAgents = cmp.Or(cfg.Daemon.MaxAgents, DefaultMaxAgents)
	// Stay "" when a cert/key pair is set, so validateTLS can tell "never wrote
	// tls" from an explicit tls = "off", which contradicts the pair.
	if cfg.Daemon.TLS == "" && (cfg.Daemon.TLSCert == "" || cfg.Daemon.TLSKey == "") {
		cfg.Daemon.TLS = TLSModeOff
	}
	if cfg.Defaults.HealthyAfter == nil {
		cfg.Defaults.HealthyAfter = new(DefaultHealthyAfter)
	}

	for i := range cfg.Tasks {
		ApplyUnitDefaults(&cfg.Tasks[i], cfg.Defaults)
	}
}

// ApplyUnitDefaults fills one unit's omitted fields from d, then from the
// built-in defaults. The station client calls it with an empty Defaults for the
// units the control plane declares.
func ApplyUnitDefaults(task *model.Task, d Defaults) {
	if task.Kind.IsService() {
		applyServiceDefaults(task, d)
	} else {
		applyTaskDefaults(task)
	}
	applyInheritedDefaults(task, d)
	// Only for a process RunWisp starts itself: a compose service can have limits of
	// its own. Not in applyInheritedDefaults, which health checks go through too.
	if task.ExecutionDef == nil {
		task.MaxMemory = cmp.Or(task.MaxMemory, d.MaxMemory)
		task.MaxCPUs = cmp.Or(task.MaxCPUs, d.MaxCPUs)
	}
	applyHealthCheckDefaults(task, d)
}

// applyInheritedDefaults cascades each field: unit value, then [defaults], then
// built-in.
func applyInheritedDefaults(task *model.Task, d Defaults) {
	// Pointers, so an explicit "0s" opts out while an omitted key inherits.
	if task.Timeout == nil && d.Timeout > 0 {
		task.Timeout = new(d.Timeout)
	}
	// A service starts every instance at boot, so there is nothing to spread.
	if !task.Kind.IsService() && task.Jitter == nil && d.Jitter > 0 {
		task.Jitter = new(d.Jitter)
	}
	if !task.Kind.IsService() && task.WarnAfter == nil && d.WarnAfter > 0 {
		task.WarnAfter = new(d.WarnAfter)
	}
	task.Shell = cmp.Or(task.Shell, d.Shell, model.DefaultShell)
	applyInheritedStopSignal(task, d)
	task.LogMaxSize = cmp.Or(task.LogMaxSize, d.LogMaxSize, defaultTaskLogMaxSize)
	task.LogOnFull = cmp.Or(task.LogOnFull, d.LogOnFull, model.LogOverflowDropOld)
	task.KeepRuns = cmp.Or(task.KeepRuns, d.KeepRuns)
	task.KeepSkips = cmp.Or(task.KeepSkips, d.KeepSkips)
	task.KeepFor = cmp.Or(task.KeepFor, d.KeepFor)
	// A service must not inherit [defaults] catch_up: a multi-run value would
	// be rejected against its on_overlap = skip.
	catchUpDefault := d.CatchUp
	if task.Kind.IsService() {
		catchUpDefault = nil
	}
	task.CatchUp = resolveDefault(task.CatchUp, catchUpDefault, model.DefaultCatchUp)
	task.GracefulStop = resolveDefault(task.GracefulStop, d.GracefulStop, DefaultGracefulStop)
	applyInheritedFailures(task, d)
	task.Env = mergeEnv(d.Env, task.Env)
	task.Secrets = mergeEnv(d.Secrets, task.Secrets)
}

// applyInheritedStopSignal upper-cases a SIG-prefixed name. A bare or unknown
// one is left as is, so Validate can reject it with a clear error.
func applyInheritedStopSignal(task *model.Task, d Defaults) {
	task.StopSignal = cmp.Or(task.StopSignal, d.StopSignal, DefaultStopSignal)
	up := strings.ToUpper(strings.TrimSpace(task.StopSignal))
	if canonical, ok := model.NormalizeSignalName(task.StopSignal); ok && up == canonical {
		task.StopSignal = canonical
	}
}

// applyInheritedFailures resolves the task's failure matcher against the
// [defaults] one, which is never nil: no `failures` key inherits it, a bare list
// replaces it, a +/- delta adjusts it. A Task built outside the loader with
// Failures set directly is left alone.
func applyInheritedFailures(task *model.Task, d Defaults) {
	if task.FailureSpec == nil {
		if task.Failures.Reasons == nil {
			task.Failures = d.Failures
		}
		return
	}
	task.Failures = task.FailureSpec.Resolve(d.Failures)
	task.FailureTokens = task.FailureSpec.Strings()
	task.FailureSpec = nil
}

// mergeEnv merges overlay over base into a new map. It returns nil when both
// are empty, which the executor reads as "inherit the parent env".
func mergeEnv(base, overlay map[string]string) map[string]string {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(overlay))
	maps.Copy(out, base)
	maps.Copy(out, overlay)
	return out
}

// resolveDefault picks unit, then [defaults], then builtin. Pointers keep an
// explicit zero apart from "unset". Never returns nil.
func resolveDefault[T any](unit, fromDefaults *T, builtin T) *T {
	return cmp.Or(unit, fromDefaults, &builtin)
}

func applyTaskDefaults(task *model.Task) {
	task.Group = cmp.Or(task.Group, "Tasks")
	task.MaxConcurrent = cmp.Or(task.MaxConcurrent, 1)
	task.OnOverlap = cmp.Or(task.OnOverlap, model.PolicyQueue)
}

func applyServiceDefaults(task *model.Task, d Defaults) {
	task.Group = cmp.Or(task.Group, "Services")
	task.OnOverlap = cmp.Or(task.OnOverlap, model.PolicySkip)
	task.MaxConcurrent = cmp.Or(task.MaxConcurrent, 1)
	task.Instances = cmp.Or(task.Instances, 1)
	task.RestartDelay = resolveDefault(task.RestartDelay, d.RestartDelay, DefaultRestartDelay)
	task.RestartBackoff = cmp.Or(task.RestartBackoff, d.RestartBackoff, model.BackoffExponential)
	task.HealthyAfter = resolveDefault(task.HealthyAfter, d.HealthyAfter, DefaultHealthyAfter)
	task.RestartAttempts = resolveDefault(task.RestartAttempts, d.RestartAttempts, DefaultStartRetries)
}
