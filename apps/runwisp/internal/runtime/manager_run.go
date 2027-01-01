// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/retry"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/services"
)

// startRun's caller holds m.mu.
func (m *defaultTaskManager) startRun(task *model.Task, run *model.Run) {
	def := task
	task = run.TaskFor(task)
	ctx, cancel := task.WithTimeout(context.Background())

	active := &ActiveRun{
		Run:       run,
		Cancel:    cancel,
		StartedAt: m.clock(),
		def:       def,
	}

	m.tasks[task.Name].active = append(m.tasks[task.Name].active, active)

	m.wg.Add(1)
	go func() {
		defer crashguard.Guard()
		defer m.wg.Done()
		m.execute(ctx, task, run, active)
	}()
}

func (m *defaultTaskManager) execute(ctx context.Context, task *model.Task, run *model.Run, active *ActiveRun) {
	// GetActiveRuns copies these fields under RLock.
	m.mu.Lock()
	retryStop := m.taskStateFor(task.Name).retryStopChan()
	run.Status = model.PhaseRunning
	run.StartedAt = &active.StartedAt
	if task.Kind.IsService() {
		// Uptime for dependents gating on this service counts from here. A run with
		// a health_check is healthy only once watchRun says so.
		if ts := m.tasks[task.Name]; ts != nil && ts.supervisor != nil {
			ts.supervisor.MarkLive(run.InstanceIndex, task.HealthCheck != nil)
		}
	}
	m.mu.Unlock()
	m.persistence.PersistExisting(run)
	// The row must be durably 'running' before the process exists. After a crash,
	// boot resumes 'pending' rows, so it would start a second process.
	m.persistence.Flush()
	m.publishRun(events.EventRunStarted, run, "")

	stopWarn := m.armLongRunningWarning(task, run)
	result := m.executor.Execute(ctx, task, run)
	stopWarn()

	task = m.exitDefinition(task)
	nextRestartAttempt, giveUp := m.recordRunOutcome(task, run, active, result)
	// recordRunOutcome has released the manager lock, so the gate may re-enter
	// TriggerRunWithOptions.
	m.gate.onComplete(run.ID)
	if !giveUp {
		m.scheduleFollowup(task, run, nextRestartAttempt, retryStop)
	}
}

// exitDefinition returns the definition to judge an exit by. A reload that changed
// only live settings of a service, such as its restart policy, doesn't recycle it,
// so the instance still holds the old definition. Anything else keeps the captured
// one.
func (m *defaultTaskManager) exitDefinition(task *model.Task) *model.Task {
	if !task.Kind.IsService() {
		return task
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if ts, ok := m.tasks[task.Name]; ok && ts.task.Kind.IsService() && !ts.task.SpawnDiffers(task) {
		return ts.task
	}
	return task
}

// armLongRunningWarning arms the one-shot long_running event of `warn_after`,
// measured from the run's start without the queue wait. Call stop once the
// executor returns: it waits for a firing in progress and bars a late one, so the
// event never follows the run's terminal event.
func (m *defaultTaskManager) armLongRunningWarning(task *model.Task, run *model.Run) (stop func()) {
	d := task.WarnAfterValue()
	if d <= 0 || run.IsReply() {
		return func() {}
	}
	var mu sync.Mutex
	done := false
	timer := time.AfterFunc(d, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		// execute writes run only under m.mu, so a read lock makes this copy safe.
		m.mu.RLock()
		snapshot := run.Copy()
		m.mu.RUnlock()
		m.eventBus.Publish(events.EventRunLongRunning, events.RunEvent{Run: snapshot})
	})
	return func() {
		timer.Stop()
		mu.Lock()
		done = true
		mu.Unlock()
	}
}

