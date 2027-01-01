// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runtime decides when and how tasks run: scheduling, concurrency, retries,
// service supervision, reload, catch-up and retention. The task manager is the
// only writer of a run's lifecycle; everyone else observes through events or
// storage.
package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/bootid"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/services"
)

const (
	// persistenceChannelSize fits a burst such as the pending runs replayed at
	// boot, in well under 1 MB.
	persistenceChannelSize = 1024
	errTaskNotFoundFmt     = "%w: %s"
	errTaskNotServiceFmt   = "%w: %s"
	errTaskIsServiceFmt    = "task %s is a service, not a task"
)

const serviceHealthPollInterval = 250 * time.Millisecond

// ErrShuttingDown is returned by TriggerRunWithOptions once shutdown has begun. A
// run that slipped past the single cancel pass would never be cancelled: its
// process would be orphaned and the drain would hang.
var ErrShuttingDown = errors.New("task manager is shutting down")

// The wrapped message names the task.
var (
	ErrTaskNotFound   = errors.New("task not found")
	ErrTaskNotService = errors.New("task is not a service")
	ErrServiceStopped = errors.New("service is stopped")
)

// TriggerRunOptions are the parts of a trigger most callers leave zero.
type TriggerRunOptions struct {
	TriggeredBy  model.TriggeredBy
	ExecutionID  string
	RetryAttempt int
	RetryOfRunID *string
	// InstanceIndex is the slot of a service instance; nil for tasks.
	InstanceIndex *int
	// Params are the operator's values. Nil on automatic firings, which use the
	// declared defaults. See model.ResolveParamValues for a nil value.
	Params map[string]*string
	// ScheduledAt is a jittered run's cron tick. It becomes CreatedAt, so the
	// delay to StartedAt shows the jitter. Zero means now. Tasks only.
	ScheduledAt time.Time
	// Overlay is model.Run.Overlay.
	Overlay func(*model.Task)
}

var _ TaskManager = (*defaultTaskManager)(nil)

type defaultTaskManager struct {
	executor executor.Executor
	// tasks is the only map a lookup by name may read. RemoveTask takes a task out
	// at once, so nobody can start it again by name while its runs drain.
	tasks map[string]*taskState
	// removedTasks holds removed tasks whose runs are still draining, so that
	// retirement, force-kill and shutdown still reach them and UpsertTask can
	// reattach the state, active list included, if the name comes back. Never
	// consulted for a lookup by name.
	removedTasks map[string]*taskState
	persistence  *PersistenceCoordinator
	eventBus     *events.Bus
	clock        func() time.Time
	mu           sync.RWMutex
	isShutdown   atomic.Bool
	// deadlineExceeded is set BEFORE the shutdown force-kill, so a run that ends
	// by it is recorded as ReasonDaemonStopped.
	deadlineExceeded atomic.Bool
	wg               sync.WaitGroup
	// shutdownCtx is cancelled before the wg drain. Goroutines in waitForDelay
	// (retry, restart) select on it. Waiting for persistence instead would be
	// circular: it shuts down only after the drain.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
	gate           *jitterGate
	// schedulePaused is the scheduler's pause check, nil until wired. Only
	// triggerJittered asks it, for a fire that waited in the gate.
	schedulePaused func(string) bool
	// daemonLocation is the [daemon] timezone for health check crons without
	// their own; nil means time.Local.
	daemonLocation *time.Location
}

func (m *defaultTaskManager) SetSchedulePaused(fn func(string) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.schedulePaused = fn
}

// SetDaemonLocation takes effect on running health watchers, which read the zone
// on every tick, without recycling the service.
func (m *defaultTaskManager) SetDaemonLocation(loc *time.Location) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.daemonLocation = loc
}

func (m *defaultTaskManager) location() *time.Location {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cmp.Or(m.daemonLocation, time.Local)
}

// NewTaskManager needs a non-nil clock.
func NewTaskManager(exec executor.Executor, bus *events.Bus, clock func() time.Time) TaskManager {
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	m := &defaultTaskManager{
		executor:       exec,
		tasks:          make(map[string]*taskState),
		removedTasks:   make(map[string]*taskState),
		persistence:    NewPersistenceCoordinator(persistenceChannelSize),
		eventBus:       bus,
		clock:          clock,
		shutdownCtx:    shutdownCtx,
		shutdownCancel: shutdownCancel,
	}
	m.gate = newJitterGate(clock, m.triggerJittered)

	exec.SetRunWatcher(m.watchRun)
	return m
}

