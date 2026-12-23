// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func validateTaskIdentity(task *model.Task, seen map[string]struct{}) error {
	if err := model.ValidateTaskName(task.Name); err != nil {
		return err
	}
	if _, exists := seen[task.Name]; exists {
		return fmt.Errorf("duplicate task name: %s", task.Name)
	}
	seen[task.Name] = struct{}{}
	return nil
}

func validateTaskCommand(task *model.Task) error {
	// With a compose backend `run` is the command for exec mode. The other
	// modes have no place to put it.
	if ce, isCompose := task.ExecutionDef.(*model.ComposeExecution); isCompose && strings.TrimSpace(task.Run) != "" {
		switch ce.Mode {
		case model.ComposeModeExec:
		case model.ComposeModeStack:
			return fmt.Errorf("task %s sets `run` on a stack-mode compose unit, which brings the whole project up; move the command to its own task", task.Name)
		default:
			return fmt.Errorf(
				"task %s sets `run` with compose_mode = %q, which runs the service's own command; use compose_mode = %q to run your command inside the container",
				task.Name, model.ComposeModeRun, model.ComposeModeExec)
		}
	}
	execDef := task.ResolvedExecutionDef()
	if execDef == nil {
		return fmt.Errorf("run command is required for %s %s", unitKind(task), task.Name)
	}
	if shellDef, ok := execDef.(*model.ShellExecution); ok && strings.TrimSpace(shellDef.Script) == "" {
		return fmt.Errorf("run command is required for %s %s", unitKind(task), task.Name)
	}
	return nil
}

// validateTaskShell requires an absolute path; a bare name would depend on the
// daemon's PATH. It isn't stat-ed, because `runwisp validate` may run in another
// mount namespace.
func validateTaskShell(task *model.Task) error {
	if task.Shell == "" {
		// The executor falls back to /bin/sh.
		return nil
	}
	if strings.ContainsRune(task.Shell, 0) {
		return fmt.Errorf("invalid shell for %s %s: contains a NUL byte", unitKind(task), task.Name)
	}
	if !filepath.IsAbs(task.Shell) {
		return fmt.Errorf("invalid shell for %s %s: %q must be an absolute path (e.g. /bin/bash)", unitKind(task), task.Name, task.Shell)
	}
	return nil
}

func validateTaskStopSignal(task *model.Task) error {
	return validateStopSignal(fmt.Sprintf("stop_signal for %s %s", unitKind(task), task.Name), task.StopSignal)
}

// validateStopSignal accepts only the "SIGxxx" spelling, in any case. Empty
// means SIGTERM.
func validateStopSignal(scope, signal string) error {
	if signal == "" {
		return nil
	}
	up := strings.ToUpper(strings.TrimSpace(signal))
	canonical, ok := model.NormalizeSignalName(signal)
	if !ok || up != canonical {
		// The name is known but lacks its SIG prefix.
		return fmt.Errorf("invalid %s: %q (must be one of %s)", scope, signal, strings.Join(model.StopSignals, ", "))
	}
	return nil
}

// validateTaskRunUser only checks the `user` or `user:group` shape. The lookup
// happens at run time, since the account may not exist here.
func validateTaskRunUser(task *model.Task) error {
	if _, _, err := model.ParseRunUserSpec(task.RunUser); err != nil {
		return fmt.Errorf("invalid user for %s %s: %w", unitKind(task), task.Name, err)
	}
	return nil
}

