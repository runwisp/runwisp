// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package retry holds the stateless policy for retries and service restarts. The
// runtime asks it whether and when, and owns the timers and goroutines.
package retry

import (
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

const RestartBackoffCap = 60 * time.Second

const retryDelayCap = 5 * time.Minute

// IsFailedExecution is the fixed ceiling for automatic retry and restart: a reason
// only added to a task's `failures`, such as `stopped`, is never re-run.
func IsFailedExecution(reason model.EndReason) bool {
	return slices.Contains(model.FailedExecutionReasons, reason)
}

// shouldReRun needs both the ceiling and the task's own `failures` policy to call
// the run a failure, so narrowing `failures` narrows what is re-run.
func shouldReRun(task *model.Task, run *model.Run) bool {
	return run.EndReason != nil &&
		IsFailedExecution(*run.EndReason) &&
		task.IsFailureReason(*run.EndReason, run.ExitCode(), run.OutputMatched)
}

func ShouldRestart(task *model.Task, run *model.Run) bool {
	// An operator's cancel (Restart, or stopping one instance) must refill the
	// slot whatever the policy, or restarting an on_failure service would just
	// stop it. Whether the service stays down is up to the supervisor's stop
	// flag, which Stop Service and task removal set before cancelling.
	if task.Kind.IsService() && run.EndReason != nil && *run.EndReason == model.ReasonStopped {
		return true
	}
	switch task.Restart {
	case model.RestartAlways:
		// Every exit refills the slot. The shutdown guard prevents loops during
		// teardown.
		return true
	case model.RestartOnFailure:
		return shouldReRun(task, run)
	default:
		return false
	}
}

// ShouldRetry is for tasks only; services restart instead.
func ShouldRetry(task *model.Task, run *model.Run) bool {
	// The station owns the retries of the runs it triggers.
	if run.TriggeredBy == model.TriggeredByStation {
		return false
	}
	if task.RetryAttempts <= 0 || !shouldReRun(task, run) || run.IsReply() {
		return false
	}
	// An agent starts only once the command won't be retried, so what failed was
	// the agent's part and running the command again wouldn't help.
	if run.ChatID != nil && task.HasCommand() {
		return false
	}
	return run.RetryAttempt < task.RetryAttempts
}

// ComputeRetryDelay treats a nil task.RetryDelay as config.DefaultRetryDelay and
// an explicit zero as no delay.
func ComputeRetryDelay(task *model.Task, attempt int) time.Duration {
	base := model.OrDefault(task.RetryDelay, config.DefaultRetryDelay)
	return computeBackoff(task.RetryBackoff, base, attempt, retryDelayCap)
}

// RestartDelay is zero when an operator ended the instance (ReasonStopped): the
// backoff throttles crash loops, not people.
func RestartDelay(task *model.Task, attempt int, reason *model.EndReason) time.Duration {
	if reason != nil && *reason == model.ReasonStopped {
		return 0
	}
	return computeRestartDelay(task, attempt)
}

// computeRestartDelay's attempt counts the restarts since the last healthy run.
// A nil task.RestartDelay means config.DefaultRestartDelay; an explicit zero stays
// zero at every backoff step.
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
	// delay < 0, not <= 0: a base of zero is legitimate, only an overflow goes
	// negative.
	if delay > capDuration || delay < 0 {
		// The cap only limits the growth: a longer configured delay stands.
		return max(capDuration, base)
	}
	return delay
}
