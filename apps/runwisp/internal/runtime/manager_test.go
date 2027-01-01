// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/fakeclock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func testTask(name string, policy model.ConcurrencyPolicy, limit int) *model.Task {
	return &model.Task{
		Name:          name,
		MaxConcurrent: limit,
		OnOverlap:     policy,
	}
}

func TestUpsertTask(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	task := testTask("task1", model.PolicyQueue, model.DefaultMaxConcurrent)
	jm.UpsertTask(task)

	djm := jm.(*defaultTaskManager)
	assert.Contains(t, djm.tasks, "task1")
	assert.NotNil(t, djm.tasks["task1"].cond)
}

func TestTriggerRunBasic(t *testing.T) {
	jm, exec, eb := newTestManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	done := watchCompletions(eb)
	run, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	assert.NotNil(t, run)

	done.waitFor(t, 1)
	exec.AssertExpectations(t)
}

// TestTerminalEventCarriesLogPath: notify reads the failed run's output tail
// from the terminal event's LogPath (notifications only map run.started and
// terminal events, never run.updated). The terminal event used to carry no
// path, so every failure notification went out without its output excerpt.
func TestTerminalEventCarriesLogPath(t *testing.T) {
	jm, exec, eb := newTestManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 1, LogPath: "/logs/task1/run.log"})

	got := make(chan string, 1)
	eb.Subscribe(events.EventRunFailed, func(e events.Event) {
		if re, ok := e.Data.(events.RunEvent); ok {
			got <- re.LogPath
		}
	})
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)

	p := await.Recv(t, got, 5*time.Second, "no terminal event")
	assert.Equal(t, "/logs/task1/run.log", p)
}

func TestTriggerRunResolvesAndPersistsParams(t *testing.T) {
	jm, exec, eb := newTestManager(t)

	dest := "/backups"
	task := testTask("task1", model.PolicySkip, 1)
	task.Parameters = []model.TaskParam{
		{Kind: model.ParamArg, Key: "source", Required: true},
		{Kind: model.ParamArg, Key: "dest", Default: &dest},
		{Kind: model.ParamFlag, Key: "--force"},
	}
	jm.UpsertTask(task)

	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	source := "/data"
	done := watchCompletions(eb)
	run, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
		Params:      map[string]*string{"source": &source},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"source":  "/data",
		"dest":    "/backups",
		"--force": "false",
	}, run.Params)

	done.waitFor(t, 1)
}

func TestPolicySkip(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	// First run holds the only slot until the test releases it.
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	exec.WaitStarted(t)

	// Second run should skip and persist with end_reason="skipped" — the skip
	// policy is working as intended, so it must not pose as a failure to
	// retries, notifications, or stats.
	run2, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.Error(t, err)
	assert.Equal(t, "task already running, skipping (policy: skip)", err.Error())
	assert.Equal(t, model.PhaseEnded, run2.Status)
	assert.Equal(t, new(model.ReasonSkipped), run2.EndReason)
	assert.Equal(t, -1, run2.ExitCode())
	assert.False(t, run2.IsRetryable(), "skipped runs must not be flagged as retryable")
}

// TestPolicySkipPublishesTerminalEvent is the regression test for skipped runs
// being invisible to the live UI: the skip persists with end_reason="skipped"
// but, without a terminal event, an SSE subscriber sees the run stuck in
// pending until a page reload re-queries storage. The skip must publish
// EventRunFailed (the same terminal transition queue_full and start_failed
// already rely on) so the UI advances it live. ReasonSkipped is mapped to
// "not a notification" in bridge.go, so this rings no bell.
func TestPolicySkipPublishesTerminalEvent(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	// Subscribe before triggering so we never race the publish.
	failed := watchRuns(eb, events.EventRunFailed)

	// First run holds the only slot until cleanup releases it.
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	// Overlapping second run is skipped: it must emit a terminal failed event.
	_, err = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.Error(t, err)

	failed.waitFor(t, 1)
	skipped := failed.snapshot()[0]
	require.NotNil(t, skipped.EndReason)
	assert.Equal(t, model.ReasonSkipped, *skipped.EndReason,
		"the terminal event must carry the skip reason so the UI shows it skipped, not failed")
	assert.Equal(t, model.PhaseEnded, skipped.Status)
}

func TestPolicyQueue(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	task := testTask("task1", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	done := watchCompletions(eb)

	// First run holds the only slot.
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	exec.WaitStarted(t)

	// Second run should queue behind it.
	run2, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	assert.Equal(t, model.PhasePending, run2.Status)

	// Release: first finishes, second dequeues and runs. Both must execute.
	exec.ReleaseAll()
	done.waitFor(t, 2)
	assert.Equal(t, 2, exec.Calls())
}

// TestPolicyQueueDropsAtCap exercises the max_queued bound: once the
// pending queue holds max_queued runs, the next firing is recorded with
// end_reason = "queue_full" rather than growing the queue without bound.
func TestPolicyQueueDropsAtCap(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicyQueue, 1)
	task.MaxQueued = new(1)
	jm.UpsertTask(task)

	first, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	require.Equal(t, model.PhasePending, first.Status)
	// Once first is executing it holds the slot and the queue is empty.
	exec.WaitStarted(t)

	// Second firing occupies the queue (fills max_queued = 1).
	queued, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	require.Equal(t, model.PhasePending, queued.Status)

	// Third firing trips max_queued and is dropped immediately.
	dropped, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.Error(t, err, "third firing should be rejected")
	assert.Contains(t, err.Error(), "queue full")
	assert.Equal(t, model.PhaseEnded, dropped.Status)
	require.NotNil(t, dropped.EndReason)
	assert.Equal(t, model.ReasonQueueFull, *dropped.EndReason)
}

// TestPolicyQueueZeroMaxQueuedDropsOverlap pins max_queued = 0: no run waits
// in line, so a firing that finds every slot busy is recorded as queue_full
// right away instead of queueing behind an unbounded (or default) cap.
func TestPolicyQueueZeroMaxQueuedDropsOverlap(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicyQueue, 1)
	task.MaxQueued = new(0)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	dropped, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.Error(t, err, "an overlapping firing must not queue when max_queued = 0")
	assert.Equal(t, model.PhaseEnded, dropped.Status)
	require.NotNil(t, dropped.EndReason)
	assert.Equal(t, model.ReasonQueueFull, *dropped.EndReason)
}

func TestPolicyKill(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	task := testTask("task1", model.PolicyKill, 1)
	jm.UpsertTask(task)

	done := watchCompletions(eb)

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	exec.WaitStarted(t) // run1 holds the slot

	// Second run should terminate the first, then take the slot.
	_, err = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)

	// run1 is cancelled by the terminate; release so run2 finishes too.
	exec.ReleaseAll()
	done.waitFor(t, 2)
	assert.Equal(t, 2, exec.Calls())
}

// TestEvaluateConcurrency_QueuePreservesFIFOWhenSlotFree pins the FIFO fix: in
// the window after a slot frees but before the drain loop picks up the queue, a
// fresh trigger must join the back of the queue rather than start ahead of runs
// already waiting.
func TestEvaluateConcurrency_QueuePreservesFIFOWhenSlotFree(t *testing.T) {
	m := &defaultTaskManager{}
	ts := &taskState{
		task:  testTask("t", model.PolicyQueue, 2),
		cond:  sync.NewCond(&sync.Mutex{}),
		queue: []*model.Run{{ID: "queued-1"}}, // one run already waiting
	}

	// A slot is free (0 active < limit 2), but the queue is non-empty.
	action, err := m.evaluateConcurrency(ts, &model.Run{ID: "new"}, 2)
	require.NoError(t, err)
	assert.Equal(t, actionQueued, action, "a free slot must not let a new trigger jump the queue")
	require.Len(t, ts.queue, 2)
	assert.Equal(t, "queued-1", ts.queue[0].ID, "the existing queued run stays at the head")
	assert.Equal(t, "new", ts.queue[1].ID, "the new trigger goes to the back")
}

// TestEvaluateConcurrency_TerminateSkipsAlreadyCancelled pins the terminate fix:
// re-cancelling an already-dying run let the live run set grow past the limit
// under rapid triggers. Each new trigger must cancel a distinct not-yet-cancelled
// victim instead.
func TestEvaluateConcurrency_TerminateSkipsAlreadyCancelled(t *testing.T) {
	m := &defaultTaskManager{}
	var r1cancels, r2cancels int
	r1 := &ActiveRun{Run: &model.Run{ID: "r1"}, Cancel: func() { r1cancels++ }, cancelled: true}
	r2 := &ActiveRun{Run: &model.Run{ID: "r2"}, Cancel: func() { r2cancels++ }}
	ts := &taskState{
		task:   testTask("t", model.PolicyKill, 1),
		active: []*ActiveRun{r1, r2},
	}

	action, err := m.evaluateConcurrency(ts, &model.Run{ID: "r3"}, 1)
	require.NoError(t, err)
	assert.Equal(t, actionStart, action)
	assert.Equal(t, 0, r1cancels, "an already-cancelled run must not be re-cancelled")
	assert.Equal(t, 1, r2cancels, "the live run is terminated to make room for the new one")
	assert.True(t, r2.cancelled, "the terminated run must be latched so a later trigger skips it")
}