// recordRunOutcome ends and stores the run, publishes its terminal event and
// retires it from the active set. It returns the restart attempt to use next
// (services only) and whether the instance went FATAL, after which the caller must
// not schedule a restart.
func (m *defaultTaskManager) recordRunOutcome(task *model.Task, run *model.Run, active *ActiveRun, result *executor.ExecuteResult) (int, bool) {
	endTime := m.clock()
	runDuration := endTime.Sub(active.StartedAt)
	if result.Error != nil && result.StdoutLines == nil {
		// The process never started, so it can't have been healthy, not even with
		// healthy_after = 0 or after a long image build.
		runDuration = -1
	}
	endReason := result.EndReason()
	if m.deadlineExceeded.Load() {
		// The run outlived the shutdown timeout and was force-killed. That is not
		// a failure, so it doesn't count towards FATAL below.
		endReason = model.ReasonDaemonStopped
	}

	// Supervisor bookkeeping comes before run.End, since a FATAL transition
	// rewrites the end reason. OutputMatched goes first because retireRun
	// classifies the exit with it. Under the lock because GetActiveRuns and
	// ServiceSnapshot copy the live run until retireRun removes it.
	m.mu.Lock()
	run.OutputMatched = result.OutputMatched
	run.Signal = result.Signal
	if result.SkipReason != "" {
		run.SkipReason = &result.SkipReason
	}
	m.mu.Unlock()
	nextRestartAttempt, serviceFatal, fatalAttempts := m.retireRun(task, run, runDuration, endReason, result.ExitCode)

	if serviceFatal {
		endReason = model.ReasonStartFailed
	}
	run.PeakMemoryBytes, run.CPUTimeMs, run.MemoryKiBSeconds = result.PeakMemoryBytes, result.CPUTimeMs, result.MemoryKiBSeconds
	run.StdoutLines, run.StderrLines = result.StdoutLines, result.StderrLines
	run.End(task, endReason, result.ExitCode, endTime)
	if willRetry(task, run) {
		// Stored with the end, so a daemon that dies while waiting still retries.
		run.RetryAt = new(endTime.Add(retry.ComputeRetryDelay(task, run.RetryAttempt)))
	}

	m.persistence.PersistExisting(run)
	// publishTerminal's barrier. It also stores the log path, from which notify
	// quotes the output tail.
	m.persistence.Flush()
	eventType := events.EventRunFailed
	if endReason == model.ReasonSuccess {
		eventType = events.EventRunCompleted
	}
	m.eventBus.Publish(eventType, events.RunEvent{Run: run.Copy(), LogPath: result.LogPath})

	if serviceFatal {
		m.publishServiceFatal(task.Name, run.InstanceIndex, fatalAttempts, result.ExitCode)
		slog.Error("Service instance gave up: marked FATAL",
			"task", task.Name, "instance", run.InstanceIndex,
			"attempts", fatalAttempts, "exit_code", result.ExitCode)
	}

	return nextRestartAttempt, serviceFatal
}

// retireRun removes the run from the active set and updates the supervisor under
// the manager lock. For a service it returns the next restart attempt, whether the
// instance is now FATAL, and then the failed-start count; zero otherwise.
func (m *defaultTaskManager) retireRun(task *model.Task, run *model.Run, runDuration time.Duration, endReason model.EndReason, exitCode int) (nextRestartAttempt int, serviceFatal bool, fatalAttempts int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Never nil: a state is only reaped at zero active runs, and this run is
	// still active.
	ts := m.taskStateFor(task.Name)
	ts.active = slices.DeleteFunc(ts.active, func(ar *ActiveRun) bool { return ar.Run.ID == run.ID })
	if task.Kind.IsService() {
		// A clean exit counts too: a service that exits 0 before healthy_after,
		// most often a command that daemonizes, would otherwise restart forever.
		// RecordExit only counts it when the run never became healthy.
		failedStart := retry.IsFailedExecution(endReason) || endReason == model.ReasonSuccess
		startRetries := model.OrDefault(task.RestartAttempts, config.DefaultStartRetries)
		nextRestartAttempt, serviceFatal = ts.supervisor.RecordExit(
			run.InstanceIndex, runDuration, startRetries, failedStart)
		ts.supervisor.SetLastExit(run.InstanceIndex, exitedCode(exitCode), run.Signal)
		ts.supervisor.SetLastRun(run.InstanceIndex, run.ID)
		if serviceFatal {
			fatalAttempts = ts.supervisor.StartFails(run.InstanceIndex)
			endReason = model.ReasonStartFailed
		} else {
			markExitedIfDone(ts.supervisor, task, run, endReason, exitCode)
		}
	}
	// The streak is settled under m.mu with the task's other runs; run.End,
	// outside the lock, leaves StreakID alone.
	ended := *run
	ended.End(task, endReason, exitCode, time.Time{})
	run.StreakID = ts.endStreak(&ended)
	if ts.cond != nil {
		ts.cond.Signal()
	}
	m.reapRetiredTaskState(task, ts)
	return nextRestartAttempt, serviceFatal, fatalAttempts
}

