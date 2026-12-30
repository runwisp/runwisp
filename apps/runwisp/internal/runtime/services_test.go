// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func serviceTask(name string, instances int) *model.Task {
	return &model.Task{
		Name:          name,
		Kind:          model.KindService,
		Run:           "echo hi",
		Restart:       model.RestartAlways,
		MaxConcurrent: 1,
		OnOverlap:     model.PolicySkip,
		Instances:     instances,
		Autostart:     true,
		RestartDelay:  new(time.Millisecond),
		// A tiny healthy_after means every test exit clears the healthy bar and
		// counts as a successful start — these helpers model services that come
		// up fine and later exit (refill), not ones that fail to start (FATAL).
		// Tests exercising FATAL or backoff accumulation set HealthyAfter /
		// RestartAttempts explicitly.
		HealthyAfter:    new(time.Nanosecond),
		RestartAttempts: new(3),
		RestartBackoff:  model.BackoffConstant,
	}
}

func TestStartServiceInstances(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 3)
	jm.UpsertTask(task)

	// The gated executor keeps each instance running until cancelled, so all
	// three are observably concurrent once their start events have fired.
	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 3)

	djm.mu.RLock()
	ts := djm.tasks["svc"]
	assert.Len(t, ts.active, 3, "all 3 instances should be active")
	assert.Equal(t, 3, ts.supervisor.LiveCount())
	for i := 0; i < 3; i++ {
		assert.True(t, ts.supervisor.IsLive(i), "instance %d should be live", i)
	}
	indexes := make(map[int]bool)
	for _, ar := range ts.active {
		indexes[ar.Run.InstanceIndex] = true
		assert.Equal(t, model.TriggeredByService, ar.Run.TriggeredBy,
			"supervisor-driven start must label runs as TriggeredByService")
	}
	djm.mu.RUnlock()
	assert.Equal(t, map[int]bool{0: true, 1: true, 2: true}, indexes)
}

func TestServiceInstanceRefillsOnExit(t *testing.T) {
	djm, exec, eb := newTestManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 2)
	jm.UpsertTask(task)

	// Both instances finish quickly and trigger restart. The supervisor must
	// refill the same instance index, not allocate a new one.
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(
		&executor.ExecuteResult{ExitCode: 1}, 10*time.Millisecond,
	)

	// Waiting for more starts than the instance count proves refills fired,
	// without guessing how long several restart cycles take.
	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 4)

	djm.mu.RLock()
	ts := djm.tasks["svc"]
	// At any point in time the supervisor should target exactly task.Instances
	// live instances; the indexes must always be {0, 1}.
	for _, ar := range ts.active {
		idx := ar.Run.InstanceIndex
		assert.Truef(t, idx == 0 || idx == 1, "unexpected instance index %d", idx)
		assert.Equal(t, model.TriggeredByService, ar.Run.TriggeredBy,
			"supervisor-driven refills must label runs as TriggeredByService, not inherit")
	}
	djm.mu.RUnlock()
}

func TestServiceShutdownStopsRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, exec, eb := newTestManager(t)
		jm := TaskManager(djm)

		task := serviceTask("svc", 1)
		jm.UpsertTask(task)

		exec.On("Execute", mock.Anything, task, mock.Anything).Return(
			&executor.ExecuteResult{ExitCode: 1}, 10*time.Millisecond,
		)

		started := watchRuns(eb, events.EventRunStarted)
		require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 2) // initial run plus at least one restart

		jm.Shutdown()

		// Shutdown waits for every execute/restart goroutine to exit, so no further
		// start can fire afterwards — the count must hold steady.
		settled := started.count()
		time.Sleep(time.Hour)
		assert.Equal(t, settled, started.count(), "no restarts after shutdown")
	})
}

func TestServiceLoadPendingRunsSkipsServices(t *testing.T) {
	djm, _, _ := newTestManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 2)
	jm.UpsertTask(task)

	pending := []model.Run{
		{ID: "01", TaskName: "svc", Status: model.PhasePending},
		{ID: "02", TaskName: "svc", Status: model.PhasePending},
	}
	result := jm.LoadPendingRuns(pending)
	assert.Equal(t, 0, result.Resumed)
	assert.Equal(t, 0, result.Queued)
	assert.Equal(t, 2, result.Skipped, "service pending runs are skipped, not resumed")
}