// TestEvaluateConcurrency_TerminateOnlyExcessAboveLimit pins that with
// max_concurrent > 1, a kill-policy trigger cancels only enough live runs to
// bring the live set back to the limit — it must NOT count already-cancelled
// (still-draining) runs toward the cancel budget, or a slow-draining victim
// inflates the budget and over-kills healthy live runs.
func TestEvaluateConcurrency_TerminateOnlyExcessAboveLimit(t *testing.T) {
	m := &defaultTaskManager{}
	var r2cancels, r3cancels int
	// r1 was cancelled by a previous trigger and is still draining.
	r1 := &ActiveRun{Run: &model.Run{ID: "r1"}, Cancel: func() {}, cancelled: true}
	r2 := &ActiveRun{Run: &model.Run{ID: "r2"}, Cancel: func() { r2cancels++ }}
	r3 := &ActiveRun{Run: &model.Run{ID: "r3"}, Cancel: func() { r3cancels++ }}
	ts := &taskState{
		task:   testTask("t", model.PolicyKill, 2),
		active: []*ActiveRun{r1, r2, r3},
	}

	// Live set is {r2, r3} = 2 (at the limit). Adding r4 needs exactly one
	// live victim cancelled so the live set stays at 2 ({r3, r4}).
	action, err := m.evaluateConcurrency(ts, &model.Run{ID: "r4"}, 2)
	require.NoError(t, err)
	assert.Equal(t, actionStart, action)
	assert.Equal(t, 1, r2cancels+r3cancels,
		"only one live run must be cancelled to stay at max_concurrent=2; the draining r1 must not inflate the cancel budget")
}

// TestGetActiveRunsReturnsRunSnapshot pins that GetActiveRuns hands out a copy of
// each Run, not the live pointer the execute goroutine concurrently mutates.
func TestGetActiveRunsReturnsRunSnapshot(t *testing.T) {
	jm, exec, _ := newGatedManager(t)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)
	t.Cleanup(jm.Shutdown)

	jm.mu.RLock()
	live := jm.tasks["task1"].active[0]
	jm.mu.RUnlock()

	snap := jm.GetActiveRuns("task1")
	require.Len(t, snap, 1)
	assert.NotSame(t, live.Run, snap[0].Run, "GetActiveRuns must return a Run copy, not the live pointer")
	assert.Equal(t, live.Run.ID, snap[0].Run.ID, "the copy must carry the same data")
}

func TestTerminateRun(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	done := watchCompletions(eb)
	run, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	assert.NoError(t, err)
	exec.WaitStarted(t)

	err = jm.TerminateRun(run.ID)
	assert.NoError(t, err)

	// Cancelling the run's context unblocks the gated executor; the run must
	// reach a terminal state.
	done.waitFor(t, 1)
}

func TestShutdown(t *testing.T) {
	exec := testutil.NewGateExecutor()
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	task := testTask("task1", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	// Shutdown must cancel the in-flight run and return without panicking.
	jm.Shutdown()
}

// TestTriggerRefusedAfterShutdown pins the invariant that no run may start once
// shutdown has begun. Without it a restart/retry that races Shutdown could
// append a run after Shutdown's single cancel pass, leaving its context live
// forever — an orphaned process and a drain that never completes. The gated
// service tests exercise the racing path; this one nails the contract directly.
func TestTriggerRefusedAfterShutdown(t *testing.T) {
	exec := testutil.NewGateExecutor()
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

	jm.Shutdown()

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.ErrorIs(t, err, ErrShuttingDown, "a trigger after shutdown must be refused, not started")
}

// TestShutdownDoesNotPromoteQueuedRun is the regression test for a graceful-
// shutdown bug: when Shutdown cancels the active run, the freed slot must not
// cause queueProcessLoop to promote a queued run. A run started after the
// single cancel pass would never have its context cancelled — an orphaned
// process and a drain that never completes. Shutdown is run with a watchdog so
// a regression fails fast with a clear message instead of hanging the suite.
func TestShutdownDoesNotPromoteQueuedRun(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t) // run holds the only slot; the gate keeps it in flight

	_, err = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err) // this run sits in the queue

	done := make(chan struct{})
	go func() {
		jm.Shutdown()
		close(done)
	}()

	await.Recv(t, done, 2*time.Second, "Shutdown hung: a queued run was promoted after the cancel pass and orphaned")

	assert.Equal(t, 1, exec.Calls(), "the queued run must not be promoted during shutdown")
}

// TestReloadDropReAddRevivesQueueTask is the regression test for Bug B: a
// reload that drops a task while a run is still draining, followed by a reload
// that re-adds it, must revive the task rather than leave it latched removed. If
// UpsertTask never cleared the removed flag (and the queue drain didn't restart),
// retiring the old run would delete the now-live task and a newly enqueued run
// would never drain. The test holds run1 in flight across the drop+re-add, then
// enqueues run2 and releases: both must complete and the task must survive.
func TestReloadDropReAddRevivesQueueTask(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	jm.UpsertTask(testTask("t", model.PolicyQueue, 1))

	// run1 takes the only slot and stays in flight on the gate.
	_, err := jm.TriggerRunWithOptions("t", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	// Reload #1 drops the task (run1 still draining), reload #2 re-adds it.
	jm.RemoveTask("t")
	jm.UpsertTask(testTask("t", model.PolicyQueue, 1))

	// A run enqueued against the revived task; the slot is still held by run1.
	_, err = jm.TriggerRunWithOptions("t", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)

	done := watchCompletions(eb)
	exec.ReleaseAll() // run1 retires; the revived task must survive and drain run2

	done.waitFor(t, 2)
	assert.Equal(t, 2, exec.Calls(), "the revived queue task must promote the enqueued run")

	jm.mu.Lock()
	_, ok := jm.tasks["t"]
	jm.mu.Unlock()
	assert.True(t, ok, "retiring the old run must not delete the revived task")
}

// TestQueueDrainLoopClearsFlagWhenTaskRemovedBeforeItStarts: the drain
// goroutine is spawned by UpsertTask but only runs once it wins m.mu. If the
// task is removed in that window, the loop must still clear queueDraining on
// its way out, or a later revive sees a drain that no longer exists and never
// respawns it (queued runs then sit forever).
func TestQueueDrainLoopClearsFlagWhenTaskRemovedBeforeItStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, _, _ := newGatedManager(t)

		jm.mu.Lock() // parks the drain goroutine until the removal below is done
		jm.upsertTaskLocked(testTask("t", model.PolicyQueue, 1))
		ts := jm.tasks["t"]
		ts.removed = true
		delete(jm.tasks, "t")
		jm.mu.Unlock()

		synctest.Wait()
		jm.mu.Lock()
		defer jm.mu.Unlock()
		require.False(t, ts.queueDraining, "the drain loop must clear queueDraining when it exits")
	})
}

// TestUpsertTask_ServiceBackAfterPlainTaskIsRunnable: reload 1 turns a service
// into a scheduled task, reload 2 makes it a service again. The supervisor left
// stopped by reload 1 must not outlive it, or the service never starts.
func TestUpsertTask_ServiceBackAfterPlainTaskIsRunnable(t *testing.T) {
	jm, _, _ := newGatedManager(t)

	jm.UpsertTask(serviceTask("svc", 1))
	require.NoError(t, jm.StopService("svc")) // what Reconciler.applyChanged does first
	plain := serviceTask("svc", 1)
	plain.Kind = model.KindTask
	jm.UpsertTask(plain)
	jm.UpsertTask(serviceTask("svc", 1))

	jm.mu.Lock()
	stopped := jm.tasks["svc"].supervisor.IsStopped()
	jm.mu.Unlock()
	assert.False(t, stopped, "a service revived from a plain task must start per Autostart")
}

// TestUpsertTask_RevivesServiceStoppedOnlyByRemoval guards against a reload
// race: RemoveTask stops a service's supervisor as mechanical bookkeeping and
// moves its taskState into removedTasks rather than deleting it outright when
// an instance hasn't retired yet. A reload that re-adds the same-named
// service before that instance retires must not leave the revived supervisor
// permanently stopped (StartServiceInstances silently no-ops on a stopped
// supervisor, so it would come back with zero live instances and no error).
func TestUpsertTask_RevivesServiceStoppedOnlyByRemoval(t *testing.T) {
	jm, exec, eb := newGatedManager(t)
	started := watchRuns(eb, events.EventRunStarted)

	jm.UpsertTask(serviceTask("svc", 1))
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 1) // the one instance is live; ts.active is non-empty

	// Reproduce RemoveTask's exact effect on a service whose instance hasn't
	// retired yet, without depending on real cancellation timing — which
	// would race the goroutine that finalizes the cancelled run (and, once
	// ts.active empties, deletes the taskState) against this same test
	// goroutine's next statement.
	jm.mu.Lock()
	ts := jm.tasks["svc"]
	require.NotNil(t, ts)
	delete(jm.tasks, "svc")
	ts.removed = true
	ts.supervisor.MarkStopped()
	ts.bookkeepingStop = true
	jm.removedTasks["svc"] = ts
	jm.mu.Unlock()

	jm.UpsertTask(serviceTask("svc", 1)) // reload #2 re-adds it before the old instance retires

	jm.mu.Lock()
	stillStopped := ts.supervisor.IsStopped()
	jm.mu.Unlock()
	assert.False(t, stillStopped,
		"revival must clear a stop RemoveTask itself set, not one the operator asked for — "+
			"leaving it set makes StartServiceInstances silently no-op forever")

	exec.ReleaseAll()
}