// validateTaskLimits bounds one unit's numbers and durations. A negative
// duration would otherwise parse and then be silently ignored.
func validateTaskLimits(task *model.Task) error {
	forUnit := " for " + unitKind(task) + " " + task.Name
	return cmp.Or(
		checkRange("max_concurrent"+forUnit, task.MaxConcurrent, MaxConcurrentCap, "must be a positive integer"),
		checkRange("max_queued"+forUnit, model.OrDefault(task.MaxQueued, 0), MaxQueuedCap, "must be 0 or more"),
		checkRange("jitter"+forUnit, model.OrDefault(task.Jitter, 0), JitterCap, zeroOrPositive),
		checkRange("retry_attempts"+forUnit, task.RetryAttempts, RetryAttemptsCap, "must be non-negative"),
		checkRange("catch_up"+forUnit, model.OrDefault(task.CatchUp, 0), CatchUpCap,
			"must be a non-negative integer (0 skips, 1 re-runs the most recent, N re-runs up to the N most recent)"),
		checkNotNegative("graceful_stop"+forUnit, model.OrDefault(task.GracefulStop, 0)),
		checkNotNegative("timeout"+forUnit, model.OrDefault(task.Timeout, 0)),
		checkNotNegative("warn_after"+forUnit, model.OrDefault(task.WarnAfter, 0)),
		checkNotNegative("retry_delay"+forUnit, model.OrDefault(task.RetryDelay, 0)),
		checkNotNegative("restart_delay"+forUnit, model.OrDefault(task.RestartDelay, 0)),
	)
}

const zeroOrPositive = "must be zero or a positive duration"

// checkRange rejects v outside 0..limit. negative is the error text for a value
// below 0.
func checkRange[T int | time.Duration](scope string, v, limit T, negative string) error {
	if v < 0 {
		return fmt.Errorf("invalid %s: %s", scope, negative)
	}
	if v > limit {
		return fmt.Errorf("invalid %s: %v exceeds the cap of %v", scope, v, limit)
	}
	return nil
}

func checkNotNegative(scope string, d time.Duration) error {
	if d < 0 {
		return fmt.Errorf("invalid %s: %s", scope, zeroOrPositive)
	}
	return nil
}

func validateTaskEnums(task *model.Task) error {
	enums := []struct {
		scope   string
		value   string
		allowed []string
		emptyOK bool
	}{
		{"on_overlap for " + unitKind(task) + " " + task.Name, string(task.OnOverlap), validOnOverlap, false},
		{"restart for " + unitKind(task) + " " + task.Name, string(task.Restart), validRestart, true},
		{"retry_backoff for " + unitKind(task) + " " + task.Name, string(task.RetryBackoff), validBackoff, true},
		{"log_on_full for " + unitKind(task) + " " + task.Name, task.LogOnFull, validLogOnFull, true},
	}
	for _, e := range enums {
		if err := requireOneOf(e.scope, e.value, e.allowed, e.emptyOK); err != nil {
			return err
		}
	}
	return nil
}

// validateCatchUpOverlap rejects a multi-run catch_up without on_overlap =
// "queue". The missed ticks are replayed back to back, so "skip" would drop all
// but the first and "kill" would cancel each one mid-run.
func validateCatchUpOverlap(task *model.Task) error {
	if task.CatchUpValue() <= 1 {
		return nil
	}
	if task.OnOverlap == model.PolicySkip || task.OnOverlap == model.PolicyKill {
		return fmt.Errorf(
			"invalid catch_up for task %s: catch_up = %d replays missed ticks back-to-back, but on_overlap = %q lets only one through at a time — use on_overlap = \"queue\", or lower catch_up to 1 (most recent only) or 0 (skip)",
			task.Name, task.CatchUpValue(), task.OnOverlap)
	}
	return nil
}

func validateTaskRetention(task *model.Task) error {
	unit := unitKind(task) + " " + task.Name
	if err := cmp.Or(
		validateKeepRuns("keep_runs for "+unit, task.KeepRuns),
		validateKeepRuns("keep_skips for "+unit, task.KeepSkips),
		validateKeepFor("keep_for for "+unit, task.KeepFor),
	); err != nil {
		return err
	}
	_, err := ResolveTimezone("timezone for "+unit, task.Timezone)
	return err
}