func TestRestartServiceInstancesCancelsAll(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 3)
	jm.UpsertTask(task)

	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 3)

	djm.mu.RLock()
	startCount := len(djm.tasks["svc"].active)
	djm.mu.RUnlock()
	require.Equal(t, 3, startCount)

	require.NoError(t, jm.RestartServiceInstances("svc"))

	// Each of the three instances is cancelled and refilled; six starts total
	// proves the refills happened.
	started.waitFor(t, 6)

	// An operator restart is not a failed start: the station reads startFails
	// as the crash signal, so it must stay 0 here.
	snap, ok := jm.ServiceSnapshot("svc")
	require.True(t, ok)
	for _, inst := range snap.Instances {
		assert.Zero(t, inst.StartFails, "instance %d", inst.Index)
	}
}

// TestRestartServiceInstancesRespawnsOnFailurePolicy is the regression test for
// the bug where restarting a running on_failure service (the policy every
// compose-imported service uses) cancelled every instance but never brought
// them back: an operator cancel exits with ReasonStopped, which on_failure does
// not count as a restartable failure. The operator's Restart is an explicit
// "cycle these instances", so the slots must refill regardless of policy.
func TestRestartServiceInstancesRespawnsOnFailurePolicy(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 2)
	task.Restart = model.RestartOnFailure
	jm.UpsertTask(task)

	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 2)

	require.NoError(t, jm.RestartServiceInstances("svc"))

	// Two instances cancelled and refilled; four starts total proves the
	// on_failure service came back rather than just stopping.
	started.waitFor(t, 4)
}

// TestServiceInstanceRefillsAfterManualStop is the regression test for the bug
// where `Stop` on a single service instance left the slot permanently empty.
// A service must self-heal: cancelling one instance must refill that same
// instance index.
func TestServiceInstanceRefillsAfterManualStop(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 2)
	jm.UpsertTask(task)

	// The gated executor keeps instances running until cancelled.
	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 2)

	djm.mu.RLock()
	require.Len(t, djm.tasks["svc"].active, 2, "both instances should be running")
	var targetRunID string
	for _, ar := range djm.tasks["svc"].active {
		if ar.Run.InstanceIndex == 0 {
			targetRunID = ar.Run.ID
			break
		}
	}
	djm.mu.RUnlock()
	require.NotEmpty(t, targetRunID, "instance index 0 must be active")

	require.NoError(t, jm.TerminateRun(targetRunID))

	// The cancelled run drains and the supervisor refills slot 0 — the third
	// start event marks that refill.
	started.waitFor(t, 3)

	djm.mu.RLock()
	defer djm.mu.RUnlock()

	assert.Len(t, djm.tasks["svc"].active, 2, "supervisor should refill instance 0")
	assert.True(t, djm.tasks["svc"].supervisor.IsLive(0), "instance index 0 should be live again")

	var refillRunID string
	for _, ar := range djm.tasks["svc"].active {
		if ar.Run.InstanceIndex == 0 {
			refillRunID = ar.Run.ID
			break
		}
	}
	assert.NotEqual(t, targetRunID, refillRunID, "a fresh run should occupy instance 0")
}

// TestRestartAttemptsIncrementOnQuickExit verifies that the per-instance
// restart-attempt counter advances on every short-lived exit. The state
// itself lives on the supervisor; this exercise pins the integration with
// the manager's run-completion path.
func TestRestartAttemptsIncrementOnQuickExit(t *testing.T) {
	djm, exec, eb := newTestManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 1)
	task.RestartDelay = new(30 * time.Millisecond)
	// Pin the healthy bar high and the FATAL budget out of reach so every quick
	// exit stays a "fast failure": the backoff counter (the subject here) climbs
	// without the instance going FATAL and halting the climb.
	task.HealthyAfter = new(time.Hour)
	task.RestartAttempts = new(1_000_000)
	jm.UpsertTask(task)

	// Each instance run exits quickly with failure; well under the healthy_after
	// threshold so the counter must keep climbing.
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(
		&executor.ExecuteResult{ExitCode: 1}, 5*time.Millisecond,
	)

	// Three starts = initial + two restarts, so the attempt counter must have
	// advanced past one by the time the third start fires.
	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 3)

	djm.mu.RLock()
	attempts := djm.tasks["svc"].supervisor.Attempts(0)
	djm.mu.RUnlock()

	assert.Greater(t, attempts, 1,
		"counter should accumulate across multiple quick exits, got %d", attempts)
}

