// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"errors"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/retry"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/services"
)

// scheduleRetry waits until failedRun.RetryAt, then triggers a new run. stop closes
// when the task is stopped or removed first. A shutdown leaves RetryAt set, for
// the next boot to retry.
func (m *defaultTaskManager) scheduleRetry(task *model.Task, failedRun *model.Run, stop <-chan struct{}) {
	if m.isShutdown.Load() {
		return
	}

	// Never longer than the task's own delay: after a reboot the clock may be off.
	delay := min(max(failedRun.RetryAt.Sub(m.clock()), 0), retry.ComputeRetryDelay(task, failedRun.RetryAttempt))
	slog.Info("Scheduling retry", "attempt", failedRun.RetryAttempt+1, "max", task.RetryAttempts, "task", task.Name, "delay", delay.Round(time.Millisecond))

	if !m.waitForDelay(delay, stop) {
		if m.shutdownCtx.Err() == nil {
			m.settleRetry(failedRun)
		}
		return
	}

	_, err := m.TriggerRunWithOptions(task.Name, TriggerRunOptions{
		TriggeredBy:  failedRun.TriggeredBy,
		RetryAttempt: failedRun.RetryAttempt + 1,
		RetryOfRunID: &failedRun.ID,
		// Or a retried manual run would fall back to the declared defaults.
		Params:  model.SuppliedFromResolved(task.Parameters, failedRun.Params),
		Overlay: failedRun.Overlay,
	})
	if errors.Is(err, ErrShuttingDown) {
		return
	}
	if err != nil && !isBusy(err) {
		slog.Error("Retry failed", "task", task.Name, "attempt", failedRun.RetryAttempt+1, "err", err)
	}
	m.settleRetry(failedRun)
}

// settleRetry records that no retry of the run is owed any more.
func (m *defaultTaskManager) settleRetry(failedRun *model.Run) {
	failedRun.RetryAt = nil
	m.persistence.PersistExisting(failedRun)
}

// scheduleRestart refills the slot of a service instance that ended.
func (m *defaultTaskManager) scheduleRestart(task *model.Task, previousRun *model.Run, attempt int) {
	if m.isShutdown.Load() {
		return
	}

	delay := retry.RestartDelay(task, attempt, previousRun.EndReason)
	if delay > 0 && !m.waitForDelay(delay, nil) {
		return
	}

	if m.isShutdown.Load() {
		return
	}

	if !m.owesRestart(task.Name, previousRun) {
		return
	}

	_, err := m.TriggerRunWithOptions(task.Name, TriggerRunOptions{
		TriggeredBy:   model.TriggeredByService,
		InstanceIndex: new(previousRun.InstanceIndex),
		Params:        model.SuppliedFromResolved(task.Parameters, previousRun.Params),
		Overlay:       previousRun.Overlay,
	})
	// Meanwhile a reload may have lowered `instances` below this slot, or an operator
	// may have started it.
	if err != nil && !errors.Is(err, ErrShuttingDown) &&
		!errors.Is(err, services.ErrNoSuchInstance) && !errors.Is(err, services.ErrInstanceLive) {
		slog.Error("Restart failed", "task", task.Name, "instance", previousRun.InstanceIndex, "err", err)
	}
}

// owesRestart is false when, while the restart of run was pending, the service was
// stopped, removed or scaled below its slot, or the slot was started some other way.
// A later run in the slot schedules its own restart.
func (m *defaultTaskManager) owesRestart(taskName string, run *model.Run) bool {
	idx := run.InstanceIndex
	m.mu.RLock()
	defer m.mu.RUnlock()
	ts, exists := m.tasks[taskName]
	return exists && ts.supervisor != nil && !ts.supervisor.IsStopped() && idx < ts.supervisor.Instances() &&
		!ts.supervisor.IsLive(idx) && ts.supervisor.LastRun(idx) == run.ID
}

// waitForDelay returns false if stop (nil for none) closes or the daemon shuts
// down first. shutdownCtx is cancelled before the wg drain, so a parked wait can't
// deadlock it.
func (m *defaultTaskManager) waitForDelay(delay time.Duration, stop <-chan struct{}) bool {
	// Checked first so a stop wins over an expired or zero delay.
	select {
	case <-stop:
		return false
	default:
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-stop:
		return false
	case <-m.shutdownCtx.Done():
		return false
	}
}
