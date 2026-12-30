// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// StartServiceInstances fills every empty slot of a service and leaves live ones
// alone. It does nothing for a stopped service.
func (m *defaultTaskManager) StartServiceInstances(taskName string, triggeredBy model.TriggeredBy) error {
	m.mu.RLock()
	ts, err := m.serviceLocked(taskName)
	if err != nil {
		m.mu.RUnlock()
		return err
	}
	if ts.supervisor.IsStopped() {
		m.mu.RUnlock()
		return nil
	}
	missing := ts.supervisor.MissingSlots()
	m.mu.RUnlock()

	for _, i := range missing {
		if _, err := m.TriggerRunWithOptions(taskName, TriggerRunOptions{
			TriggeredBy:   triggeredBy,
			InstanceIndex: &i,
		}); err != nil {
			if errors.Is(err, ErrServiceStopped) {
				return nil
			}
			slog.Error("Failed to start service instance", "task", taskName, "instance", i, "err", err)
		}
	}
	return nil
}

// serviceLocked's caller holds m.mu (either mode).
func (m *defaultTaskManager) serviceLocked(taskName string) (*taskState, error) {
	ts, exists := m.tasks[taskName]
	if !exists {
		return nil, fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, taskName)
	}
	if !ts.task.Kind.IsService() {
		return nil, fmt.Errorf(errTaskNotServiceFmt, ErrTaskNotService, taskName)
	}
	return ts, nil
}

// StartService clears the stop and FATAL flags, then fills the empty slots. Live
// instances are left alone, except those the current definition replaced: a
// service:apply from Station is an UpsertTask or MutateTask followed by this.
func (m *defaultTaskManager) StartService(taskName string) error {
	m.mu.Lock()
	ts, err := m.serviceLocked(taskName)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	wasStopped := ts.supervisor.IsStopped()
	wasDown := wasStopped || ts.supervisor.IsAnyFatal() || ts.supervisor.IsAnyExited()
	ts.supervisor.MarkRunning()
	ts.bookkeepingStop = false
	ts.cancelOutdated()
	m.mu.Unlock()

	if wasDown {
		m.publishTasksChanged()
	}
	return m.StartServiceInstances(taskName, model.TriggeredByAPI)
}

// RestartServiceInstances clears the stop and FATAL flags, starts the slots that
// have no run, with a fresh start-retry budget, and cancels every live instance,
// which the exit handler then respawns.
func (m *defaultTaskManager) RestartServiceInstances(taskName string) error {
	m.mu.Lock()
	ts, err := m.serviceLocked(taskName)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	// Read before MarkRunning clears it.
	wasStopped := ts.supervisor.IsStopped()
	hasDeadSlots := ts.supervisor.IsAnyFatal() || ts.supervisor.IsAnyExited()
	ts.supervisor.MarkRunning()
	ts.bookkeepingStop = false
	ts.cancelActive()
	m.mu.Unlock()

	if wasStopped || hasDeadSlots {
		m.publishTasksChanged()
	}
	// Also fills the slots waiting out a restart delay.
	return m.StartServiceInstances(taskName, model.TriggeredByAPI)
}

// RecycleServiceInstances applies a changed definition: live instances running an
// older one are cancelled and respawned, surplus ones cancelled, new slots filled.
// Unlike a restart, a stopped service stays stopped, an instance that is up to
// date is left alone, and a FATAL one is retried only if its process definition
// changed (see upsertTaskLocked).
func (m *defaultTaskManager) RecycleServiceInstances(taskName string) error {
	m.mu.Lock()
	ts, err := m.serviceLocked(taskName)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if ts.supervisor.IsStopped() {
		m.mu.Unlock()
		return nil
	}
	ts.cancelOutdated()
	m.mu.Unlock()

	return m.StartServiceInstances(taskName, model.TriggeredByService)
}

// StopService cancels every instance and keeps the exit handler from refilling the
// slots. In memory only, so a daemon restart clears it.
func (m *defaultTaskManager) StopService(taskName string) error {
	m.mu.Lock()
	ts, err := m.serviceLocked(taskName)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	wasStopped := ts.supervisor.IsStopped()
	ts.supervisor.MarkStopped()
	ts.bookkeepingStop = false
	ts.cancelActive()
	m.mu.Unlock()

	if !wasStopped {
		m.publishTasksChanged()
	}
	return nil
}

// publishTasksChanged makes dashboards refetch /api/tasks. It lives here so a stop
// from the station shows too. Don't call it with m.mu held: bus handlers run
// synchronously.
func (m *defaultTaskManager) publishTasksChanged() {
	m.eventBus.Publish(events.EventTasksChanged, events.TasksChangedEvent{})
}