func TestServiceRollupState(t *testing.T) {
	cases := []struct {
		name    string
		stopped bool
		counts  slotCounts
		want    string
	}{
		{"operator stop wins", true, slotCounts{exited: 2, failedExits: 1}, model.ServiceStopped},
		{"all up", false, slotCounts{running: 2}, model.ServiceRunning},
		{"one exited, one up", false, slotCounts{running: 1, exited: 1}, model.ServiceDegraded},
		{"one exited, one restarting", false, slotCounts{exited: 1}, model.ServiceDegraded},
		{"all exited cleanly", false, slotCounts{exited: 2}, model.ServiceStopped},
		{"all exited, one failed", false, slotCounts{exited: 2, failedExits: 1}, model.ServiceFatal},
		{"all gave up", false, slotCounts{fatal: 2}, model.ServiceFatal},
		{"gave up and exited cleanly", false, slotCounts{fatal: 1, exited: 1}, model.ServiceFatal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, serviceRollupState(tc.stopped, tc.counts, 2))
		})
	}
}

// TestServiceSnapshotNoRestartPending: an instance its restart policy won't
// respawn (never, or on_failure after a clean exit) must report as down until
// started, not as "restarting" forever. The service as a whole reads stopped
// after a clean exit and fatal after a failed one, never degraded (which means
// a respawn is coming). Start brings it back.
func TestServiceSnapshotNoRestartPending(t *testing.T) {
	cases := []struct {
		name     string
		restart  model.RestartPolicy
		exitCode int
		state    string
	}{
		{"never", model.RestartNever, 0, model.ServiceStopped},
		{"never after a failure", model.RestartNever, 1, model.ServiceFatal},
		{"on_failure after a clean exit", model.RestartOnFailure, 0, model.ServiceStopped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exec := new(testutil.MockExecutor)
			eb := events.NewEventBus()
			jm := NewTaskManager(exec, eb, time.Now)
			defer jm.Shutdown()

			task := serviceTask("oneshot", 1)
			task.Restart = tc.restart
			jm.UpsertTask(task)
			var execCalls atomic.Int64
			exec.On("Execute", mock.Anything, task, mock.Anything).
				Run(func(mock.Arguments) { execCalls.Add(1) }).
				Return(&executor.ExecuteResult{ExitCode: tc.exitCode}, time.Millisecond)

			ended := watchCompletions(eb)
			require.NoError(t, jm.StartServiceInstances("oneshot", model.TriggeredByService))
			ended.waitFor(t, 1)

			snap, ok := jm.ServiceSnapshot("oneshot")
			require.True(t, ok)
			require.Len(t, snap.Instances, 1)
			assert.Equal(t, model.ServiceInstanceStopped, snap.Instances[0].State)
			assert.Equal(t, tc.state, snap.State)
			assert.Equal(t, int64(1), execCalls.Load(), "nothing respawns it")

			require.NoError(t, jm.StartService("oneshot"))
			ended.waitFor(t, 2)
			assert.Equal(t, int64(2), execCalls.Load(), "Start brings it back")

			require.NoError(t, jm.RestartServiceInstances("oneshot"))
			ended.waitFor(t, 3)
			assert.Equal(t, int64(3), execCalls.Load(), "Restart brings it back too")
		})
	}
}