func validateServiceTask(task *model.Task) error {
	if !task.Kind.IsService() {
		return nil
	}
	if task.Instances < 1 {
		return fmt.Errorf("invalid instances for service %s: must be >= 1", task.Name)
	}
	if task.Instances > MaxServiceInstances {
		return fmt.Errorf("invalid instances for service %s: must be <= %d", task.Name, MaxServiceInstances)
	}
	if err := requireOneOf(fmt.Sprintf("restart_backoff for service %s", task.Name),
		string(task.RestartBackoff), validBackoff, true); err != nil {
		return err
	}
	if task.HealthyAfter != nil && *task.HealthyAfter < 0 {
		return fmt.Errorf("invalid healthy_after for service %s: must be a positive duration", task.Name)
	}
	if err := validateRestartAttempts(fmt.Sprintf("restart_attempts for service %s", task.Name), task.RestartAttempts); err != nil {
		return err
	}
	return validateHealthCheck(task)
}

// validateRestartAttempts: nil means omitted, and an explicit 0 (give up after
// the first failure) is valid.
func validateRestartAttempts(scope string, attempts *int) error {
	return checkRange(scope, model.OrDefault(attempts, 0), StartRetriesCap, "must be non-negative")
}

// ResolveTimezone returns nil for an empty name; callers fall back to the
// scheduler default.
func ResolveTimezone(scope, name string) (*time.Location, error) {
	if name == "" {
		return nil, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %q is not a valid IANA timezone (e.g. \"UTC\", \"America/New_York\"): %w", scope, name, err)
	}
	return loc, nil
}

// validateKeepRuns: nil means omitted, and an explicit 0 keeps no completed runs.
func validateKeepRuns(scope string, n *int) error {
	return checkRange(scope, model.OrDefault(n, 0), KeepRunsCap, "must be a non-negative integer")
}

// validateKeepFor: zero means omitted.
func validateKeepFor(scope string, d time.Duration) error {
	return checkRange(scope, d, KeepForCap, "must be a positive duration")
}

// requireOneOf accepts an empty value when emptyOK is set.
func requireOneOf(scope, value string, allowed []string, emptyOK bool) error {
	if value == "" {
		if emptyOK {
			return nil
		}
		return fmt.Errorf("invalid %s: required, must be one of %s", scope, strings.Join(allowed, ", "))
	}
	if slices.Contains(allowed, value) {
		return nil
	}
	return fmt.Errorf("invalid %s: %q (must be one of %s)", scope, value, strings.Join(allowed, ", "))
}

var (
	validOnOverlap = []string{
		string(model.PolicyQueue),
		string(model.PolicySkip),
		string(model.PolicyKill),
	}
	validRestart = []string{
		string(model.RestartNever),
		string(model.RestartAlways),
		string(model.RestartOnFailure),
	}
	validBackoff          = []string{string(model.BackoffConstant), string(model.BackoffLinear), string(model.BackoffExponential)}
	validLogOnFull        = []string{model.LogOverflowDropNew, model.LogOverflowDropOld, model.LogOverflowKill}
	defaultTaskLogMaxSize = int64(100 * 1024 * 1024)
	// DefaultRestartDelay is exported for tasks built without Load (station
	// dispatch, tests), so they get the same delay.
	DefaultRestartDelay = time.Second
)

// Caps on config values. Above-cap values fail the load; nothing is clamped.
const (
	MaxConcurrentCap = 1024
	MaxQueuedCap     = 10000
	KeepRunsCap      = 1_000_000
	RetryAttemptsCap = 100
	StartRetriesCap  = 100
	// CatchUpCap is not just typo protection: each catch-up run is a process
	// spawned in a tight loop at boot.
	CatchUpCap = 10_000
	// JitterCap is typo protection ("30h" for "30m"). The runtime also clamps
	// each fire to the gap before the next tick.
	JitterCap = 24 * time.Hour
	// KeepForCap (about 100 years) is typo protection and stays below
	// time.Duration's 292-year limit.
	KeepForCap = 100 * 365 * 24 * time.Hour

	// EnvMaxEntries caps a task's env and secrets combined.
	EnvMaxEntries  = 256
	EnvMaxValueLen = model.EnvMaxValueLen
)
