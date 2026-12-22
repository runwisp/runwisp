// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package retry holds pure policy functions for the runtime's retry and
// service-restart loops. Everything here is stateless and side-effect free:
// the runtime decides whether to retry/restart by calling these helpers and
// owns the timer/goroutine plumbing itself.
package retry

import (
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// RestartBackoffCap caps the exponential restart delay for service instances.
const RestartBackoffCap = 60 * time.Second

// retryDelayCap caps the retry delay regardless of backoff curve.
const retryDelayCap = 5 * time.Minute

// IsFailedExecution reports whether the given EndReason represents a run that
// actually executed (or attempted to start) and failed. It is the fixed
// model.FailedExecutionReasons set — the ceiling for auto retry / service
// restart eligibility: a reason promoted into a task's `failures` list (e.g.
// `stopped`, `missed`) is never re-run automatically no matter what.
func IsFailedExecution(reason model.EndReason) bool {
	return slices.Contains(model.FailedExecutionReasons, reason)
}

// shouldReRun reports whether a finished run is eligible for an automatic
// re-run (retry or restart): the reason must sit within the fixed
// IsFailedExecution ceiling AND the task's own `failures` policy must
// classify this run as a failure. Narrowing `failures` (an exit-code range, a
// dropped reason) narrows what gets re-run to match.
func shouldReRun(task *model.Task, run *model.Run) bool {
	return run.EndReason != nil &&
		IsFailedExecution(*run.EndReason) &&
		task.IsFailureReason(*run.EndReason, run.ExitCode, run.OutputMatched)
}

// ShouldRestart reports whether a finished run should trigger a restart per
// the task's restart policy.
func ShouldRestart(task *model.Task, run *model.Run) bool {
	// Services are supervisor-managed, so an operator cancel (the Restart button
	// or a single-instance stop, both exiting with ReasonStopped) must refill the
	// slot regardless of restart policy — otherwise restarting an on_failure
	// service just stops it. Whether the service should actually stay down is
	// decided downstream by the supervisor's operator-stop flag (Stop Service and
	// task removal set it before cancelling), not here.
	if task.Kind.IsService() && run.EndReason != nil && *run.EndReason == model.ReasonStopped {
		return true
	}
	switch task.Restart {
	case model.RestartAlways:
		// restart is a service-only knob (config rejects it on [tasks.*]), so
		// every instance exit refills the slot, including manual stops and
		// service-restart cancellations. The daemon-wide shutdown guard
		// prevents restart loops during teardown.
		return true
	case model.RestartOnFailure:
		return shouldReRun(task, run)
	default:
		return false
	}
}

// ShouldRetry reports whether a finished run is eligible for a retry. Retry is
// a task-only re-run of a failed run; services re-run via ShouldRestart, and
// scheduleFollowup consults that first, so a service never reaches here.
func ShouldRetry(task *model.Task, run *model.Run) bool {
	if task.RetryAttempts <= 0 || !shouldReRun(task, run) || run.IsReply() {
		return false
	}
	// An agent starts only once the command won't be retried, so whatever
	// failed after that was the agent's: running the command again wouldn't help.
	if run.ChatID != nil && task.HasCommand() {
		return false
	}
	return run.RetryAttempt < task.RetryAttempts
}

// ComputeRetryDelay calculates the delay before the next retry attempt. A nil
// task.RetryDelay (omitted key, or a *model.Task built outside config.Load) falls
// back to config.DefaultRetryDelay; an explicit zero (retry_delay = "0s") is
// honored literally so a retry fires with no delay.
func ComputeRetryDelay(task *model.Task, attempt int) time.Duration {
	base := model.OrDefault(task.RetryDelay, config.DefaultRetryDelay)
	return computeBackoff(task.RetryBackoff, base, attempt, retryDelayCap)
}

// RestartDelay is the delay before respawning a service instance that exited
// for the given reason. Operator-initiated exits (the Restart button and
// single-instance stop, both surfacing as ReasonStopped) refill immediately —
// the restart backoff throttles crash loops, not deliberate operator actions.
func RestartDelay(task *model.Task, attempt int, reason *model.EndReason) time.Duration {
	if reason != nil && *reason == model.ReasonStopped {
		return 0
	}
	return computeRestartDelay(task, attempt)
}

// computeRestartDelay calculates the delay before a service instance is
// re-spawned after exiting. attempt is the number of consecutive prior
// restarts without a healthy run (a run that lived past the supervisor's
// configured healthy_after).
//
// A nil task.RestartDelay (a *model.Task built without going through
// config.Load — a test literal, a station ephemeral dispatch task) falls back
// to config.DefaultRestartDelay; an explicit zero (restart_delay = "0s") is
// honored literally, including through backoff — see computeBackoff's
// overflow guard, which must not treat a legitimate zero delay as overflow.
func computeRestartDelay(task *model.Task, attempt int) time.Duration {
	base := model.OrDefault(task.RestartDelay, config.DefaultRestartDelay)
	if attempt <= 0 {
		return base
	}
	return computeBackoff(task.RestartBackoff, base, attempt, RestartBackoffCap)
}

func computeBackoff(strategy model.BackoffCurve, base time.Duration, attempt int, capDuration time.Duration) time.Duration {
	var delay time.Duration
	switch strategy {
	case model.BackoffExponential:
		delay = base * (1 << min(attempt, 30))
	case model.BackoffLinear:
		delay = base * time.Duration(attempt+1)
	default:
		return base
	}
	// delay < 0 (not <= 0) so a legitimate zero base — restart_delay = "0s",
	// meaning "always instant, at any backoff step" — is not clamped up to the
	// cap; only genuine overflow (a huge base times a huge multiplier
	// wrapping negative) hits this branch.
	if delay > capDuration || delay < 0 {
		return capDuration
	}
	return delay
}