func TestStartAndRestartExitedServicePublishTasksChanged(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	task := serviceTask("oneshot", 1)
	task.Restart = model.RestartNever
	jm.UpsertTask(task)

	var changed atomic.Int32
	eb.Subscribe(events.EventTasksChanged, func(events.Event) { changed.Add(1) })
	exec.On("Execute", mock.Anything, task, mock.Anything).
		Return(&executor.ExecuteResult{ExitCode: 0}, time.Millisecond)

	ended := watchCompletions(eb)
	require.NoError(t, jm.StartServiceInstances("oneshot", model.TriggeredByService))
	ended.waitFor(t, 1)
	snap, ok := jm.ServiceSnapshot("oneshot")
	require.True(t, ok)
	require.Equal(t, model.ServiceStopped, snap.State)
	assert.Zero(t, changed.Load())

	// Start and Restart both revive a service whose slot exited cleanly; each
	// changes TaskResponse.ServiceStopped back to false, so dashboards must be
	// told to refetch /api/tasks.
	require.NoError(t, jm.StartService("oneshot"))
	ended.waitFor(t, 2)
	assert.Equal(t, int32(1), changed.Load(), "Start on an exited service publishes tasks.changed")

	snap, ok = jm.ServiceSnapshot("oneshot")
	require.True(t, ok)
	require.Equal(t, model.ServiceStopped, snap.State)
	require.NoError(t, jm.RestartServiceInstances("oneshot"))
	ended.waitFor(t, 3)
	assert.Equal(t, int32(2), changed.Load(), "Restart on an exited service publishes tasks.changed")
}

