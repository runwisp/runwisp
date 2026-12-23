// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"log/slog"
	"time"
)

// Shutdown has no upper bound: each run settles on its graceful_stop.
func (m *defaultTaskManager) Shutdown() {
	m.ShutdownWithDeadline(0)
}

// BeginShutdown refuses every new run (triggers, retries, queued runs, held
// jittered fires) and leaves active ones alone, so the daemon can call it before
// it stops services. Idempotent.
func (m *defaultTaskManager) BeginShutdown() {
	m.isShutdown.Store(true)
	// Before the wg drain, or a goroutine parked in waitForDelay would hold it
	// open.
	m.shutdownCancel()
	// No manager lock is held here, which keeps the gateMu, then mu order.
	m.gate.shutdown()
}

// CancelTaskRuns stops every active non-service run, so cron jobs start their
// graceful_stop while the daemon stops services in dependency order. Call it after
// BeginShutdown, which keeps queued runs from starting.
func (m *defaultTaskManager) CancelTaskRuns() {
	m.cancelActive(false)
}

// cancelActive also wakes the queue loops, so they see the shutdown flag.
func (m *defaultTaskManager) cancelActive(withServices bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ts := range m.allTaskStates() {
		if !withServices && ts.task.Kind.IsService() {
			continue
		}
		ts.cancelActive()
		if ts.cond != nil {
			ts.cond.Broadcast()
		}
	}
}

// ShutdownWithDeadline cancels every active run and waits. At the deadline it
// SIGKILLs the rest, recorded as ReasonDaemonStopped, so no process is orphaned.
// deadline <= 0 waits forever.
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
	case <-timer.C:
		// Set BEFORE the kill, so the runs it ends record ReasonDaemonStopped.
		m.deadlineExceeded.Store(true)
		m.forceKillSurvivors()
		<-done
	}

	m.persistence.Shutdown()
}

// forceKillSurvivors must be called only after deadlineExceeded is set.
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