// TestEphemeralTaskReapedAfterRun is the regression test for Bug 7: a
// station-inline task is marked Ephemeral and never enters the TOML registry, so
// reconcile can never RemoveTask it. Its taskState (and, for PolicyQueue, its
// drain goroutine) must be reaped once its run retires, or every distinct
// dispatched name leaks a goroutine + state for the daemon's lifetime.
func TestEphemeralTaskReapedAfterRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, eb := newTestManager(t)

		task := testTask("station-adhoc", model.PolicyQueue, 1)
		task.Ephemeral = true
		jm.UpsertTask(task)

		exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

		done := watchCompletions(eb)
		_, err := jm.TriggerRunWithOptions("station-adhoc", TriggerRunOptions{TriggeredBy: model.TriggeredByStation})
		require.NoError(t, err)
		done.waitFor(t, 1)

		// The reap runs in retireRun, which may land just after the completion event.
		synctest.Wait()
		jm.mu.Lock()
		defer jm.mu.Unlock()
		require.NotContains(t, jm.tasks, "station-adhoc", "an ephemeral task must be reaped after its run retires")
	})
}

// TestTriggerRunReturnsIndependentSnapshot guards the contract that the run
// returned by TriggerRun is a snapshot, not the live pointer the execution
// goroutine mutates. A caller (e.g. the REST trigger handler) reads the
// returned run to build its response; sharing the live pointer would race the
// goroutine's Status write. After WaitStarted the live run is PhaseRunning, so
// a snapshot that still reads PhasePending proves the copy is independent — and
// this holds without -race, so plain CI catches a regression.
func TestTriggerRunReturnsIndependentSnapshot(t *testing.T) {
	jm, exec, _ := newGatedManager(t)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

	r, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t) // the execution goroutine has now set the live run to PhaseRunning

	assert.Equal(t, model.PhasePending, r.Status,
		"returned run must be an independent snapshot, unaffected by the run goroutine")
}

// stuckExecutor blocks Execute until its ForceKill closure runs, ignoring
// context cancellation. Used to drive the daemon-shutdown deadline path:
// the manager's per-task Cancel has no effect, so the only way out is the
// deadline-triggered ForceKill.
type stuckExecutor struct {
	testutil.NoExecutorHooks
	onStarted     func(runID string, proc *executor.Process)
	startedCh     chan struct{}
	forceKilledCh chan struct{}
	startOnce     sync.Once
	killOnce      sync.Once
}

func (s *stuckExecutor) SetOnProcessStarted(cb func(runID string, proc *executor.Process)) {
	s.onStarted = cb
}

func (s *stuckExecutor) Execute(_ context.Context, _ *model.Task, run *model.Run) *executor.ExecuteResult {
	released := make(chan struct{})
	if s.onStarted != nil {
		s.onStarted(run.ID, &executor.Process{ForceKill: func() {
			s.killOnce.Do(func() {
				close(s.forceKilledCh)
				close(released)
			})
		}})
	}
	s.startOnce.Do(func() { close(s.startedCh) })
	select {
	case <-released:
	case <-time.After(2 * time.Second):
	}
	return &executor.ExecuteResult{ExitCode: -1, Stopped: true}
}

// TestShutdownWithDeadlineMarksSurvivorsDaemonStopped verifies the daemon
// shutdown coordinator: when a run ignores context cancellation, the
// shutdown deadline must fire ForceKill and the surviving run must be
// recorded with end_reason = "daemon_stopped".
func TestShutdownWithDeadlineMarksSurvivorsDaemonStopped(t *testing.T) {
	exec := &stuckExecutor{
		startedCh:     make(chan struct{}),
		forceKilledCh: make(chan struct{}),
	}
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	var mu sync.Mutex
	var persisted []*model.Run
	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		persisted = append(persisted, run)
	})

	task := testTask("stuck", model.PolicySkip, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("stuck", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)

	await.Recv(t, exec.startedCh, time.Second, "executor never reached the running state")

	jm.ShutdownWithDeadline(50 * time.Millisecond)

	await.Recv(t, exec.forceKilledCh, time.Second, "ForceKill must have been invoked by the shutdown deadline")

	// ShutdownWithDeadline drains the persistence worker before returning (it
	// calls persistence.Shutdown after the execute goroutine's wg.Done), so the
	// daemon_stopped write has already been applied — no sleep required.

	mu.Lock()
	defer mu.Unlock()
	var sawDaemonStopped bool
	for _, r := range persisted {
		if r.EndReason != nil && *r.EndReason == model.ReasonDaemonStopped {
			sawDaemonStopped = true
			break
		}
	}
	assert.True(t, sawDaemonStopped, "shutdown survivor must be recorded with ReasonDaemonStopped")
}

// TestCancelTaskRuns_SignalsTasksAndLeavesServices: at shutdown the daemon
// signals cron runs at once while it stops services in dependency order, so
// CancelTaskRuns must stop a task's run without touching a running service.
func TestCancelTaskRuns_SignalsTasksAndLeavesServices(t *testing.T) {
	djm, _, eb := newGatedManager(t)
	jm := TaskManager(djm)
	jm.UpsertTask(serviceTask("svc", 1))
	jm.UpsertTask(testTask("job", model.PolicySkip, 1))

	started := watchRuns(eb, events.EventRunStarted)
	done := watchCompletions(eb)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	_, err := jm.TriggerRunWithOptions("job", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	started.waitFor(t, 2)

	jm.BeginShutdown()
	jm.CancelTaskRuns()

	done.waitFor(t, 1)
	done.mu.Lock()
	assert.Equal(t, "job", done.runs[0].TaskName)
	done.mu.Unlock()
	assert.Equal(t, 0, jm.GetActiveRunCount("job"))
	assert.Equal(t, 1, jm.GetActiveRunCount("svc"), "the service is left to StopService")
}

// TestShutdownUnblocksParkedDelay is the regression test for a shutdown
// deadlock. A goroutine parked in waitForDelay (retry, restart, or jittered
// dispatch) is tracked by m.wg, so the shutdown drain cannot complete until it
// exits. Before the fix waitForDelay watched persistence.Done(), which is only
// cancelled AFTER the drain — a circular wait that hung shutdown for the full
// remaining delay. The fix watches shutdownCtx, cancelled at the very start of
// ShutdownWithDeadline. A one-hour delay plus a watchdog proves the wait is
// interrupted promptly rather than slept through.
func TestShutdownUnblocksParkedDelay(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now).(*defaultTaskManager)

	// Park a goroutine in waitForDelay, tracked by wg exactly as the real
	// retry/restart/jitter paths track theirs.
	woke := make(chan bool, 1)
	jm.wg.Add(1)
	go func() {
		defer jm.wg.Done()
		woke <- jm.waitForDelay(time.Hour, nil)
	}()

	done := make(chan struct{})
	go func() {
		jm.Shutdown()
		close(done)
	}()

	await.Recv(t, done, 2*time.Second, "Shutdown hung: a goroutine parked in waitForDelay did not exit at shutdown start")

	got := await.Recv(t, woke, time.Second, "waitForDelay never returned")
	assert.False(t, got, "waitForDelay must report false (shutdown) rather than a fired timer")
}

// TestTriggerRunScheduledAtBackdatesCreatedAt pins the jitter mechanism: a run
// dispatched for cron tick T but started at T+offset records CreatedAt = T (the
// tick) and StartedAt = the actual start, so StartedAt − CreatedAt is the jitter
// delay — visible, never hidden. Mirrors RecordMissedRun's backdating.
func TestTriggerRunScheduledAtBackdatesCreatedAt(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	startedAt := time.Date(2026, 6, 10, 3, 7, 0, 0, time.UTC) // tick + 7m offset
	jm := NewTaskManager(exec, eb, func() time.Time { return startedAt })
	t.Cleanup(jm.Shutdown)

	task := testTask("t", model.PolicySkip, 1)
	jm.UpsertTask(task)
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	tick := time.Date(2026, 6, 10, 3, 0, 0, 0, time.UTC)
	started := watchRuns(eb, events.EventRunStarted)

	run, err := jm.TriggerRunWithOptions("t", TriggerRunOptions{
		TriggeredBy: model.TriggeredByCron,
		ScheduledAt: tick,
	})
	require.NoError(t, err)
	assert.Equal(t, tick, run.CreatedAt, "CreatedAt must be the cron tick, not the clock")

	started.waitFor(t, 1)
	got := started.snapshot()[0]
	require.NotNil(t, got.StartedAt)
	assert.Equal(t, tick, got.CreatedAt)
	assert.Equal(t, startedAt, *got.StartedAt)
	assert.Equal(t, 7*time.Minute, got.StartedAt.Sub(got.CreatedAt),
		"StartedAt − CreatedAt must surface the jitter delay")
}

func TestRecordMissedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		var mu sync.Mutex
		persisted := make([]*model.Run, 0, 2)
		jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
			mu.Lock()
			defer mu.Unlock()
			persisted = append(persisted, run.Copy())
		})

		var sawCreated bool
		var failedErr string
		var failedReason *model.EndReason
		eb.Subscribe(events.EventRunCreated, func(e events.Event) {
			mu.Lock()
			defer mu.Unlock()
			sawCreated = true
			_ = e
		})
		eb.Subscribe(events.EventRunFailed, func(e events.Event) {
			mu.Lock()
			defer mu.Unlock()
			re, ok := e.Data.(events.RunEvent)
			if !ok {
				return
			}
			failedErr = re.Error
			if re.Run != nil {
				failedReason = re.Run.EndReason
			}
		})

		task := testTask("nightly", model.PolicyQueue, 1)
		jm.UpsertTask(task)

		scheduledAt := time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC)
		const reason = "3 scheduled runs missed since 2026-06-09 03:00 (daemon was down)"
		require.NoError(t, jm.RecordMissedRun("nightly", scheduledAt, reason))

		// Persistence is drained by an async worker; the event publishes are inline.
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, persisted, 2, "missed run is persisted as create + terminal update")

		final := persisted[len(persisted)-1]
		assert.Equal(t, model.PhaseEnded, final.Status)
		require.NotNil(t, final.EndReason)
		assert.Equal(t, model.ReasonMissed, *final.EndReason)
		assert.Equal(t, -1, final.ExitCode())
		assert.Equal(t, model.TriggeredByCron, final.TriggeredBy)
		assert.True(t, scheduledAt.Equal(final.CreatedAt),
			"CreatedAt must be the scheduled tick (the next-restart anchor): want %s, got %s", scheduledAt, final.CreatedAt)

		assert.True(t, sawCreated, "RecordMissedRun must publish EventRunCreated")
		require.NotNil(t, failedReason, "RecordMissedRun must publish EventRunFailed carrying the run")
		assert.Equal(t, model.ReasonMissed, *failedReason)
		assert.Equal(t, reason, failedErr,
			"the human sentence must ride the event as RunEvent.Error so it renders as the notification body")
	})
}