func TestTriggerRunWithOptionsRefusesStoppedService(t *testing.T) {
	jm, exec, _ := newTestManager(t)
	task := serviceTask("svc", 1)
	jm.UpsertTask(task)
	require.NoError(t, jm.StopService("svc"))

	_, err := jm.TriggerRunWithOptions("svc", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.ErrorIs(t, err, ErrServiceStopped)
	exec.AssertNotCalled(t, "Execute", mock.Anything, mock.Anything, mock.Anything)
}

func TestRecordRunOutcomeConcurrentSnapshot(t *testing.T) {
	djm, exec, eb := newGatedManager(t)
	djm.UpsertTask(testTask("race-snap", model.PolicySkip, 1))

	done := watchCompletions(eb)
	_, err := djm.TriggerRunWithOptions("race-snap", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	stop := make(chan struct{})
	snapDone := make(chan struct{})
	go func() {
		defer close(snapDone)
		for {
			select {
			case <-stop:
				return
			default:
				djm.GetActiveRuns("race-snap")
				djm.ServiceSnapshot("race-snap")
			}
		}
	}()

	exec.ReleaseAll()
	done.waitFor(t, 1)
	close(stop)
	<-snapDone
}

// TestRetireRunMarksExitedInTheSameLock: the slot's exited flag must be set by
// the call that frees the slot. Setting it in a second critical section let a
// Start that reserved the slot in between have its new live run flagged exited.
func TestRetireRunMarksExitedInTheSameLock(t *testing.T) {
	jm, _, _ := newTestManager(t)
	task := serviceTask("oneshot", 1)
	task.Restart = model.RestartNever
	jm.UpsertTask(task)

	jm.mu.Lock()
	ts := jm.tasks["oneshot"]
	idx, err := ts.supervisor.Reserve(nil)
	require.NoError(t, err)
	run := &model.Run{ID: "01RUN", TaskName: "oneshot", InstanceIndex: idx}
	ts.active = append(ts.active, &ActiveRun{Run: run})
	jm.mu.Unlock()

	jm.retireRun(task, run, time.Second, model.ReasonSuccess, 0)

	jm.mu.Lock()
	defer jm.mu.Unlock()
	assert.True(t, ts.supervisor.IsExited(idx))
	assert.False(t, ts.supervisor.IsExitFailed(idx))
}

// TestServiceFatalAfterStartRetries is the bug-first guard for B3: a service
// that can never stay up must reach a loud terminal FATAL state instead of
// flapping forever (which is what happens without restart_attempts). It asserts
// the supervisor gives up after restart_attempts+1 fast failures, stops refilling,
// records the give-up as a start_failed run, and fires a single service.fatal
// event — then an operator restart re-attempts with a fresh budget.
func TestServiceFatalAfterStartRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		var (
			mu          sync.Mutex
			fatalEvents []events.ServiceFatalEvent
			startFailed int
		)
		eb.SubscribeAll(func(e events.Event) {
			mu.Lock()
			defer mu.Unlock()
			switch d := e.Data.(type) {
			case events.ServiceFatalEvent:
				fatalEvents = append(fatalEvents, d)
			case events.RunEvent:
				if d.Run != nil && d.Run.EndReason != nil && *d.Run.EndReason == model.ReasonStartFailed {
					startFailed++
				}
			}
		})

		task := serviceTask("flapper", 1)
		task.RestartAttempts = new(2)
		task.HealthyAfter = new(2 * time.Second) // every quick exit is a "fast failure"
		task.RestartDelay = new(time.Millisecond)
		jm.UpsertTask(task)

		// Each run fails fast, well under healthy_after. Count executions via an
		// atomic counter: reading testify's exec.Calls slice directly races with the
		// restart goroutine appending to it inside MethodCalled.
		var execCalls atomic.Int64
		exec.On("Execute", mock.Anything, task, mock.Anything).
			Run(func(mock.Arguments) { execCalls.Add(1) }).
			Return(&executor.ExecuteResult{ExitCode: 1}, 5*time.Millisecond)

		require.NoError(t, jm.StartServiceInstances("flapper", model.TriggeredByService))

		time.Sleep(time.Minute)
		djm := jm.(*defaultTaskManager)
		djm.mu.RLock()
		fatal := djm.tasks["flapper"].supervisor.IsFatal(0)
		djm.mu.RUnlock()
		require.True(t, fatal, "service must reach FATAL, not flap forever")

		djm.mu.RLock()
		active := len(djm.tasks["flapper"].active)
		djm.mu.RUnlock()
		assert.Equal(t, 0, active, "a FATAL service holds no live instances")

		// The FATAL state must surface in the station snapshot, not masquerade as
		// "degraded" (which would tell the station the daemon is still retrying).
		snap, ok := djm.ServiceSnapshot("flapper")
		require.True(t, ok)
		assert.Equal(t, model.ServiceFatal, snap.State)
		assert.Equal(t, 0, snap.RunningInstances)
		require.Len(t, snap.Instances, 1)
		assert.Equal(t, model.ServiceInstanceFatal, snap.Instances[0].State)
		assert.Equal(t, 3, snap.Instances[0].StartFails, "the UI says how many starts failed")
		if assert.NotNil(t, snap.Instances[0].LastExitCode) {
			assert.Equal(t, 1, *snap.Instances[0].LastExitCode, "and with which exit code")
		}

		callsAtFatal := execCalls.Load()
		assert.Equal(t, int64(3), callsAtFatal, "restart_attempts=2 → 3 fast failures, then give up")
		time.Sleep(time.Hour)
		assert.Equal(t, callsAtFatal, execCalls.Load(), "no restarts after FATAL")

		mu.Lock()
		require.Len(t, fatalEvents, 1, "exactly one service.fatal event")
		assert.Equal(t, "flapper", fatalEvents[0].TaskName)
		assert.Equal(t, 0, fatalEvents[0].InstanceIndex)
		assert.Equal(t, 3, fatalEvents[0].Attempts)
		assert.Equal(t, 1, fatalEvents[0].LastExitCode)
		assert.Equal(t, 1, startFailed, "the give-up is recorded as a start_failed run row")
		mu.Unlock()

		// An operator restart clears FATAL and re-attempts with a fresh budget.
		require.NoError(t, jm.RestartServiceInstances("flapper"))
		synctest.Wait()
		assert.Greater(t, execCalls.Load(), callsAtFatal, "restart must re-attempt a FATAL service")
	})
}

func TestRestartServiceInstancesRejectsNonService(t *testing.T) {
	djm, _, _ := newTestManager(t)
	jm := TaskManager(djm)

	jm.UpsertTask(&model.Task{
		Name:          "cron-job",
		Run:           "echo hi",
		MaxConcurrent: 1,
		OnOverlap:     model.PolicySkip,
	})

	err := jm.RestartServiceInstances("cron-job")
	require.ErrorContains(t, err, "not a service")
}

