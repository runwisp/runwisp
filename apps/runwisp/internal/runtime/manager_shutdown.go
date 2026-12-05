// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"log/slog"
	"time"
)

// Shutdown terminates all active runs and waits for them to drain. Equivalent
// to ShutdownWithDeadline(0) — no upper bound, runs settle on their own
// per-task graceful_stop ladders.
func (m *defaultTaskManager) Shutdown() {
	m.ShutdownWithDeadline(0)
}

// BeginShutdown refuses every new run from here on (triggers, retries, queued
// runs, held jittered fires) and leaves active runs alone. The daemon calls it
// before stopping services; ShutdownWithDeadline calls it too. Idempotent.
func (m *defaultTaskManager) BeginShutdown() {
	m.isShutdown.Store(true)
	// Cancel before the wg drain so any goroutine parked in waitForDelay exits
	// now instead of holding the drain open.
	m.shutdownCancel()
	// Abandon pending jittered fires and stop their breach timers so no held
	// task starts a run after shutdown begins. Takes only the gate lock (no
	// manager lock held here), preserving the gateMu → mu order.
	m.gate.shutdown()
}

// CancelTaskRuns sends the stop signal to every active run of a non-service
// task, so cron jobs start their graceful_stop at once while the daemon stops
// services in dependency order. Call it after BeginShutdown. Queued runs stay
// queued (BeginShutdown keeps them from starting) and services are left to
// StopService; ShutdownWithDeadline cancels whatever remains.
func (m *defaultTaskManager) CancelTaskRuns() {
	m.cancelActive(false)
}

// cancelActive cancels the active runs of every task, or of every non-service
// task, and wakes the queue loops so they see the shutdown flag.
func (m *defaultTaskManager) cancelActive(withServices bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ts := range m.allTaskStates() {
		if !withServices && ts.task.Kind.IsService() {
			continue
		}
		for _, ar := range ts.active {
			ar.Cancel()
		}
		if ts.cond != nil {
			ts.cond.Broadcast()
		}
	}
}

// ShutdownWithDeadline cancels every active run, waits up to deadline for
// goroutines to exit cleanly, and on timeout SIGKILLs survivors so the
// daemon can exit without leaving orphaned processes behind. Surviving runs
// are recorded with ReasonDaemonStopped via the deadlineExceeded flag.
// deadline <= 0 means "wait indefinitely".
func (m *defaultTaskManager) ShutdownWithDeadline(deadline time.Duration) {
	m.BeginShutdown()
	m.cancelActive(true)

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	if deadline <= 0 {
		<-done
		m.persistence.Shutdown()
		return
	}

	timer := time.NewTimer(deadline)
	defer timer.Stop()

	select {
	case <-done:
		// All goroutines exited within the deadline.
	case <-timer.C:
		// Set the latch BEFORE force-killing so any goroutine that observes
		// its own outcome after the kill records ReasonDaemonStopped.
		m.deadlineExceeded.Store(true)
		m.forceKillSurvivors()
		<-done
	}

	m.persistence.Shutdown()
}

// forceKillSurvivors fires the ForceKill closure on every active run so the
// underlying processes die immediately, unblocking their executor.Wait
// goroutines. Must be called only after m.deadlineExceeded is set.
func (m *defaultTaskManager) forceKillSurvivors() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ts := range m.allTaskStates() {
		for _, ar := range ts.active {
			if ar.ForceKill == nil {
				continue
			}
			slog.Warn("Daemon shutdown deadline exceeded — force-killing run",
				"task", ts.task.Name, "run", ar.Run.ID,
			)
			ar.ForceKill()
		}
	}
}