// exitedCode is nil when the process never exited on its own (the run keeps -1).
func exitedCode(code int) *int {
	if code < 0 {
		return nil
	}
	return &code
}

// markExitedIfDone flags a slot the restart policy won't refill. It runs in the
// critical section that frees the slot, so a Start reserving it right after isn't
// flagged, and before the terminal event, so a client refreshing on that never
// sees "restarting".
func markExitedIfDone(sup *services.Supervisor, task *model.Task, run *model.Run, endReason model.EndReason, exitCode int) {
	ended := *run
	ended.End(task, endReason, exitCode, time.Time{})
	if !retry.ShouldRestart(task, &ended) {
		sup.MarkExited(run.InstanceIndex, ended.IsFailure)
	}
}

// reapRetiredTaskState drops a taskState once its last run has retired, where
// nothing else will: a removed task that was draining, and an ephemeral station
// task. The caller holds m.mu.
func (m *defaultTaskManager) reapRetiredTaskState(task *model.Task, ts *taskState) {
	if ts.removed && len(ts.active) == 0 {
		delete(m.removedTasks, task.Name)
		m.executor.ForgetTask(ts.task)
	} else if ts.task != nil && ts.task.Ephemeral && len(ts.active) == 0 && len(ts.queue) == 0 {
		// Reconcile can't remove an ephemeral task, which is never in the TOML
		// registry. Holding m.mu makes "no active, no queued" atomic with
		// queueProcessLoop.
		ts.removed = true
		if ts.cond != nil {
			ts.cond.Broadcast()
		}
		delete(m.tasks, task.Name)
	}
}

func willRetry(task *model.Task, run *model.Run) bool {
	return !task.Kind.IsService() && retry.ShouldRetry(task, run)
}

// scheduleFollowup starts the retry or restart the task's policy asks for.
// retryStop closes when the task is stopped or removed, which ends a retry waiting
// out its delay.
func (m *defaultTaskManager) scheduleFollowup(task *model.Task, run *model.Run, nextRestartAttempt int, retryStop <-chan struct{}) {
	copiedRun := run.Copy()
	switch {
	case task.Kind.IsService() && retry.ShouldRestart(task, run):
		m.wg.Add(1)
		go func() {
			defer crashguard.Guard()
			defer m.wg.Done()
			m.scheduleRestart(task, copiedRun, nextRestartAttempt)
		}()
	case copiedRun.RetryAt != nil:
		m.startRetry(task, copiedRun, retryStop)
	}
}

func (m *defaultTaskManager) startRetry(task *model.Task, failedRun *model.Run, stop <-chan struct{}) {
	m.wg.Add(1)
	go func() {
		defer crashguard.Guard()
		defer m.wg.Done()
		m.scheduleRetry(task, failedRun, stop)
	}()
}

// publishRun's errMsg becomes RunEvent.Error, the notification body for runs that
// never executed.
func (m *defaultTaskManager) publishRun(eventType events.EventType, run *model.Run, errMsg string) {
	m.eventBus.Publish(eventType, events.RunEvent{
		Run:   run.Copy(),
		Error: errMsg,
	})
}

// publishTerminal publishes the terminal event once the row enqueued before it can
// be read from storage. Persistence is async, so without the Flush a subscriber
// reading the run would see a stale row: `runwisp run` would report a failed run
// as "running" with exit code 0.
func (m *defaultTaskManager) publishTerminal(run *model.Run, errMsg string) {
	m.persistence.Flush()
	m.publishRun(events.EventRunFailed, run, errMsg)
}

// publishServiceFatal announces that the supervisor gave up on an instance.
func (m *defaultTaskManager) publishServiceFatal(taskName string, instanceIndex, attempts, lastExitCode int) {
	m.eventBus.Publish(events.EventServiceFatal, events.ServiceFatalEvent{
		TaskName:      taskName,
		InstanceIndex: instanceIndex,
		Attempts:      attempts,
		LastExitCode:  lastExitCode,
	})
}