// TestAutostartFalseBootsStopped proves an autostart=false service stays at
// zero instances when the boot path calls StartServiceInstances, while an
// autostart=true sibling comes up — and that an explicit Restart starts the
// stopped one on demand.
func TestAutostartFalseBootsStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		manual := serviceTask("manual", 1)
		manual.Autostart = false
		auto := serviceTask("auto", 1)

		jm.UpsertTask(manual)
		jm.UpsertTask(auto)

		exec.On("Execute", mock.Anything, manual, mock.Anything).Return(
			&executor.ExecuteResult{ExitCode: -1, Stopped: true}, 200*time.Millisecond,
		)
		exec.On("Execute", mock.Anything, auto, mock.Anything).Return(
			&executor.ExecuteResult{ExitCode: -1, Stopped: true}, 200*time.Millisecond,
		)

		// Boot: the daemon calls StartServiceInstances for every service.
		require.NoError(t, jm.StartServiceInstances("manual", model.TriggeredByService))
		require.NoError(t, jm.StartServiceInstances("auto", model.TriggeredByService))
		synctest.Wait()

		djm := jm.(*defaultTaskManager)
		djm.mu.RLock()
		manualActive := len(djm.tasks["manual"].active)
		autoActive := len(djm.tasks["auto"].active)
		djm.mu.RUnlock()
		assert.Equal(t, 0, manualActive, "autostart=false service must not start at boot")
		assert.Equal(t, 1, autoActive, "autostart=true service starts at boot")

		// Operator starts the manual service explicitly.
		require.NoError(t, jm.RestartServiceInstances("manual"))
		synctest.Wait()

		djm.mu.RLock()
		manualActive = len(djm.tasks["manual"].active)
		djm.mu.RUnlock()
		assert.Equal(t, 1, manualActive, "Restart starts an autostart=false service on demand")
	})
}

// TestStopServiceHaltsRestarts verifies that operator-initiated Stop prevents
// the supervisor from refilling instance slots until Restart is called.
func TestStopServiceHaltsRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, _, eb := newGatedManager(t)
		jm := TaskManager(djm)

		task := serviceTask("svc", 2)
		jm.UpsertTask(task)

		started := watchRuns(eb, events.EventRunStarted)
		done := watchCompletions(eb)
		require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 2)

		require.NoError(t, jm.StopService("svc"))

		// Stop cancels both instances; once they exit, the supervisor must not
		// refill them while the stop flag is set.
		done.waitFor(t, 2)
		live := func() int {
			djm.mu.RLock()
			defer djm.mu.RUnlock()
			return len(djm.tasks["svc"].active)
		}
		time.Sleep(time.Hour)
		assert.Zero(t, live(), "no instances should be live after Stop")

		// Restart clears the flag and brings instances back.
		require.NoError(t, jm.RestartServiceInstances("svc"))
		synctest.Wait()
		assert.Equal(t, 2, live(), "Restart should bring instances back")
	})
}

// TestRecycleServiceInstances_LeavesStoppedServiceStopped is the regression
// test for a reload recycling a service the operator stopped: reload adds/
// changes/removes tasks live, it is never a restart, so it must not revive a
// service the operator explicitly stopped. Only an operator/station-initiated
// RestartServiceInstances may clear that flag.
func TestRecycleServiceInstances_LeavesStoppedServiceStopped(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 2)
	jm.UpsertTask(task)

	started := watchRuns(eb, events.EventRunStarted)
	done := watchCompletions(eb)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 2)

	require.NoError(t, jm.StopService("svc"))
	done.waitFor(t, 2)

	// A reload picks up a definition change (e.g. a new command) for this
	// still-stopped service.
	require.NoError(t, jm.RecycleServiceInstances("svc"))

	djm.mu.RLock()
	stillStopped := djm.tasks["svc"].supervisor.IsStopped()
	active := len(djm.tasks["svc"].active)
	djm.mu.RUnlock()
	assert.True(t, stillStopped, "reload must not clear an operator stop")
	assert.Equal(t, 0, active, "a reload-recycled stopped service must stay at zero instances")
}