func TestRecordMissedRunUnknownTask(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	err := jm.RecordMissedRun("ghost", time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC), "irrelevant")
	require.Error(t, err, "recording a miss for an unknown task is an error, not a silent no-op")
}

// TestTerminalEventPublishedOffManagerLock is the regression test for the H2
// re-entrancy deadlock. The three "run never executes" paths — a skip-overlap
// firing (RecordSkippedFiring), a missed-tick firing (RecordMissedRun), and a
// concurrency-policy rejection inside TriggerRunWithOptions — publish a terminal
// EventRunFailed. In the pre-fix code that publish happened while the manager
// still held m.mu (write lock). The station bridge subscribes to EventRunFailed
// and re-enters the manager via ServiceSnapshot, which takes m.mu.RLock; an
// RLock requested while the same goroutine already holds the write lock blocks
// forever. The fix defers the terminal publish until after m.mu.Unlock. Each
// subtest wires that exact re-entrant subscriber and a watchdog fails the test
// if the publishing call deadlocks instead of returning.
func TestTerminalEventPublishedOffManagerLock(t *testing.T) {
	// assertReturns runs fn in a goroutine and fails if it does not return
	// within the deadline — the observable symptom of the re-entrancy deadlock.
	assertReturns := func(t *testing.T, name string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			fn()
			close(done)
		}()
		await.Recv(t, done, 2*time.Second, "%s deadlocked: the terminal event was published under the manager write lock, so the re-entrant ServiceSnapshot subscriber could not take the read lock", name)
	}

	t.Run("RecordSkippedFiring", func(t *testing.T) {
		jm, _, eb := newTestManager(t)
		jm.UpsertTask(testTask("task1", model.PolicySkip, 1))
		// The station bridge: an EventRunFailed handler that reaches back into the
		// manager for a snapshot, re-acquiring m.mu as a reader.
		eb.Subscribe(events.EventRunFailed, func(events.Event) { jm.ServiceSnapshot("task1") })
		assertReturns(t, "RecordSkippedFiring", func() {
			_ = jm.RecordSkippedFiring("task1", model.ReasonSkipped, model.TriggeredByCron)
		})
	})

	t.Run("RecordMissedRun", func(t *testing.T) {
		jm, _, eb := newTestManager(t)
		jm.UpsertTask(testTask("task1", model.PolicyQueue, 1))
		eb.Subscribe(events.EventRunFailed, func(events.Event) { jm.ServiceSnapshot("task1") })
		scheduledAt := time.Date(2026, 6, 9, 3, 0, 0, 0, time.UTC)
		assertReturns(t, "RecordMissedRun", func() {
			_ = jm.RecordMissedRun("task1", scheduledAt, "daemon was down")
		})
	})

	t.Run("TriggerRunWithOptions rejection", func(t *testing.T) {
		jm, exec, eb := newGatedManager(t)
		jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

		// First run holds the only slot so the second firing is skip-rejected,
		// which is the path that publishes the terminal event off the lock.
		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)
		exec.WaitStarted(t)

		// Subscribe only now: the in-flight first run has already emitted its
		// started event and has not failed, so the handler fires solely for the
		// rejection we are about to trigger.
		eb.Subscribe(events.EventRunFailed, func(events.Event) { jm.ServiceSnapshot("task1") })
		assertReturns(t, "TriggerRun (skip rejection)", func() {
			_, _ = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		})
	})
}

func TestPersistenceHook(t *testing.T) {
	jm, exec, eb := newTestManager(t)

	var created, updated atomic.Bool
	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, isNew bool) {
		if isNew {
			created.Store(true)
		} else {
			updated.Store(true)
		}
	})

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	done := watchCompletions(eb)
	jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	done.waitFor(t, 1)
	// The final (update) persist is enqueued just before the completion event;
	// Flush guarantees the worker has applied every queued write.
	jm.persistence.Flush()

	assert.True(t, created.Load())
	assert.True(t, updated.Load())
}

// TestExecute_ProcessSpawnWaitsForRunningPersist guards the crash-safety
// barrier in execute(): the process must not spawn until the run's 'running'
// status is durably persisted. Without it, a crash between the (async)
// persist and the process actually starting can leave the row stuck at
// 'pending' even though a real process is running — LoadPendingRuns then
// resumes it on the next boot, double-executing the same logical run instead
// of MarkCrashedRuns catching it as crashed. The hook here blocks on a gate
// so the test can prove ordering deterministically instead of racing timing.
func TestExecute_ProcessSpawnWaitsForRunningPersist(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, _ := newTestManager(t)

		release := make(chan struct{})
		persistedRunning := make(chan struct{})
		jm.BindPersistenceHook(func(_ context.Context, run *model.Run, isNew bool) {
			if !isNew && run.Status == model.PhaseRunning {
				close(persistedRunning)
				<-release
			}
		})

		spawned := make(chan struct{})
		task := testTask("task1", model.PolicySkip, 1)
		jm.UpsertTask(task)
		exec.On("Execute", mock.Anything, task, mock.Anything).
			Run(func(mock.Arguments) { close(spawned) }).
			Return(&executor.ExecuteResult{ExitCode: 0})

		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)

		await.Recv(t, persistedRunning, 2*time.Second, "timed out waiting for the running-status persist")

		synctest.Wait()
		select {
		case <-spawned:
			t.Fatal("process spawned before the running status was durably persisted")
		default:
		}

		close(release)

		await.Recv(t, spawned, 2*time.Second, "process never spawned after the running status was persisted")
	})
}

// TestRetryFiresOnFailure exercises the retry path end-to-end: a failed
// run must trigger a follow-up run with RetryAttempt incremented and
// RetryOfRunID pointing back at the original.
func TestRetryFiresOnFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		task := &model.Task{
			Name:          "task1",
			Run:           "echo hi",
			MaxConcurrent: 1,
			OnOverlap:     model.PolicySkip,
			RetryAttempts: 2,
			RetryDelay:    new(5 * time.Millisecond),
		}
		jm.UpsertTask(task)

		var calls atomic.Int32
		exec.On("Execute", mock.Anything, task, mock.Anything).Run(func(args mock.Arguments) {
			calls.Add(1)
		}).Return(&executor.ExecuteResult{ExitCode: 1})

		var (
			mu   sync.Mutex
			runs []*model.Run
		)
		jm.BindPersistenceHook(func(_ context.Context, r *model.Run, isNew bool) {
			if !isNew {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			runs = append(runs, r)
		})

		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)

		// Initial + 2 retries = 3 calls.
		time.Sleep(time.Hour)
		assert.Equal(t, int32(3), calls.Load(), "retry must stop at attempt budget")

		mu.Lock()
		defer mu.Unlock()
		require.Len(t, runs, 3, "should have created original + 2 retry runs")
		assert.Equal(t, 0, runs[0].RetryAttempt)
		assert.Nil(t, runs[0].RetryOfRunID)

		assert.Equal(t, 1, runs[1].RetryAttempt)
		require.NotNil(t, runs[1].RetryOfRunID)
		assert.Equal(t, runs[0].ID, *runs[1].RetryOfRunID)

		assert.Equal(t, 2, runs[2].RetryAttempt)
		require.NotNil(t, runs[2].RetryOfRunID)
		assert.Equal(t, runs[1].ID, *runs[2].RetryOfRunID)
	})
}

// A retry that comes due while another run is going is recorded as skipped, not
// logged as an error.
func TestRetryOfBusyTaskIsNotLoggedAsAnError(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		jm := NewTaskManager(exec, events.NewEventBus(), time.Now)
		defer jm.Shutdown()

		task := &model.Task{
			Name:          "task1",
			Run:           "echo hi",
			MaxConcurrent: 1,
			OnOverlap:     model.PolicySkip,
			RetryAttempts: 1,
			RetryDelay:    new(time.Minute),
		}
		jm.UpsertTask(task)
		exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 1}).Once()
		exec.On("Execute", mock.Anything, task, mock.Anything).Run(func(mock.Arguments) {
			time.Sleep(time.Hour)
		}).Return(&executor.ExecuteResult{}).Once()

		for range 2 {
			_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
			require.NoError(t, err)
			time.Sleep(time.Second)
		}
		time.Sleep(2 * time.Hour)
		exec.AssertNumberOfCalls(t, "Execute", 2)
	})
	assert.Empty(t, logs.String())
}

// TestRetrySkippedForStationRun pins the rule that station-triggered runs are
// retried by the control plane, never by the local daemon.
func TestRetrySkippedForStationRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		task := &model.Task{
			Name:          "task1",
			Run:           "echo hi",
			MaxConcurrent: 1,
			OnOverlap:     model.PolicySkip,
			RetryAttempts: 3,
			RetryDelay:    new(5 * time.Millisecond),
		}
		jm.UpsertTask(task)

		var calls atomic.Int32
		exec.On("Execute", mock.Anything, task, mock.Anything).Run(func(args mock.Arguments) {
			calls.Add(1)
		}).Return(&executor.ExecuteResult{ExitCode: 1})

		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByStation})
		require.NoError(t, err)

		time.Sleep(time.Hour)
		assert.Equal(t, int32(1), calls.Load(), "station-triggered runs must not retry locally")
	})
}