// GetActiveRuns returns copies, since the execute goroutine writes the live run.
// Cancel and ForceKill still act on the real one.
func (m *defaultTaskManager) GetActiveRuns(taskName string) []*ActiveRun {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return nil
	}
	runs := make([]*ActiveRun, len(ts.active))
	for i, ar := range ts.active {
		snapshot := *ar
		if ar.Run != nil {
			snapshot.Run = ar.Run.Copy()
		}
		runs[i] = &snapshot
	}
	return runs
}

// GetActiveRunCount is 0 for an unknown task.
func (m *defaultTaskManager) GetActiveRunCount(taskName string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return 0
	}
	return len(ts.active)
}

// WaitIdle blocks until taskName has no active runs or ctx ends.
func WaitIdle(ctx context.Context, r interface{ GetActiveRunCount(string) int }, taskName string) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for r.GetActiveRunCount(taskName) > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// StopTask cancels a task's active runs, drops its queued ones and ends retries
// waiting out their delay, so nothing starts right behind the stop. The cron
// schedule is untouched. Idempotent. Cancelled runs end with ReasonStopped, which
// is never retried.
func (m *defaultTaskManager) StopTask(taskName string) error {
	var orphanedRuns []*model.Run
	defer func() { m.retireOrphaned(orphanedRuns) }()
	m.mu.Lock()
	defer m.mu.Unlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, taskName)
	}
	if ts.task.Kind.IsService() {
		return fmt.Errorf(errTaskIsServiceFmt, taskName)
	}
	ts.cancelPendingRetries()
	ts.cancelActive()
	if ts.cond != nil {
		orphanedRuns = m.finalizeOrphanedQueue(ts)
		ts.cond.Broadcast()
	}
	return nil
}

// TerminateRun stops a run. A queued one ends stopped without starting.
func (m *defaultTaskManager) TerminateRun(runID string) error {
	found := m.stopRun(func(_ *model.Task, r *model.Run) bool { return r.ID == runID }, 0, false)
	if !found {
		return fmt.Errorf("run not found: %s", runID)
	}
	return nil
}

// StopRunByExecutionID stops the run with that station execution ID, or a service
// instance by its run ID. force kills at once; a positive grace kills after grace,
// if that comes before the graceful-stop window ends. A queued run ends stopped
// without starting.
func (m *defaultTaskManager) StopRunByExecutionID(executionID string, grace time.Duration, force bool) error {
	found := m.stopRun(func(task *model.Task, r *model.Run) bool { return matchesExecution(task, r, executionID) }, grace, force)
	if !found {
		return fmt.Errorf("run not found for external execution id: %s", executionID)
	}
	return nil
}

// stopRun stops the first queued or active run that matches and reports whether
// there was one.
func (m *defaultTaskManager) stopRun(matches func(*model.Task, *model.Run) bool, grace time.Duration, force bool) bool {
	// Deferred before the lock, so it runs after Unlock (see retireOrphaned).
	var dequeued *model.Run
	defer func() {
		if dequeued != nil {
			m.gate.onComplete(dequeued.ID)
			m.publishTerminal(dequeued, "")
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, ts := range m.allTaskStates() {
		if i := slices.IndexFunc(ts.queue, func(r *model.Run) bool { return matches(ts.task, r) }); i >= 0 {
			dequeued = ts.queue[i]
			ts.queue = slices.Delete(ts.queue, i, i+1)
			m.endUnstarted(ts.task, dequeued, model.ReasonStopped)
			return true
		}
		for _, ar := range ts.active {
			if !matches(ts.task, ar.Run) {
				continue
			}
			ar.Cancel()
			switch {
			case force && ar.ForceKill != nil:
				ar.ForceKill()
			case grace > 0:
				time.AfterFunc(grace, func() { m.forceKillIfActive(ts, ar) })
			}
			return true
		}
	}
	return false
}

func matchesExecution(task *model.Task, run *model.Run, executionID string) bool {
	if run.ExecutionID != nil {
		return *run.ExecutionID == executionID
	}
	return task.Kind.IsService() && run.ID == executionID
}

// forceKillIfActive is safe from pid reuse: a run stays active until its process
// is reaped.
func (m *defaultTaskManager) forceKillIfActive(ts *taskState, ar *ActiveRun) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ar.ForceKill != nil && slices.Contains(ts.active, ar) {
		ar.ForceKill()
	}
}