// TestRecycleServiceInstances_LeavesAutostartFalseStopped is the sibling case:
// a service that never started because Autostart is false must not be
// force-started just because reload picked up a change to its definition.
func TestRecycleServiceInstances_LeavesAutostartFalseStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, _, _ := newTestManager(t)
		jm := TaskManager(djm)

		task := serviceTask("manual", 1)
		task.Autostart = false
		jm.UpsertTask(task)

		require.NoError(t, jm.RecycleServiceInstances("manual"))
		synctest.Wait()

		djm.mu.RLock()
		active := len(djm.tasks["manual"].active)
		djm.mu.RUnlock()
		assert.Equal(t, 0, active, "reload must not start an autostart=false service")
	})
}

// TestRecycleServiceInstances_CancelsRunningInstances proves the positive case
// still works: a running service's instances are cancelled and refilled so a
// genuine command or env change takes effect.
func TestRecycleServiceInstances_CancelsRunningInstances(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)

	task := serviceTask("svc", 3)
	jm.UpsertTask(task)

	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 3)

	edited := *task
	edited.Run = "echo changed"
	jm.UpsertTask(&edited)
	require.NoError(t, jm.RecycleServiceInstances("svc"))

	// Each of the three instances is cancelled and refilled; six starts total
	// proves the refills happened.
	started.waitFor(t, 6)
}

// TestServiceRestartPolicyEditAppliesToRunningInstance: a reload that only
// changes restart policy does not recycle the service (see
// TestReconcile_ServiceChangeRecyclesOnlyWhenTheProcessIsAffected), so the
// instance already running must be judged by the policy now in force when it
// exits, not by the one it was spawned under.
func TestServiceRestartPolicyEditAppliesToRunningInstance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, exec, eb := newGatedManager(t)

		task := serviceTask("svc", 1)
		djm.UpsertTask(task)

		started := watchRuns(eb, events.EventRunStarted)
		done := watchCompletions(eb)
		require.NoError(t, djm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 1)

		edited := *task
		edited.Restart = model.RestartNever
		djm.UpsertTask(&edited)

		exec.ReleaseAll()
		done.waitFor(t, 1)

		time.Sleep(time.Hour)
		assert.Equal(t, 1, exec.Calls(), "restart = never now in force: the exited instance must stay down")
	})
}

// TestServiceCleanExitBeforeHealthyGoesFatal: a service that daemonizes exits 0
// at once, and restart = "always" used to bring it back forever with nothing to
// say why. An exit 0 before healthy_after is a failed start, like a crash.
func TestServiceCleanExitBeforeHealthyGoesFatal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		jm := NewTaskManager(exec, events.NewEventBus(), time.Now)
		defer jm.Shutdown()

		task := serviceTask("daemonizer", 1)
		task.RestartAttempts = new(2)
		task.HealthyAfter = new(2 * time.Second)
		jm.UpsertTask(task)

		var execCalls atomic.Int64
		exec.On("Execute", mock.Anything, task, mock.Anything).
			Run(func(mock.Arguments) { execCalls.Add(1) }).
			Return(&executor.ExecuteResult{ExitCode: 0}, 5*time.Millisecond)

		require.NoError(t, jm.StartServiceInstances("daemonizer", model.TriggeredByService))

		time.Sleep(time.Minute)
		djm := jm.(*defaultTaskManager)
		djm.mu.RLock()
		defer djm.mu.RUnlock()
		require.True(t, djm.tasks["daemonizer"].supervisor.IsFatal(0), "a service that keeps exiting 0 at once must reach FATAL")
		assert.Equal(t, int64(3), execCalls.Load())
	})
}