// awaitRetryEnds fails the test unless every goroutine the manager tracks (the
// run itself and any parked retry wait) exits without a shutdown. A retry
// parked in a one-hour delay only exits if something cancels it.
func awaitRetryEnds(t *testing.T, jm *defaultTaskManager, why string) {
	t.Helper()
	drained := make(chan struct{})
	go func() {
		jm.wg.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal(why)
	}
}

// failingRetryTask registers a task whose single run fails and schedules a
// retry an hour out, and returns once that run has ended. The returned counter
// is the number of executions so far.
func failingRetryTask(t *testing.T, jm *defaultTaskManager, exec *testutil.MockExecutor, eb *events.Bus) *atomic.Int32 {
	t.Helper()
	task := &model.Task{
		Name:          "task1",
		Run:           "false",
		MaxConcurrent: 1,
		OnOverlap:     model.PolicySkip,
		RetryAttempts: 3,
		RetryDelay:    new(time.Hour),
	}
	jm.UpsertTask(task)

	calls := new(atomic.Int32)
	exec.On("Execute", mock.Anything, task, mock.Anything).Run(func(mock.Arguments) {
		calls.Add(1)
	}).Return(&executor.ExecuteResult{ExitCode: 1})

	failed := watchRuns(eb, events.EventRunFailed)
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	failed.waitFor(t, 1)
	return calls
}

// TestStopTaskCancelsPendingRetry: stopping a task while a retry waits out its
// delay must end the retry chain, not let it fire after the operator said stop.
func TestStopTaskCancelsPendingRetry(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	calls := failingRetryTask(t, jm, exec, eb)

	require.NoError(t, jm.StopTask("task1"))

	awaitRetryEnds(t, jm, "StopTask left the retry parked in its delay")
	assert.Equal(t, int32(1), calls.Load(), "no retry may run after StopTask")
}

// TestRemoveTaskCancelsPendingRetry: a reload that removes a task must cancel
// its pending retry, even if the same name is re-added before the delay ends.
func TestRemoveTaskCancelsPendingRetry(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	calls := failingRetryTask(t, jm, exec, eb)

	jm.RemoveTask("task1")

	awaitRetryEnds(t, jm, "RemoveTask left the retry parked in its delay")
	assert.Equal(t, int32(1), calls.Load(), "no retry may run after RemoveTask")
}

// TestLoadPendingRunsResumed: a pending cron task with a free slot is
// resumed and starts execution.
func TestLoadPendingRunsResumed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		task := testTask("task1", model.PolicySkip, 1)
		jm.UpsertTask(task)

		var calls atomic.Int32
		exec.On("Execute", mock.Anything, task, mock.Anything).Run(func(args mock.Arguments) {
			calls.Add(1)
		}).Return(&executor.ExecuteResult{ExitCode: 0}, 50*time.Millisecond)

		pending := []model.Run{
			{ID: "01", TaskName: "task1", Status: model.PhasePending},
		}
		result := jm.LoadPendingRuns(pending)

		assert.Equal(t, 1, result.Resumed)
		assert.Equal(t, 0, result.Queued)
		assert.Equal(t, 0, result.Failed)
		assert.Equal(t, 0, result.Skipped)

		synctest.Wait()
		assert.Equal(t, int32(1), calls.Load())
	})
}

// TestLoadPendingRunsQueued: every pending run on a queue-policy task is
// pushed onto the per-task queue. The queue processor drains them as slots
// open, so they all count as Queued (not Resumed).
func TestLoadPendingRunsQueued(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	defer jm.Shutdown()

	task := testTask("task1", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	exec.On("Execute", mock.Anything, task, mock.Anything).Return(
		&executor.ExecuteResult{ExitCode: 0}, 10*time.Millisecond,
	)

	pending := []model.Run{
		{ID: "01", TaskName: "task1", Status: model.PhasePending},
		{ID: "02", TaskName: "task1", Status: model.PhasePending},
		{ID: "03", TaskName: "task1", Status: model.PhasePending},
	}
	result := jm.LoadPendingRuns(pending)

	assert.Equal(t, 0, result.Resumed)
	assert.Equal(t, 3, result.Queued)
	assert.Equal(t, 0, result.Failed)
}

// TestLoadPendingRunsFailedWhenSlotFull: a non-queue policy with no free
// slot marks the pending run as failed.
func TestLoadPendingRunsFailedWhenSlotFull(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	// Trigger one run that holds the only slot.
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	pending := []model.Run{
		{ID: "01", TaskName: "task1", Status: model.PhasePending},
		{ID: "02", TaskName: "task1", Status: model.PhasePending},
	}
	result := jm.LoadPendingRuns(pending)

	assert.Equal(t, 0, result.Resumed)
	assert.Equal(t, 0, result.Queued)
	assert.Equal(t, 2, result.Failed, "skip-policy + full slots → mark pending as failed")
}

// TestLoadPendingRunsSkippedTaskNotFound: pending runs whose task is no
// longer in the config are dropped as skipped — but must still be persisted with
// a terminal state, never left as a permanent 'pending' row (Prime Directive #1).
func TestLoadPendingRunsSkippedTaskNotFound(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	defer jm.Shutdown()

	var mu sync.Mutex
	ended := map[string]model.EndReason{}
	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		if run.Status == model.PhaseEnded && run.EndReason != nil {
			ended[run.ID] = *run.EndReason
		}
	})

	pending := []model.Run{
		{ID: "01", TaskName: "ghost", Status: model.PhasePending},
		{ID: "02", TaskName: "ghost", Status: model.PhasePending},
	}
	result := jm.LoadPendingRuns(pending)

	assert.Equal(t, 2, result.Skipped)
	assert.Equal(t, 0, result.Resumed)
	assert.Equal(t, 0, result.Queued)
	assert.Equal(t, 0, result.Failed)

	jm.(*defaultTaskManager).persistence.Flush()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, model.ReasonSkipped, ended["01"])
	assert.Equal(t, model.ReasonSkipped, ended["02"])
}

// TestRemoveTask_FinalizesQueuedRuns: removing a task on reload must finalize any
// still-queued (persisted 'pending') run instead of dropping the slice and
// leaving a permanent non-terminal row that retention never sweeps. It must
// also publish the terminal event, exactly like TestPolicySkipPublishesTerminalEvent
// — otherwise the run ends in storage but a live SSE/notify subscriber never
// sees it leave 'pending'.
func TestRemoveTask_FinalizesQueuedRuns(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	var mu sync.Mutex
	ended := map[string]model.EndReason{}
	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		if run.Status == model.PhaseEnded && run.EndReason != nil {
			ended[run.ID] = *run.EndReason
		}
	})

	// Subscribe before triggering so we never race the publish.
	failed := watchRuns(eb, events.EventRunFailed)

	// Queue-policy task at concurrency 1: first run occupies the slot, second
	// waits in the queue.
	task := testTask("q", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("q", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	queued, err := jm.TriggerRunWithOptions("q", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)

	jm.RemoveTask("q")

	jm.persistence.Flush()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, model.ReasonSkipped, ended[queued.ID],
		"queued run must be finalized when its task is removed")

	failed.waitFor(t, 1)
	published := failed.snapshot()[0]
	assert.Equal(t, queued.ID, published.ID,
		"the finalized run must publish a terminal event, not just persist silently")
}

func TestPersistAfterShutdownDoesNotPanic(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, isNew bool) {})
	jm.Shutdown()

	djm := jm.(*defaultTaskManager)
	assert.NotPanics(t, func() {
		djm.persistence.PersistExisting(&model.Run{})
	})
}

func TestGetTask_NotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	_, found := jm.GetTask("nonexistent")
	assert.False(t, found)
}

func TestGetTask_Found(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)
	got, found := jm.GetTask("task1")
	assert.True(t, found)
	assert.Equal(t, "task1", got.Name)
}

func TestGetActiveRuns_NotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	runs := jm.GetActiveRuns("unknown")
	assert.Nil(t, runs)
}

// TestGetActiveRuns_KnownTaskReturnsCopy verifies the positive path: a known
// task with one active run returns a non-empty slice and the slice is a copy
// (mutating it does not affect the manager's internal state).
func TestGetActiveRuns_KnownTaskReturnsCopy(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)
	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	runs := jm.GetActiveRuns("task1")
	require.Len(t, runs, 1)
	// Mutating the returned slice does not affect manager state.
	runs[0] = nil
	assert.Len(t, jm.GetActiveRuns("task1"), 1)
}

func TestGetActiveRunCount_UnknownTaskIsZero(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	assert.Equal(t, 0, jm.GetActiveRunCount("unknown"))
}

func TestGetActiveRunCount_KnownTaskWithNoActiveIsZero(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	jm.UpsertTask(testTask("idle", model.PolicySkip, 1))
	assert.Equal(t, 0, jm.GetActiveRunCount("idle"))
}

func TestStopRunByExecutionID_NotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	err := jm.StopRunByExecutionID("unknown-ext-id", 0, false)
	assert.Error(t, err)
}