// BindPersistenceHook also wires the executor's callbacks, which give the manager
// each run's ForceKill and process group.
func (m *defaultTaskManager) BindPersistenceHook(hook RunPersistenceHook) {
	m.persistence.BindHook(hook)
	m.executor.SetRunUpdateCallback(m.persistence.PersistExisting)
	m.executor.SetOnProcessStarted(m.registerProcess)
	m.executor.SetAgentHooks(executor.AgentHooks{Session: m.registerAgentSession, Waiting: m.registerAgentWaiting, ShuttingDown: m.isShutdown.Load})
}

// Persist applies write off the caller's goroutine, in order with the run
// transitions: what is enqueued before a run ends is stored by the time its
// terminal event is published.
func (m *defaultTaskManager) Persist(write func(ctx context.Context)) {
	m.persistence.Persist(write)
}

// registerProcess keeps the run's ForceKill for shutdown and stores its process
// group, so a daemon booting after a crash can stop it (see stopOrphanedRuns).
// Called from the executor goroutine right after the process starts.
func (m *defaultTaskManager) registerProcess(runID string, proc *executor.Process) {
	if proc.ForceKill == nil && proc.Pid <= 0 {
		return
	}
	// Read before taking the lock, as it is file I/O. "" (process gone or
	// unreadable) records nothing, so boot never kills on a guess.
	var start string
	if proc.Pid > 0 {
		start = bootid.Process(proc.Pid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ar := m.activeRunLocked(runID)
	if ar == nil {
		return
	}
	if proc.ForceKill != nil {
		ar.ForceKill = proc.ForceKill
	}
	if start != "" {
		ar.Run.Pgid, ar.Run.ProcessStart = proc.Pid, start
		m.persistence.PersistExisting(ar.Run)
	}
}

// activeRunLocked returns nil when no run in flight has the ID. The caller holds
// m.mu (either mode).
func (m *defaultTaskManager) activeRunLocked(runID string) *ActiveRun {
	for _, ts := range m.allTaskStates() {
		for _, ar := range ts.active {
			if ar.Run.ID == runID {
				return ar
			}
		}
	}
	return nil
}

// allTaskStates includes removed tasks that are still draining, for bookkeeping
// that must reach every run in flight. Never resolve a name with it. The caller
// holds m.mu (either mode).
func (m *defaultTaskManager) allTaskStates() []*taskState {
	return slices.AppendSeq(slices.Collect(maps.Values(m.tasks)), maps.Values(m.removedTasks))
}

// taskStateFor also finds removed tasks that are still draining. The caller holds
// m.mu (either mode).
func (m *defaultTaskManager) taskStateFor(name string) *taskState {
	if ts, ok := m.tasks[name]; ok {
		return ts
	}
	return m.removedTasks[name]
}

func (m *defaultTaskManager) UpsertTask(task *model.Task) {
	// Deferred before taking the lock, so it runs after Unlock (see
	// retireOrphaned).
	var orphanedRuns []*model.Run
	defer func() { m.retireOrphaned(orphanedRuns) }()
	m.mu.Lock()
	defer m.mu.Unlock()
	orphanedRuns = m.upsertTaskLocked(task)
}

// MutateTask applies mutate to a copy of the live definition and installs it under
// one lock, so a concurrent reload isn't overwritten. found is false, and mutate
// not called, for a task GetTask doesn't find. An error from mutate aborts.
func (m *defaultTaskManager) MutateTask(taskName string, mutate func(*model.Task) error) (found bool, err error) {
	var orphanedRuns []*model.Run
	defer func() { m.retireOrphaned(orphanedRuns) }()
	m.mu.Lock()
	defer m.mu.Unlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return false, nil
	}
	taskCopy := *ts.task
	if mutateErr := mutate(&taskCopy); mutateErr != nil {
		return true, mutateErr
	}
	orphanedRuns = m.upsertTaskLocked(&taskCopy)
	return true, nil
}

// upsertTaskLocked returns the queued runs the change orphaned, which the caller
// retires once m.mu is released. The caller holds m.mu.
func (m *defaultTaskManager) upsertTaskLocked(task *model.Task) []*model.Run {
	var orphanedRuns []*model.Run

	taskCopy := *task
	ts, exists := m.tasks[task.Name]
	if !exists {
		if draining, ok := m.removedTasks[task.Name]; ok {
			// Reattach the state of a removed task that is still draining, so its runs
			// keep counting against the concurrency and instance limits.
			delete(m.removedTasks, task.Name)
			ts = draining
			ts.removed = false
		} else {
			ts = &taskState{}
		}
		m.tasks[task.Name] = ts
	}
	// The supervisor gave up on the old command, not on this one.
	if ts.supervisor != nil && ts.task.SpawnDiffers(task) {
		ts.supervisor.ClearFatal()
	}
	ts.task = &taskCopy

	if task.Kind.IsService() {
		m.upsertSupervisor(ts, task)
	} else if ts.supervisor != nil {
		// A service became a plain task. Late exits still report to its supervisor,
		// which is stopped as bookkeeping only: reviving the service must follow
		// Autostart, not this stop.
		ts.supervisor.MarkStopped()
		ts.bookkeepingStop = true
	}

	if task.OnOverlap == model.PolicyQueue {
		if ts.cond == nil {
			ts.cond = sync.NewCond(&m.mu)
		}
		// Gate on queueDraining, not on cond == nil: after a remove and re-add cond
		// is set but the goroutine has exited.
		if !ts.queueDraining {
			ts.queueDraining = true
			m.wg.Add(1)
			go m.queueProcessLoop(ts)
		}
		// The loop may be parked against the old max_concurrent.
		ts.cond.Broadcast()
	} else if ts.cond != nil {
		// The task left the queue policy, so nothing would start its queued runs.
		// End them, and always wake the loop: it only re-checks the policy around
		// cond.Wait().
		orphanedRuns = m.finalizeOrphanedQueue(ts)
		ts.cond.Broadcast()
	}
	return orphanedRuns
}

// upsertSupervisor's caller holds m.mu.
func (m *defaultTaskManager) upsertSupervisor(ts *taskState, task *model.Task) {
	healthyAfter := model.OrDefault(task.HealthyAfter, config.DefaultHealthyAfter)
	if ts.supervisor == nil {
		ts.supervisor = services.NewSupervisor(task.Name, task.Instances, healthyAfter, !task.Autostart, m.clock)
		return
	}
	ts.supervisor.SetInstances(task.Instances)
	ts.supervisor.SetHealthyAfter(healthyAfter)
	// The daemon stopped it only as bookkeeping, so follow the new
	// definition's Autostart like a fresh supervisor.
	if ts.bookkeepingStop {
		if task.Autostart {
			ts.supervisor.MarkRunning()
		}
		ts.bookkeepingStop = false
	}
}

// finalizeOrphanedQueue ends every queued run and returns them for retireOrphaned.
// The caller holds m.mu.
func (m *defaultTaskManager) finalizeOrphanedQueue(ts *taskState) []*model.Run {
	if len(ts.queue) == 0 {
		return nil
	}
	runs := make([]*model.Run, 0, len(ts.queue))
	for _, run := range ts.queue {
		m.endUnstarted(nil, run, model.ReasonSkipped)
		runs = append(runs, run)
	}
	ts.queue = nil
	return runs
}

// retireOrphaned takes runs ended by finalizeOrphanedQueue out of the jitter gate
// and publishes their terminal events. Callers defer it before taking m.mu so it
// runs after Unlock: the gate's lock comes before m.mu, and a subscriber that
// re-enters the manager would deadlock.
func (m *defaultTaskManager) retireOrphaned(runs []*model.Run) {
	for _, r := range runs {
		m.gate.onComplete(r.ID)
		m.publishTerminal(r, "")
	}
}

// RemoveTask drops a task a reload removed. The name stops resolving the moment
// this returns, whatever is still in flight, so neither the station nor a pending
// retry can act on it.
//
// Services have their instances cancelled. Cron runs in flight finish under the
// definition they captured, tracked in removedTasks until the last one retires.
func (m *defaultTaskManager) RemoveTask(taskName string) {
	var orphanedRuns []*model.Run
	defer func() { m.retireOrphaned(orphanedRuns) }()
	m.mu.Lock()
	defer m.mu.Unlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return
	}
	// What the executor keeps for the task goes once no run uses it: now, or when
	// the last draining run retires (reapRetiredTaskState).
	defer func() {
		if len(ts.active) == 0 {
			m.executor.ForgetTask(ts.task)
		}
	}()
	ts.removed = true
	ts.cancelPendingRetries()

	// Queued runs are stored as 'pending', so end them here or the rows would
	// stay that way.
	if ts.cond != nil {
		orphanedRuns = m.finalizeOrphanedQueue(ts)
		ts.cond.Broadcast()
	}

	// Stop the supervisor so the exit handler doesn't refill the slots.
	if ts.task.Kind.IsService() && ts.supervisor != nil {
		ts.supervisor.MarkStopped()
		ts.bookkeepingStop = true
		ts.cancelActive()
	}

	delete(m.tasks, taskName)
	if len(ts.active) > 0 {
		m.removedTasks[taskName] = ts
	}
}