// healthy_after = 0 is healthy at once, so quick exits never add up to FATAL. A
// process that never started was not healthy even then.
func TestServiceZeroHealthyAfter(t *testing.T) {
	const starts = 6 // past the restart_attempts budget of 2
	for name, tc := range map[string]struct {
		result    executor.ExecuteResult
		wantFatal bool
	}{
		"quick failure keeps restarting": {executor.ExecuteResult{ExitCode: 1, StdoutLines: new(int64(0))}, false},
		"never started goes fatal":       {executor.ExecuteResult{ExitCode: -1, Error: errors.New("no such directory")}, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				exec := new(testutil.MockExecutor)
				jm := NewTaskManager(exec, events.NewEventBus(), time.Now)
				defer jm.Shutdown()
				task := serviceTask("svc", 1)
				task.RestartAttempts = new(2)
				task.HealthyAfter = new(time.Duration(0))
				jm.UpsertTask(task)

				var calls atomic.Int64
				exec.On("Execute", mock.Anything, task, mock.Anything).
					Run(func(mock.Arguments) { calls.Add(1) }).
					Return(&tc.result, time.Millisecond)
				require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))

				djm := jm.(*defaultTaskManager)
				time.Sleep(time.Second)
				djm.mu.RLock()
				defer djm.mu.RUnlock()
				assert.Equal(t, tc.wantFatal, djm.tasks["svc"].supervisor.IsFatal(0))
				assert.Equal(t, tc.wantFatal, calls.Load() < starts)
			})
		})
	}
}

// A reload can remove a service, or scale it below an instance, while that
// instance's restart waits out the delay; the restart must then stand down
// instead of failing with "task not found" or "out of range".
func TestOwesRestart(t *testing.T) {
	djm, _, _ := newTestManager(t)
	djm.UpsertTask(serviceTask("svc", 2))
	assert.True(t, djm.owesRestart("svc", &model.Run{InstanceIndex: 1}))

	djm.UpsertTask(serviceTask("svc", 1))
	assert.True(t, djm.owesRestart("svc", &model.Run{InstanceIndex: 0}))
	assert.False(t, djm.owesRestart("svc", &model.Run{InstanceIndex: 1}))

	djm.RemoveTask("svc")
	assert.False(t, djm.owesRestart("svc", &model.Run{InstanceIndex: 0}))
}

// StartService is what a service:apply ends in, and Station repeats the apply on
// every reconnect: only instances the new definition replaces may be touched.
func TestStartServiceReconcilesInstances(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, exec, _ := newGatedManager(t)
		defer djm.Shutdown()
		runs := func() map[int]string {
			synctest.Wait()
			djm.mu.RLock()
			defer djm.mu.RUnlock()
			out := map[int]string{}
			for _, ar := range djm.tasks["svc"].active {
				out[ar.Run.InstanceIndex] = ar.Run.ID
			}
			return out
		}
		apply := func(mutate func(*model.Task)) map[int]string {
			task := serviceTask("svc", 3)
			mutate(task)
			djm.UpsertTask(task)
			require.NoError(t, djm.StartService("svc"))
			return runs()
		}

		first := apply(func(*model.Task) {})
		require.Len(t, first, 3)
		assert.Equal(t, first, apply(func(t *model.Task) { t.Env, t.Restart = map[string]string{}, model.RestartOnFailure }),
			"an apply that changes nothing the process sees must restart nothing")

		down := apply(func(t *model.Task) { t.Instances = 1 })
		assert.Equal(t, map[int]string{0: first[0]}, down, "only the surplus instances stop")

		up := apply(func(t *model.Task) { t.Instances = 2 })
		assert.Len(t, up, 2)
		assert.Equal(t, first[0], up[0])

		calls := exec.Calls()
		edited := apply(func(t *model.Task) { t.Instances, t.Env = 2, map[string]string{"A": "1"} })
		assert.Len(t, edited, 2)
		assert.Equal(t, calls+2, exec.Calls())
		assert.NotEqual(t, up[0], edited[0])
		assert.NotEqual(t, up[1], edited[1])
	})
}

// Lowering `instances` recycles the service, and the slots that no longer exist
// must go quietly: an error in the daemon log reads like a broken reload.
func TestFewerInstancesLogsNoFailedRestart(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	synctest.Test(t, func(t *testing.T) {
		djm, _, eb := newGatedManager(t)
		djm.UpsertTask(serviceTask("svc", 3))
		started := watchRuns(eb, events.EventRunStarted)
		require.NoError(t, djm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 3)

		djm.UpsertTask(serviceTask("svc", 1))
		require.NoError(t, djm.RestartServiceInstances("svc"))
		time.Sleep(time.Hour)
	})
	assert.NotContains(t, logs.String(), "Restart failed")
}