// TestStopRunByExecutionID_MatchesActiveRun exercises the positive
// path: a run triggered with an ExecutionID is cancelled by passing the
// same external ID into StopRunByExecutionID.
func TestStopRunByExecutionID_MatchesActiveRun(t *testing.T) {
	jm, exec, _ := newGatedManager(t)

	task := testTask("task1", model.PolicySkip, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{
		TriggeredBy: model.TriggeredByStation,
		ExecutionID: "ext-123",
	})
	require.NoError(t, err)

	exec.WaitStarted(t) // the run is active and holds its external ID
	require.NoError(t, jm.StopRunByExecutionID("ext-123", 0, false))
}

// A run still waiting in the overlap queue is taken out of it and ends
// stopped: it never starts once the slot frees.
func TestStopRunByExecutionID_DequeuesQueuedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, eb := newGatedManager(t)
		jm.UpsertTask(testTask("task1", model.PolicyQueue, 1))
		failed := watchRuns(eb, events.EventRunFailed)

		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByStation, ExecutionID: "ext-1"})
		require.NoError(t, err)
		exec.WaitStarted(t)
		queued, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByStation, ExecutionID: "ext-2"})
		require.NoError(t, err)
		require.Equal(t, model.PhasePending, queued.Status)

		require.NoError(t, jm.StopRunByExecutionID("ext-2", 0, false))
		failed.waitFor(t, 1)
		stopped := failed.snapshot()[0]
		assert.Equal(t, queued.ID, stopped.ID)
		require.NotNil(t, stopped.EndReason)
		assert.Equal(t, model.ReasonStopped, *stopped.EndReason)

		exec.ReleaseAll()
		synctest.Wait()
		assert.Zero(t, jm.GetActiveRunCount("task1"))
		assert.Equal(t, 1, exec.Calls(), "the stopped run must not start")
	})
}

// A queued run couldn't be stopped by its run ID, and started once the slot was free.
func TestTerminateRun_DequeuesQueuedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, eb := newGatedManager(t)
		jm.UpsertTask(testTask("task1", model.PolicyQueue, 1))
		failed := watchRuns(eb, events.EventRunFailed)

		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCLI})
		require.NoError(t, err)
		exec.WaitStarted(t)
		queued, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByCLI})
		require.NoError(t, err)

		require.NoError(t, jm.TerminateRun(queued.ID))
		failed.waitFor(t, 1)
		assert.Equal(t, queued.ID, failed.snapshot()[0].ID)

		exec.ReleaseAll()
		synctest.Wait()
		assert.Equal(t, 1, exec.Calls(), "the stopped run must not start")
	})
}

func TestStopService_TaskNotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	err := jm.StopService("missing")
	require.ErrorContains(t, err, "missing")
}

func TestStopService_NotAService(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	jm.UpsertTask(testTask("cron", model.PolicySkip, 1))
	err := jm.StopService("cron")
	require.ErrorContains(t, err, "not a service")
}

func TestRestartServiceInstances_TaskNotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	err := jm.RestartServiceInstances("missing")
	require.Error(t, err)
}

func TestStartServiceInstances_TaskNotFound(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	err := jm.StartServiceInstances("missing", model.TriggeredByService)
	require.ErrorContains(t, err, "missing")
}

func TestStartServiceInstances_NotAServiceTask(t *testing.T) {
	jm := NewTaskManager(new(testutil.MockExecutor), events.NewEventBus(), time.Now)
	defer jm.Shutdown()
	jm.UpsertTask(testTask("cron", model.PolicySkip, 1))
	err := jm.StartServiceInstances("cron", model.TriggeredByService)
	require.ErrorContains(t, err, "not a service")
}

// TestStartServiceInstances_StoppedServiceIsNoop verifies the early-return
// TestListServiceTasks verifies only service tasks are returned (as copies),
// so the station integration folds services — not run-to-completion tasks — into
// tasks.sync.
func TestListServiceTasks(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	defer jm.Shutdown()

	jm.UpsertTask(&model.Task{
		Name:           "svc",
		Kind:           model.KindService,
		Run:            "echo hi",
		Restart:        model.RestartAlways,
		MaxConcurrent:  1,
		OnOverlap:      model.PolicySkip,
		Instances:      1,
		RestartDelay:   new(time.Millisecond),
		RestartBackoff: model.BackoffConstant,
	})
	jm.UpsertTask(&model.Task{Name: "plain", Run: "echo x", MaxConcurrent: 1})

	got := jm.ListServiceTasks()
	require.Len(t, got, 1)
	require.Equal(t, "svc", got[0].Name)

	// Returned tasks are copies — mutating one must not affect the manager.
	got[0].Name = "mutated"
	again, ok := jm.GetTask("svc")
	require.True(t, ok)
	require.Equal(t, "svc", again.Name)
}

// branch when the supervisor's stop flag is set: no instances start and no
// error is returned.
func TestStartServiceInstances_StoppedServiceIsNoop(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	defer jm.Shutdown()

	task := &model.Task{
		Name:           "svc",
		Kind:           model.KindService,
		Run:            "echo hi",
		Restart:        model.RestartAlways,
		MaxConcurrent:  1,
		OnOverlap:      model.PolicySkip,
		Instances:      2,
		RestartDelay:   new(time.Millisecond),
		RestartBackoff: model.BackoffConstant,
	}
	jm.UpsertTask(task)
	require.NoError(t, jm.StopService("svc"))

	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	exec.AssertNotCalled(t, "Execute", mock.Anything, mock.Anything, mock.Anything)
}

// TestInjectedClockStampsCreatedAt pins the determinism guarantee added with
// the run-manager clock injection: TriggerRun's CreatedAt must come from the
// injected clock, not an inline time.Now(). A regression here would re-open
// the door to non-deterministic scheduling timestamps.
func TestInjectedClockStampsCreatedAt(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	fixed := time.Date(2026, 5, 14, 9, 30, 0, 0, time.UTC)
	jm := NewTaskManager(exec, eb, func() time.Time { return fixed })
	defer jm.Shutdown()

	task := testTask("clocked", model.PolicySkip, 1)
	jm.UpsertTask(task)

	// Block Execute so the run stays pending while we inspect CreatedAt.
	exec.On("Execute", mock.Anything, task, mock.Anything).
		Return(&executor.ExecuteResult{ExitCode: 0}, 50*time.Millisecond)

	run, err := jm.TriggerRunWithOptions("clocked", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	require.NotNil(t, run)
	assert.True(t, run.CreatedAt.Equal(fixed),
		"CreatedAt must come from the injected clock; got %s, want %s",
		run.CreatedAt, fixed)
}

// TestRemoveTask_DeletesIdleTask covers the simplest reload-remove: a task with
// nothing in flight is dropped from the manager immediately.
func TestRemoveTask_DeletesIdleTask(t *testing.T) {
	jm, _, _ := newTestManager(t)

	jm.UpsertTask(testTask("gone", model.PolicyQueue, 1))
	jm.RemoveTask("gone")

	jm.mu.RLock()
	_, exists := jm.tasks["gone"]
	jm.mu.RUnlock()
	assert.False(t, exists, "an idle removed task must be deleted at once")

	// Removing an unknown task is a no-op.
	jm.RemoveTask("never")
}

// TestRemoveTask_ExitsQueueLoop proves the queue-drain goroutine for a removed
// queue-policy task actually returns: if it leaked, Shutdown (via t.Cleanup)
// would block on the WaitGroup past the deadline. We assert it completes fast.
func TestRemoveTask_ExitsQueueLoop(t *testing.T) {
	jm, _, _ := newTestManager(t)

	jm.UpsertTask(testTask("q", model.PolicyQueue, 1))
	jm.RemoveTask("q")

	done := make(chan struct{})
	go func() {
		jm.Shutdown()
		close(done)
	}()
	await.Recv(t, done, 2*time.Second, "Shutdown blocked — the removed task's queue loop leaked")
}

// TestUpsertTask_PolicyChangeAwayFromQueueExitsQueueLoop pins the fix for the
// queue-drain goroutine leak on reload: upserting a task with OnOverlap: queue
// spawns a drain loop; a later reload that flips the same (still-live) task to
// a different policy must stop that loop rather than leave it parked forever
// on cond.Wait(), woken by every retireRun signal but with nothing to drain.
func TestUpsertTask_PolicyChangeAwayFromQueueExitsQueueLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, _, _ := newTestManager(t)

		jm.UpsertTask(testTask("task1", model.PolicyQueue, 1))
		jm.mu.RLock()
		require.True(t, jm.tasks["task1"].queueDraining, "the drain loop must be alive under queue policy")
		jm.mu.RUnlock()

		// Reload flips the policy away from queue without removing the task.
		jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

		synctest.Wait()
		jm.mu.RLock()
		require.False(t, jm.tasks["task1"].queueDraining, "the drain loop must exit once the policy is no longer queue")
		jm.mu.RUnlock()

		// Confirm it's not just the flag: Shutdown's WaitGroup drain must not block
		// on a leaked goroutine still parked in cond.Wait().
		done := make(chan struct{})
		go func() {
			jm.Shutdown()
			close(done)
		}()
		await.Recv(t, done, 2*time.Second, "Shutdown blocked — the queue-drain goroutine leaked after a policy change")
	})
}