// ListServiceTasks returns copies. The station integration adds them to
// tasks.sync, since services made by service:apply are not in the TOML snapshot.
func (m *defaultTaskManager) ListServiceTasks() []*model.Task {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]*model.Task, 0, len(m.tasks))
	for _, ts := range m.tasks {
		if ts.task == nil || !ts.task.Kind.IsService() {
			continue
		}
		taskCopy := *ts.task
		out = append(out, &taskCopy)
	}
	return out
}

// GetTask returns a copy.
func (m *defaultTaskManager) GetTask(taskName string) (*model.Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return nil, false
	}

	taskCopy := *ts.task
	return &taskCopy, true
}

func (m *defaultTaskManager) TriggerRunWithOptions(taskName string, options TriggerRunOptions) (*model.Run, error) {
	m.mu.Lock()
	// Publish the terminal event of a run that never executes only after Unlock:
	// its subscribers re-enter the manager (station bridge, ServiceSnapshot) and
	// would deadlock. Defers are LIFO, so this one runs last. EventRunCreated
	// stays inline: it has no such subscriber and must precede run.started.
	var publishTerminal func()
	defer func() {
		if publishTerminal != nil {
			publishTerminal()
		}
	}()
	defer m.mu.Unlock()

	// Shutdown sets isShutdown before it takes m.mu for the cancel pass. So a
	// trigger either commits before that pass and is cancelled by it, or sees the
	// flag here.
	if m.isShutdown.Load() {
		return nil, ErrShuttingDown
	}

	ts, exists := m.tasks[taskName]
	if !exists {
		return nil, fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, taskName)
	}

	triggeredBy := options.TriggeredBy
	if triggeredBy == "" {
		triggeredBy = model.TriggeredByService
	}

	var executionID *string
	if options.ExecutionID != "" {
		executionID = new(options.ExecutionID)
	}

	// Resolve before any row is stored, so a bad value leaves no phantom run. An
	// empty result becomes nil.
	resolvedParams, err := model.ResolveParamValues(ts.task.Parameters, options.Params)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidParams, err)
	}
	if len(resolvedParams) == 0 {
		resolvedParams = nil
	}

	isService := ts.task.Kind.IsService()
	var instanceIndex int
	if isService {
		if instanceIndex, err = m.reserveServiceInstanceLocked(taskName, ts, options.InstanceIndex); err != nil {
			return nil, err
		}
	}

	// A jittered run is created at its tick though it starts later.
	createdAt := m.clock()
	if !isService && !options.ScheduledAt.IsZero() {
		createdAt = options.ScheduledAt
	}

	run := &model.Run{
		ID:            ulid.Make().String(),
		ExecutionID:   executionID,
		TaskName:      taskName,
		Status:        model.PhasePending,
		TriggeredBy:   triggeredBy,
		CreatedAt:     createdAt,
		RetryAttempt:  options.RetryAttempt,
		RetryOfRunID:  options.RetryOfRunID,
		InstanceIndex: instanceIndex,
		Params:        resolvedParams,
		Overlay:       options.Overlay,
	}

	ts.noteCreated(run.ID)
	m.persistence.PersistNew(run)
	m.publishRun(events.EventRunCreated, run, "")

	if !isService {
		action, actionErr := m.evaluateConcurrency(ts, run, ts.task.MaxConcurrentValue())
		switch action {
		case actionRejected, actionQueueFull:
			m.endRejected(ts, run, action)
			publishTerminal = func() { m.publishTerminal(run, "") }
			return run.Copy(), actionErr
		case actionQueued:
			// A copy, so the caller can't race queueProcessLoop.
			return run.Copy(), nil
		case actionStart:
			// PolicyKill: the oldest run is already cancelled. Leave it in active until
			// its goroutine cleans up, so the count stays right.
		}
	}

	// Copy before startRun: from then on the run's goroutine writes its fields.
	snapshot := run.Copy()
	m.startRun(ts.task, run)
	return snapshot, nil
}

