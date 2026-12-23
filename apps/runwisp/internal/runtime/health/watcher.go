// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package health decides from a service's health_check when one instance is
// healthy and when it must be stopped as unhealthy. The probe, clock, sleep and
// the actions are injected, so the decisions are deterministic under test.
package health

import (
	"context"
	"fmt"
	"strings"
	"time"

	cron "github.com/netresearch/go-cron"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/retry"
)

// Watcher watches one service instance.
//
// Failures before the first pass are only reported. That pass must come by
// Started+HealthyAfter, and no probe starts later. After it, a failed check goes
// through Probe's retry chain, and the instance is unhealthy once that runs out.
// Ticks that fall during a check or a retry chain are skipped, never queued.
type Watcher struct {
	Probe        *model.Task
	Schedule     cron.Schedule
	Started      time.Time
	HealthyAfter time.Duration

	Now func() time.Time
	// Sleep reports whether ctx is still live afterwards.
	Sleep func(ctx context.Context, d time.Duration) bool
	Check func(ctx context.Context) executor.ProbeResult

	// OnHealthy is called once.
	OnHealthy func()
	// Annotate writes to the instance's log.
	Annotate func(msg string)
}

// Watch returns true when the instance must be stopped as unhealthy (the reason is
// already annotated), false when ctx ended.
func (w *Watcher) Watch(ctx context.Context) (unhealthy bool) {
	if !w.awaitFirstPass(ctx) {
		return ctx.Err() == nil
	}
	w.Annotate("health check passed; the instance is healthy")
	w.OnHealthy()
	for {
		now := w.Now()
		if !w.Sleep(ctx, w.Schedule.Next(now).Sub(now)) {
			return false
		}
		res, done := w.check(ctx)
		if done {
			return false
		}
		if !w.passed(res) && !w.recovers(ctx, res) {
			return ctx.Err() == nil
		}
	}
}

// awaitFirstPass returns false with a live ctx when the deadline passed.
func (w *Watcher) awaitFirstPass(ctx context.Context) bool {
	deadline := w.Started.Add(w.HealthyAfter)
	for {
		now := w.Now()
		next := w.Schedule.Next(now)
		if !next.Before(deadline) {
			if w.Sleep(ctx, deadline.Sub(now)) {
				w.Annotate(fmt.Sprintf("health check did not pass within healthy_after (%s); stopping the instance as unhealthy", w.HealthyAfter))
			}
			return false
		}
		if !w.Sleep(ctx, next.Sub(now)) {
			return false
		}
		res, done := w.check(ctx)
		if done {
			return false
		}
		if w.passed(res) {
			return true
		}
		w.Annotate("health check failed, ignored until it first passes: " + w.describe(res))
	}
}

// recovers runs the retry chain after a failed check. False with a live ctx means
// every retry failed.
func (w *Watcher) recovers(ctx context.Context, res executor.ProbeResult) bool {
	checks := w.Probe.RetryAttempts + 1
	w.Annotate(fmt.Sprintf("health check failed (1/%d): %s", checks, w.describe(res)))
	for attempt := 0; attempt < w.Probe.RetryAttempts; attempt++ {
		if !w.Sleep(ctx, retry.ComputeRetryDelay(w.Probe, attempt)) {
			return false
		}
		res, done := w.check(ctx)
		if done {
			return false
		}
		if w.passed(res) {
			w.Annotate("health check passed again; the instance is healthy")
			return true
		}
		w.Annotate(fmt.Sprintf("health check failed (%d/%d): %s", attempt+2, checks, w.describe(res)))
	}
	w.Annotate(fmt.Sprintf("health check failed %d times in a row; stopping the instance as unhealthy", checks))
	return false
}

// check's done means ctx ended during the probe, so the result says nothing.
func (w *Watcher) check(ctx context.Context) (res executor.ProbeResult, done bool) {
	res = w.Check(ctx)
	return res, ctx.Err() != nil
}

// passed applies the probe's own `failures` policy, as for a task run.
func (w *Watcher) passed(res executor.ProbeResult) bool {
	return !w.Probe.IsFailureReason(res.EndReason(), res.ExitCode, res.OutputMatched)
}

func (w *Watcher) describe(res executor.ProbeResult) string {
	var outcome string
	switch {
	case res.Error != nil:
		outcome = res.Error.Error()
	case res.EndReason() == model.ReasonTimeout:
		outcome = fmt.Sprintf("timed out after %s", w.Probe.TimeoutValue())
	case res.MatchedPattern != "":
		outcome = fmt.Sprintf("exit %d, output matched failures pattern %q", res.ExitCode, res.MatchedPattern)
	default:
		outcome = fmt.Sprintf("exit %d", res.ExitCode)
	}
	if output := strings.Join(strings.Fields(res.Output), " "); output != "" {
		return outcome + ": " + output
	}
	return outcome
}

func Sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