// TestUpsertTask_PolicyChangeAwayFromQueueFinalizesQueuedRuns pins the queue-
// stranding bug: a reload that flips a task off queue policy while a run is
// still waiting in ts.queue must finalize that run, exactly like RemoveTask
// does. Before the fix, UpsertTask swapped in the new (non-queue) definition
// and left the queue untouched; queueProcessLoop's own policy re-check would
// just return without ever popping it, leaving the persisted 'pending' row
// stranded forever with nothing to start or end it.
func TestUpsertTask_PolicyChangeAwayFromQueueFinalizesQueuedRuns(t *testing.T) {
	jm, exec, eb := newGatedManager(t)

	var mu sync.Mutex
	ended := map[string]model.EndReason{}
	jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
		mu.Lock()
		defer mu.Unlock()
		if run.Status == model.PhaseEnded && run.EndReason != nil {
			ended[run.ID] = *run.EndReason
		}
	})

	// Subscribe before triggering so we never race the publish.
	failed := watchRuns(eb, events.EventRunFailed)

	// Queue-policy task at concurrency 1: first run occupies the slot, second
	// waits in the queue.
	task := testTask("q", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	_, err := jm.TriggerRunWithOptions("q", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)
	exec.WaitStarted(t)

	queued, err := jm.TriggerRunWithOptions("q", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
	require.NoError(t, err)

	// Reload flips the policy away from queue while the run is still waiting —
	// the active run keeps going under its old definition, but the queued one
	// must not be left behind.
	jm.UpsertTask(testTask("q", model.PolicySkip, 1))

	jm.persistence.Flush()
	mu.Lock()
	gotReason, gotEnded := ended[queued.ID]
	mu.Unlock()
	assert.True(t, gotEnded, "queued run must be finalized when a reload changes the task off queue policy")
	assert.Equal(t, model.ReasonSkipped, gotReason)

	jm.mu.RLock()
	assert.Empty(t, jm.tasks["q"].queue, "the stale queue must be cleared, not left to strand a later upsert")
	jm.mu.RUnlock()

	// It must also publish the terminal event — persisting alone leaves a live
	// SSE/notify subscriber seeing the run stuck in 'pending'.
	failed.waitFor(t, 1)
	published := failed.snapshot()[0]
	assert.Equal(t, queued.ID, published.ID,
		"the finalized run must publish a terminal event, not just persist silently")
}

// TestScheduleJitteredRun_HeldTaskFireDroppedNotDoubleRun pins the fix for the
// jitter-gate/cron-hold interaction that could double-run a task. A jittered
// fire submitted to the gate can sit pending behind another in-flight jittered
// run; in that window a system cron daemon can come back live and reclaim the
// task (HeldBy set via UpsertTask, exactly what refreshCronHolds does). The
// stale fire must never start once the gate frees up — a live system cron
// daemon owns this tick now, so RunWisp starting its own run for it would be
// exactly the double-execution the hold exists to prevent.
func TestScheduleJitteredRun_HeldTaskFireDroppedNotDoubleRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clk := fakeclock.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		exec := testutil.NewGateExecutor()
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, clk.Now).(*defaultTaskManager)
		t.Cleanup(jm.Shutdown)

		jm.UpsertTask(testTask("a", model.PolicySkip, 1))
		jm.UpsertTask(testTask("b", model.PolicySkip, 1))

		created := watchRuns(eb, events.EventRunCreated)

		tick := clk.Now()
		// "a" fires immediately (the gate starts free) and occupies it.
		jm.ScheduleJitteredRun("a", tick, tick, time.Hour)
		exec.WaitStarted(t)

		// "b" is submitted with a slot far in the future so the congested gate
		// holds it pending instead of pulling it forward or breaching now.
		jm.ScheduleJitteredRun("b", tick, tick.Add(time.Hour), time.Hour)

		// A system cron daemon reclaims "b" while its fire still sits in the gate —
		// this is exactly what refreshCronHolds does to the live task set.
		held := testTask("b", model.PolicySkip, 1)
		held.HeldBy = model.HeldByCron
		jm.UpsertTask(held)

		baseline := created.count()

		// Finishing "a" frees the gate, which pulls "b"'s pending fire forward.
		exec.ReleaseAll()

		synctest.Wait()
		for _, r := range created.snapshot()[baseline:] {
			assert.NotEqual(t, "b", r.TaskName, "a held task's already-queued jitter fire must not start a new run")
		}

		assert.Equal(t, 1, exec.Calls(), "only 'a' should ever have executed")
	})
}

// TestRemoveTask_InFlightCronRunFinishes is the crux of the "reload doesn't
// kill running work" guarantee, and the regression test for the station
// service-resurrection bug: removing a cron task while a run is in flight
// must let that run finish under its original definition, but the task must
// become unresolvable by name (GetTask, TriggerRunWithOptions, ...) the
// instant RemoveTask returns — not just once the run has drained. Its
// taskState lives on in removedTasks purely for internal bookkeeping (retire,
// force-kill, shutdown) until the run retires, then it is deleted from there.
func TestRemoveTask_InFlightCronRunFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, eb := newGatedManager(t)

		jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

		done := watchCompletions(eb)
		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)
		exec.WaitStarted(t)

		// Remove while the run is still gated open.
		jm.RemoveTask("task1")

		jm.mu.RLock()
		_, stillInLiveRegistry := jm.tasks["task1"]
		ts, draining := jm.removedTasks["task1"]
		jm.mu.RUnlock()
		assert.False(t, stillInLiveRegistry, "a removed task must be unresolvable by name at once, even with a run still in flight")
		require.True(t, draining, "the in-flight run's taskState must be tracked until it drains")
		assert.True(t, ts.removed, "the taskState must be latched removed")

		// Name-based resolution — including the surface a station peer or a delayed
		// local restart/retry would use — must refuse the task immediately, not
		// just once the run has finished, or a well-timed restart/apply during the
		// drain window could bring a just-removed service back to life.
		_, found := jm.GetTask("task1")
		assert.False(t, found, "a removed task must not resolve by name while its old run drains")
		_, err = jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		assert.Error(t, err, "a removed task must refuse new triggers by name while its old run drains")

		// Let the run finish; it must complete (drains under the old definition),
		// and the taskState must then be deleted from removedTasks.
		exec.ReleaseAll()
		done.waitFor(t, 1)

		synctest.Wait()
		jm.mu.RLock()
		defer jm.mu.RUnlock()
		assert.NotContains(t, jm.removedTasks, "task1", "the last draining run must delete the removed task's bookkeeping")
	})
}

// forgetRecorder is a GateExecutor that records the tasks it was told to forget.
type forgetRecorder struct {
	*testutil.GateExecutor
	mu     sync.Mutex
	forgot []string
}

func (f *forgetRecorder) ForgetTask(task *model.Task) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = append(f.forgot, task.Name)
}

func (f *forgetRecorder) forgotten() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.forgot)
}

// A removed task is forgotten by the executor (a container task's cached image
// removed) once no run uses it: at once when idle, else when its last run
// drains. An ephemeral task reaped after its run is not removed, so it keeps
// what the executor caches for its next dispatch.
func TestRemoveTask_ForgetsTaskOnceIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := &forgetRecorder{GateExecutor: testutil.NewGateExecutor()}
		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now).(*defaultTaskManager)
		t.Cleanup(jm.Shutdown)

		jm.UpsertTask(testTask("idle", model.PolicySkip, 1))
		jm.RemoveTask("idle")
		assert.Equal(t, []string{"idle"}, exec.forgotten())

		jm.UpsertTask(testTask("busy", model.PolicySkip, 1))
		done := watchCompletions(eb)
		_, err := jm.TriggerRunWithOptions("busy", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)
		exec.WaitStarted(t)
		jm.RemoveTask("busy")
		assert.Equal(t, []string{"idle"}, exec.forgotten(), "a task is not forgotten while its run still uses it")
		exec.ReleaseAll()
		done.waitFor(t, 1)
		synctest.Wait()
		assert.Contains(t, exec.forgotten(), "busy")

		ephemeral := testTask("station-x", model.PolicyQueue, 1)
		ephemeral.Ephemeral = true
		jm.UpsertTask(ephemeral)
		_, err = jm.TriggerRunWithOptions("station-x", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)
		exec.WaitStarted(t)
		done.waitFor(t, 2)
		synctest.Wait()
		_, exists := jm.GetTask("station-x")
		assert.False(t, exists, "the ephemeral task is reaped")
		assert.NotContains(t, exec.forgotten(), "station-x")
	})
}

// TestRemoveTask_StopsServiceInstances verifies a removed service is torn down:
// its instances are cancelled and the supervisor won't refill them.
func TestRemoveTask_StopsServiceInstances(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		djm, _, eb := newGatedManager(t)
		jm := TaskManager(djm)

		jm.UpsertTask(serviceTask("svc", 2))

		started := watchRuns(eb, events.EventRunStarted)
		require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
		started.waitFor(t, 2)

		jm.RemoveTask("svc")

		// Cancelled service instances must not refill, and the task must drain to
		// deletion rather than linger.
		synctest.Wait()
		djm.mu.RLock()
		defer djm.mu.RUnlock()
		assert.NotContains(t, djm.tasks, "svc", "a removed service must stop and be deleted")
	})
}

// TestRemoveTask_RestartCannotResurrectDuringDrain is the regression test for
// the station service-resurrection bug: a service:control restart (or a REST/
// CLI restart) racing the drain window between RemoveTask and its cancelled
// instance exiting must not bring the service back to life. It must fail
// outright: the task is unresolvable by name from the instant RemoveTask
// returns, independent of how long the old instance takes to exit.
//
// The instance is held "in flight" past its own cancellation with a callback
// that blocks on a channel this test controls instead of selecting on ctx —
// standing in for a process that received SIGTERM but hasn't exited yet — so
// the restart attempt deterministically lands mid-drain rather than racing a
// mock that exits the instant Cancel() fires.
func TestRemoveTask_RestartCannotResurrectDuringDrain(t *testing.T) {
	exec := new(testutil.MockExecutor)
	release := make(chan struct{})
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).
		Run(func(mock.Arguments) { <-release }).
		Return(&executor.ExecuteResult{ExitCode: -1, Stopped: true})

	eb := events.NewEventBus()
	djm := NewTaskManager(exec, eb, time.Now).(*defaultTaskManager)
	jm := TaskManager(djm)
	t.Cleanup(func() {
		close(release)
		jm.Shutdown()
	})

	jm.UpsertTask(serviceTask("svc", 1))

	started := watchRuns(eb, events.EventRunStarted)
	require.NoError(t, jm.StartServiceInstances("svc", model.TriggeredByService))
	started.waitFor(t, 1)

	jm.RemoveTask("svc")

	djm.mu.RLock()
	_, stillDraining := djm.removedTasks["svc"]
	djm.mu.RUnlock()
	require.True(t, stillDraining, "the old instance must still be draining for this test to exercise the race window")

	err := jm.RestartServiceInstances("svc")
	assert.Error(t, err, "restarting a removed-but-draining service must fail, not resurrect it")

	_, found := jm.GetTask("svc")
	assert.False(t, found, "a removed service must not resolve by name while its old instance drains")
}