// ServiceHealthy reports whether any instance is healthy; false for unknown tasks
// and non-services.
func (m *defaultTaskManager) ServiceHealthy(taskName string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ts, ok := m.tasks[taskName]
	if !ok || ts.supervisor == nil {
		return false
	}
	return ts.supervisor.IsHealthy()
}

// WaitServiceHealthy returns nil once the service is healthy, else an error: ctx
// ended, or nothing but an operator can bring it back. It polls because uptime
// crosses healthy_after without any state change to signal on.
func (m *defaultTaskManager) WaitServiceHealthy(ctx context.Context, taskName string) error {
	ticker := time.NewTicker(serviceHealthPollInterval)
	defer ticker.Stop()
	for {
		if m.ServiceHealthy(taskName) {
			return nil
		}
		if giveUp, err := m.serviceUnrecoverable(taskName); giveUp {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// serviceUnrecoverable reports whether only an operator can bring the service
// back.
func (m *defaultTaskManager) serviceUnrecoverable(taskName string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ts, ok := m.tasks[taskName]
	if !ok {
		return true, fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, taskName)
	}
	if ts.supervisor == nil {
		return true, fmt.Errorf(errTaskNotServiceFmt, ErrTaskNotService, taskName)
	}
	if ts.supervisor.IsStopped() {
		return true, fmt.Errorf("service %s is stopped", taskName)
	}
	if ts.supervisor.IsDown() {
		return true, fmt.Errorf("service %s is down: its instances exited or went FATAL and none will restart", taskName)
	}
	return false, nil
}

// ServiceSnapshot is a consistent view for the station. ok is false when the task
// is unknown or no service.
func (m *defaultTaskManager) ServiceSnapshot(taskName string) (model.ServiceSnapshot, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ts, exists := m.tasks[taskName]
	if !exists || ts.supervisor == nil || !ts.task.Kind.IsService() {
		return model.ServiceSnapshot{}, false
	}

	liveByIdx := make(map[int]*ActiveRun, len(ts.active))
	for _, ar := range ts.active {
		if ar.Run != nil {
			liveByIdx[ar.Run.InstanceIndex] = ar
		}
	}

	stopped := ts.supervisor.IsStopped()
	desired := ts.supervisor.Instances()
	instances := make([]model.ServiceInstanceStatus, 0, desired)
	var counts slotCounts
	for i := 0; i < desired; i++ {
		st := model.ServiceInstanceStatus{
			Index:        i,
			RestartCount: ts.supervisor.Attempts(i),
			StartFails:   ts.supervisor.StartFails(i),
			LastExitCode: ts.supervisor.LastExitCode(i),
			LastSignal:   ts.supervisor.LastSignal(i),
			RunID:        ts.supervisor.LastRun(i),
		}
		switch {
		case ts.supervisor.IsLive(i):
			st.State = model.ServiceInstanceRunning
			counts.running++
			if ar := liveByIdx[i]; ar != nil {
				started := ar.StartedAt
				st.StartedAt = &started
				st.RunID = ar.Run.ID
			}
		case stopped, ts.supervisor.IsExited(i):
			// Stopped by an operator, or ended with no restart due: down until
			// started.
			st.State = model.ServiceInstanceStopped
			counts.exited++
			if ts.supervisor.IsExitFailed(i) {
				counts.failedExits++
			}
		case ts.supervisor.IsFatal(i):
			st.State = model.ServiceInstanceFatal
			counts.fatal++
		default:
			// Between an exit and the delayed respawn.
			st.State = model.ServiceInstanceRestarting
		}
		instances = append(instances, st)
	}

	return model.ServiceSnapshot{
		TaskName:         taskName,
		State:            serviceRollupState(stopped, counts, desired),
		DesiredInstances: desired,
		RunningInstances: counts.running,
		Instances:        instances,
	}, true
}

// slotCounts tallies the slots. exited counts those the restart policy won't
// refill (operator stop aside); failedExits is the part whose run failed.
type slotCounts struct {
	running, fatal, exited, failedExits int
}

func serviceRollupState(stopped bool, c slotCounts, desired int) string {
	switch {
	case stopped:
		return model.ServiceStopped
	case c.running >= desired:
		return model.ServiceRunning
	case c.fatal+c.exited >= desired && c.fatal+c.failedExits > 0:
		// Every slot is down for good, at least one after a failure. Degraded
		// would still be respawning.
		return model.ServiceFatal
	case c.exited >= desired:
		// Every instance exited cleanly and the policy won't restart it.
		return model.ServiceStopped
	default:
		return model.ServiceDegraded
	}
}
