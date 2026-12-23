// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package services keeps a service's instance slots: which are live, and how
// often in a row each failed fast.
//
// Supervisor is NOT synchronised. The task manager calls it under its own mutex,
// which keeps all lock ordering in one place.
package services

import (
	"fmt"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

type slotState struct {
	live      bool
	attempts  int
	liveSince time.Time
	// gated: the run started under a health_check, so only a passed check makes
	// it healthy, never uptime. Stamped per run, so a reload that changes the
	// check never re-judges a live run.
	gated      bool
	healthy    bool
	startFails int
	fatal      bool
	// exited: the run ended and the restart policy leaves the slot down until an
	// operator starts it. Cleared when the slot is reserved.
	exited bool
	// exitFailed: that run was a failure, so the service reads as failed rather
	// than stopped.
	exitFailed bool
	// lastExit is nil until a run has exited on its own.
	lastExit *int
	// lastSignal killed the most recent run, 0 for none.
	lastSignal int
	// lastRun is the most recent ended run, "" for none.
	lastRun string
}

// wasHealthy: the current run's health check passed, or without one it has been up
// for healthyAfter.
func (st *slotState) wasHealthy(uptime, healthyAfter time.Duration) bool {
	if st.gated {
		return st.healthy
	}
	return uptime >= healthyAfter
}

type Supervisor struct {
	taskName     string
	instances    int
	slots        map[int]*slotState
	healthyAfter time.Duration
	stopped      bool

	clock func() time.Time
}

// NewSupervisor treats instances < 1 as 1, a healthyAfter <= 0 as
// config.DefaultHealthyAfter and a nil clock as time.Now. startStopped boots an
// autostart = false service with the operator-stop flag set.
func NewSupervisor(taskName string, instances int, healthyAfter time.Duration, startStopped bool, clock func() time.Time) *Supervisor {
	if healthyAfter <= 0 {
		healthyAfter = config.DefaultHealthyAfter
	}
	if clock == nil {
		clock = time.Now
	}
	return &Supervisor{
		taskName:     taskName,
		instances:    max(instances, 1),
		slots:        make(map[int]*slotState),
		healthyAfter: healthyAfter,
		stopped:      startStopped,
		clock:        clock,
	}
}

// slot returns a copy, the zero value for a slot never touched.
func (s *Supervisor) slot(idx int) slotState {
	if st, ok := s.slots[idx]; ok {
		return *st
	}
	return slotState{}
}

// mutateSlot allocates the slot's entry on first touch.
func (s *Supervisor) mutateSlot(idx int) *slotState {
	st, ok := s.slots[idx]
	if !ok {
		st = &slotState{}
		s.slots[idx] = st
	}
	return st
}

// SetInstances leaves slots outside the new range live until they exit; they just
// aren't handed out again.
func (s *Supervisor) SetInstances(instances int) {
	s.instances = max(instances, 1)
}

// SetHealthyAfter falls back to config.DefaultHealthyAfter for values <= 0.
func (s *Supervisor) SetHealthyAfter(healthyAfter time.Duration) {
	if healthyAfter <= 0 {
		healthyAfter = config.DefaultHealthyAfter
	}
	s.healthyAfter = healthyAfter
}

func (s *Supervisor) Instances() int { return s.instances }

// Reserve takes the requested slot, or the lowest free one when requested is nil.
func (s *Supervisor) Reserve(requested *int) (int, error) {
	if requested != nil {
		idx := *requested
		if idx < 0 || idx >= s.instances {
			return 0, fmt.Errorf("instance index %d out of range [0,%d) for service %s", idx, s.instances, s.taskName)
		}
		if s.slot(idx).live {
			return 0, fmt.Errorf("instance %d already live for service %s", idx, s.taskName)
		}
		s.occupy(idx)
		return idx, nil
	}
	for i := 0; i < s.instances; i++ {
		if !s.slot(i).live {
			s.occupy(i)
			return i, nil
		}
	}
	return 0, fmt.Errorf("no free instance slots for service %s (instances=%d)", s.taskName, s.instances)
}

func (s *Supervisor) occupy(idx int) {
	st := s.mutateSlot(idx)
	st.live = true
	st.exited = false
	st.exitFailed = false
}

// MarkExited records that the run ended with no restart coming. failed is its
// failure classification.
func (s *Supervisor) MarkExited(idx int, failed bool) {
	st := s.mutateSlot(idx)
	st.exited = true
	st.exitFailed = failed
}

func (s *Supervisor) IsExited(idx int) bool { return s.slot(idx).exited }

func (s *Supervisor) IsExitFailed(idx int) bool { return s.slot(idx).exitFailed }

func (s *Supervisor) IsAnyExited() bool {
	for i := 0; i < s.instances; i++ {
		if s.IsExited(i) {
			return true
		}
	}
	return false
}

// IsDown reports whether nothing can become healthy without an operator: no slot
// is live and each is FATAL or exited. A slot that was never started or waits out
// a restart delay can still come up.
func (s *Supervisor) IsDown() bool {
	if s.LiveCount() > 0 {
		return false
	}
	for i := 0; i < s.instances; i++ {
		if st := s.slot(i); !st.fatal && !st.exited {
			return false
		}
	}
	return true
}

// RecordExit frees the slot and updates its restart backoff and failed-start
// streak. nextAttempt is what retry.RestartDelay takes, 0 for the first restart
// since a healthy run.
//
// fatal means the instance failed before it got healthy more than startRetries
// times in a row; the caller must not restart it. A healthy run or a non-failure
// clears the streak and the FATAL flag.
func (s *Supervisor) RecordExit(idx int, runDuration time.Duration, startRetries int, wasFailure bool) (nextAttempt int, fatal bool) {
	st := s.mutateSlot(idx)
	healthy := st.wasHealthy(runDuration, s.healthyAfter)
	st.live = false
	st.liveSince = time.Time{}
	st.gated = false
	st.healthy = false

	if healthy {
		st.attempts = 0
	}
	nextAttempt = st.attempts
	st.attempts = nextAttempt + 1

	if !wasFailure || healthy {
		st.startFails = 0
		st.fatal = false
		return nextAttempt, false
	}
	st.startFails++
	if st.startFails > startRetries {
		st.fatal = true
		return nextAttempt, true
	}
	return nextAttempt, false
}

func (s *Supervisor) IsLive(idx int) bool {
	return s.slot(idx).live
}

// MarkLive starts the uptime clock when the run reaches PhaseRunning, later than
// Reserve. gated means only MarkHealthy can make it healthy.
func (s *Supervisor) MarkLive(idx int, gated bool) {
	st := s.mutateSlot(idx)
	st.liveSince = s.clock()
	st.gated = gated
	st.healthy = false
}

// MarkHealthy holds until the run exits.
func (s *Supervisor) MarkHealthy(idx int) {
	s.mutateSlot(idx).healthy = true
}

// IsHealthy reports whether an instance passed its health check or, without one,
// has been up for healthy_after. Dependents wait on it at boot. False while the
// service is stopped by an operator.
func (s *Supervisor) IsHealthy() bool {
	if s.stopped {
		return false
	}
	now := s.clock()
	for _, st := range s.slots {
		if st.liveSince.IsZero() || st.fatal {
			continue
		}
		if st.wasHealthy(now.Sub(st.liveSince), s.healthyAfter) {
			return true
		}
	}
	return false
}

func (s *Supervisor) LiveCount() int {
	n := 0
	for _, st := range s.slots {
		if st.live {
			n++
		}
	}
	return n
}

// MissingSlots returns the slots that are neither live nor FATAL. A FATAL slot
// used up its start-retry budget, so filling it would silently retry what the
// supervisor gave up on.
func (s *Supervisor) MissingSlots() []int {
	missing := make([]int, 0, s.instances)
	for i := 0; i < s.instances; i++ {
		st := s.slot(i)
		if !st.live && !st.fatal {
			missing = append(missing, i)
		}
	}
	return missing
}

// Attempts counts the slot's exits since its last healthy run.
func (s *Supervisor) Attempts(idx int) int { return s.slot(idx).attempts }

// MarkStopped keeps the service down until MarkRunning. It lasts only as long as
// the daemon.
func (s *Supervisor) MarkStopped() { s.stopped = true }

// MarkRunning also clears the FATAL flags: an operator bringing the service back
// is an explicit "try again".
func (s *Supervisor) MarkRunning() {
	s.stopped = false
	s.ClearFatal()
}

func (s *Supervisor) IsStopped() bool { return s.stopped }

// StartFails counts the slot's failed starts since its last healthy run.
func (s *Supervisor) StartFails(idx int) int { return s.slot(idx).startFails }

// SetLastExit records the ended run's exit code, nil when it never exited on its
// own, and the signal that killed it, 0 for none.
func (s *Supervisor) SetLastExit(idx int, code *int, signal int) {
	st := s.mutateSlot(idx)
	st.lastExit, st.lastSignal = code, signal
}

func (s *Supervisor) LastSignal(idx int) int { return s.slot(idx).lastSignal }

func (s *Supervisor) SetLastRun(idx int, runID string) { s.mutateSlot(idx).lastRun = runID }

func (s *Supervisor) LastRun(idx int) string { return s.slot(idx).lastRun }

func (s *Supervisor) LastExitCode(idx int) *int {
	code := s.slot(idx).lastExit
	if code == nil {
		return nil
	}
	c := *code
	return &c
}

func (s *Supervisor) IsFatal(idx int) bool { return s.slot(idx).fatal }

func (s *Supervisor) IsAnyFatal() bool {
	for _, st := range s.slots {
		if st.fatal {
			return true
		}
	}
	return false
}

// ClearFatal gives FATAL slots a fresh start-retry budget.
func (s *Supervisor) ClearFatal() {
	for _, st := range s.slots {
		if st.fatal {
			st.fatal = false
			st.startFails = 0
		}
	}
}