// TestTerminalEventFollowsPersistedTerminalRow is the regression test for the
// exec --json stale-status bug: persistence is async, so publishing a terminal
// event without flushing first let a subscriber that reads storage on the event
// (the SSE streamer's `done` → the exec CLI's run fetch) see a stale
// non-terminal row, and a nil end_reason reads as success — a failed run
// reported exit 0. The hook here writes slowly, standing in for a busy SQLite
// file on a slow disk; it only widens a window that exists on any disk.
func TestTerminalEventFollowsPersistedTerminalRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exec := new(testutil.MockExecutor)
		exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).
			Return(&executor.ExecuteResult{ExitCode: 7})

		eb := events.NewEventBus()
		jm := NewTaskManager(exec, eb, time.Now)
		defer jm.Shutdown()

		var mu sync.Mutex
		stored := map[string]*model.Run{}
		jm.BindPersistenceHook(func(_ context.Context, run *model.Run, _ bool) {
			time.Sleep(20 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			stored[run.ID] = run
		})

		// Read storage from inside the terminal-event handler — exactly what the
		// SSE streamer's `done` makes the exec CLI do.
		observed := make(chan *model.Run, 1)
		eb.Subscribe(events.EventRunFailed, func(e events.Event) {
			re, ok := e.Data.(events.RunEvent)
			if !ok || re.Run == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			observed <- stored[re.Run.ID]
		})

		jm.UpsertTask(testTask("fastfail", model.PolicySkip, 1))
		_, err := jm.TriggerRunWithOptions("fastfail", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)

		row := await.Recv(t, observed, 3*time.Second, "no terminal event was published")
		require.NotNil(t, row, "the run must be readable from storage by the time its terminal event fires")
		assert.Equal(t, model.PhaseEnded, row.Status,
			"a terminal event must not outrun the terminal row it announces")
		require.NotNil(t, row.EndReason, "a nil end_reason reads as success and would erase the failure")
		assert.Equal(t, 7, row.ExitCode())
	})
}

// TestServiceStopStatePublishesTasksChanged pins the live signal dashboards
// refetch /api/tasks on: an operator stop or start flips the service's stopped
// state, and that flip (and only the flip) publishes tasks.changed.
func TestServiceStopStatePublishesTasksChanged(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0}).Maybe()

	var changed atomic.Int32
	eb.Subscribe(events.EventTasksChanged, func(events.Event) { changed.Add(1) })

	jm.UpsertTask(&model.Task{
		Name:          "svc",
		Kind:          model.KindService,
		Run:           "echo hi",
		Restart:       model.RestartNever,
		MaxConcurrent: 1,
		OnOverlap:     model.PolicySkip,
		Autostart:     true,
	})

	require.NoError(t, jm.StopService("svc"))
	assert.Equal(t, int32(1), changed.Load(), "stopping a running service publishes")
	require.NoError(t, jm.StopService("svc"))
	assert.Equal(t, int32(1), changed.Load(), "stopping a stopped service changes nothing")

	require.NoError(t, jm.StartService("svc"))
	assert.Equal(t, int32(2), changed.Load(), "starting a stopped service publishes")

	require.NoError(t, jm.StopService("svc"))
	require.NoError(t, jm.RestartServiceInstances("svc"))
	assert.Equal(t, int32(4), changed.Load(), "restarting a stopped service publishes")
}

// TestReloadRaisingMaxConcurrentDrainsQueue is the bug-first regression for a
// reload that raises max_concurrent while runs sit in the queue: the drain loop
// was parked on the old limit and nothing woke it, so free slots stayed empty
// until some running run happened to end.
func TestReloadRaisingMaxConcurrentDrainsQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		jm, exec, _ := newGatedManager(t)

		jm.UpsertTask(testTask("task1", model.PolicyQueue, 1))
		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
		require.NoError(t, err)
		exec.WaitStarted(t)
		for range 2 {
			queued, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByAPI})
			require.NoError(t, err)
			require.Equal(t, model.PhasePending, queued.Status)
		}

		// Let the drain loop settle into its wait on the old limit.
		synctest.Wait()
		jm.UpsertTask(testTask("task1", model.PolicyQueue, 3))

		exec.WaitStarted(t)
		exec.WaitStarted(t)
		assert.Equal(t, 3, jm.GetActiveRunCount("task1"))
	})
}

// TestTriggerRunOverlay: a run's overlay reaches the executor, also when the
// run queues first, and leaves the registered task untouched.
func TestTriggerRunOverlay(t *testing.T) {
	jm, exec, eb := newTestManager(t)
	task := testTask("task1", model.PolicyQueue, 1)
	jm.UpsertTask(task)

	var seen []int64
	var mu sync.Mutex
	exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		mu.Lock()
		seen = append(seen, args.Get(1).(*model.Task).LogMaxSize)
		mu.Unlock()
	}).Return(&executor.ExecuteResult{ExitCode: 0}, 20*time.Millisecond)

	done := watchCompletions(eb)
	overlay := func(t *model.Task) { t.LogMaxSize = 42 }
	for range 2 {
		_, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{TriggeredBy: model.TriggeredByStation, Overlay: overlay})
		require.NoError(t, err)
	}
	done.waitFor(t, 2)

	assert.Equal(t, []int64{42, 42}, seen)
	assert.Zero(t, task.LogMaxSize)
}

// A supplied value that doesn't fit the task's params rejects the trigger
// with ErrInvalidParams, so callers can tell it from a busy or disabled task.
func TestTriggerRejectsUnknownParam(t *testing.T) {
	jm, _, _ := newTestManager(t)
	jm.UpsertTask(testTask("task1", model.PolicySkip, 1))

	run, err := jm.TriggerRunWithOptions("task1", TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
		Params:      map[string]*string{"nope": new("x")},
	})
	assert.Nil(t, run)
	assert.ErrorIs(t, err, ErrInvalidParams)
}

// rowStore keeps each run as last persisted, so a second manager can boot on it.
type rowStore struct {
	mu   sync.Mutex
	rows map[string]model.Run
}

func (s *rowStore) save(_ context.Context, r *model.Run, _ bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]model.Run{}
	}
	s.rows[r.ID] = *r
}

func (s *rowStore) awaitingRetry() []model.Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []model.Run
	for _, r := range s.rows {
		if r.RetryAt != nil {
			out = append(out, r)
		}
	}
	return out
}

// A restart while a retry waits out its delay must not end the chain: the next
// daemon retries when it was due, not a full delay after its boot.
func TestResumeRetries(t *testing.T) {
	for name, tc := range map[string]struct {
		attempts  int
		downtime  time.Duration
		wantAfter time.Duration
		wantCalls int32
	}{
		"waits out the rest":               {3, 20 * time.Minute, 40 * time.Minute, 1},
		"overdue starts at once":           {3, 5 * time.Hour, 0, 1},
		"retries were turned off meantime": {0, 0, 2 * time.Hour, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var store rowStore
				before, exec, eb := newTestManager(t)
				before.BindPersistenceHook(store.save)
				failingRetryTask(t, before, exec, eb)
				before.Shutdown()
				owed := store.awaitingRetry()
				require.Len(t, owed, 1, "the retry must be stored with the failed run")

				time.Sleep(tc.downtime)
				after, exec, _ := newTestManager(t)
				after.BindPersistenceHook(store.save)
				after.UpsertTask(&model.Task{Name: "task1", Run: "true", MaxConcurrent: 1, OnOverlap: model.PolicySkip,
					RetryAttempts: tc.attempts, RetryDelay: new(time.Hour)})
				var calls atomic.Int32
				exec.On("Execute", mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
					calls.Add(1)
					run := args.Get(2).(*model.Run)
					assert.Equal(t, 1, run.RetryAttempt)
					assert.Equal(t, owed[0].ID, *run.RetryOfRunID)
				}).Return(&executor.ExecuteResult{ExitCode: 0})

				after.ResumeRetries(owed)
				if tc.wantAfter > 0 {
					time.Sleep(tc.wantAfter - time.Minute)
					assert.Zero(t, calls.Load(), "too early")
					time.Sleep(time.Minute)
				}
				synctest.Wait()
				assert.Equal(t, tc.wantCalls, calls.Load())
				after.Shutdown()
				assert.Empty(t, store.awaitingRetry(), "a third boot must not retry again")
			})
		})
	}
}

// An operator's stop ends the chain for good, also across a restart.
func TestStopTaskForgetsPendingRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var store rowStore
		jm, exec, eb := newTestManager(t)
		jm.BindPersistenceHook(store.save)
		failingRetryTask(t, jm, exec, eb)
		require.NoError(t, jm.StopTask("task1"))
		synctest.Wait()
		jm.Shutdown()
		assert.Empty(t, store.awaitingRetry())
	})
}