// endRejected ends and saves a run the overlap policy turned away. The caller
// holds m.mu and publishes the terminal event after releasing it.
func (m *defaultTaskManager) endRejected(ts *taskState, run *model.Run, action concurrencyAction) {
	reason := model.ReasonSkipped
	if action == actionQueueFull {
		reason = model.ReasonQueueFull
	}
	run.End(run.TaskFor(ts.task), reason, -1, m.clock())
	run.StreakID = ts.endStreak(run)
	m.persistence.PersistExisting(run)
}

// reserveServiceInstanceLocked refuses a stopped service under the lock that
// reserves the slot, so a racing StopService can't leave an instance running. The
// caller holds m.mu.
func (m *defaultTaskManager) reserveServiceInstanceLocked(taskName string, ts *taskState, requested *int) (int, error) {
	if ts.supervisor.IsStopped() {
		return 0, fmt.Errorf("%w: %s", ErrServiceStopped, taskName)
	}
	return ts.supervisor.Reserve(requested)
}

// ScheduleJitteredRun submits a jittered cron fire to the gate. tick is the cron
// tick, slot the latest start, window how old a gate run may get before it no
// longer blocks this one. Once shutdown has begun the fire is dropped, and
// catch-up finds the tick at the next boot.
func (m *defaultTaskManager) ScheduleJitteredRun(taskName string, tick, slot time.Time, window time.Duration) {
	m.gate.submit(taskName, tick, slot, window)
}

// triggerJittered starts a run for the gate and reports whether it started or
// queued, so the gate tracks it. The gate holds its own lock, and
// TriggerRunWithOptions takes m.mu beneath it.
//
// A fire can outlive a hold, removal or pause of its task inside the gate, which
// nothing else can cancel. So it is refused here, or a held task would run twice,
// once by the system cron. Manual triggers of a held task stay allowed.
func (m *defaultTaskManager) triggerJittered(taskName string, tick time.Time) (string, bool) {
	m.mu.RLock()
	ts, exists := m.tasks[taskName]
	stale := !exists || ts.task.Held()
	schedulePaused := m.schedulePaused
	m.mu.RUnlock()
	// Asked outside m.mu: the scheduler's lock is a leaf (gate.mu, then
	// scheduler.mutex), never taken with the manager lock held.
	if stale || (schedulePaused != nil && schedulePaused(taskName)) {
		return "", false
	}

	run, err := m.TriggerRunWithOptions(taskName, TriggerRunOptions{
		TriggeredBy: model.TriggeredByCron,
		ScheduledAt: tick,
	})
	if err != nil {
		if !errors.Is(err, ErrShuttingDown) && !isBusy(err) {
			slog.Error("Jittered run failed to start", "task", taskName, "err", err)
		}
		return "", false
	}
	return run.ID, true
}

// RecordSkippedFiring stores an audit row for a firing the runtime suppressed,
// such as a DST duplicate.
func (m *defaultTaskManager) RecordSkippedFiring(taskName string, reason model.EndReason, triggeredBy model.TriggeredBy) error {
	return m.recordPhantomRun(taskName, m.clock(), reason, triggeredBy, "")
}

// RecordMissedRun stores a "missed" run for a downtime gap and publishes a failure
// event with reason as its text. The run is stamped with the latest missed tick,
// not now, so the next restart anchors there and doesn't alert again.
func (m *defaultTaskManager) RecordMissedRun(taskName string, scheduledAt time.Time, reason string) error {
	return m.recordPhantomRun(taskName, scheduledAt, model.ReasonMissed, model.TriggeredByCron, reason)
}

// recordPhantomRun stores a run that never executes, ended the instant it was
// created. errText becomes RunEvent.Error, the notification body. The event is
// published after m.mu is released (see TriggerRunWithOptions).
func (m *defaultTaskManager) recordPhantomRun(taskName string, at time.Time, reason model.EndReason, triggeredBy model.TriggeredBy, errText string) error {
	m.mu.Lock()
	var run *model.Run
	defer func() {
		if run != nil {
			m.publishTerminal(run, errText)
		}
	}()
	defer m.mu.Unlock()

	ts, exists := m.tasks[taskName]
	if !exists {
		return fmt.Errorf(errTaskNotFoundFmt, ErrTaskNotFound, taskName)
	}

	run = &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    taskName,
		Status:      model.PhasePending,
		TriggeredBy: triggeredBy,
		CreatedAt:   at,
	}
	ts.noteCreated(run.ID)
	m.persistence.PersistNew(run)
	m.publishRun(events.EventRunCreated, run, "")
	run.End(ts.task, reason, -1, at)
	run.StreakID = ts.endStreak(run)
	m.persistence.PersistExisting(run)
	return nil
}
