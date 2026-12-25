// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/services"
)

type ActiveRun struct {
	Run    *model.Run
	Cancel context.CancelFunc
	// ForceKill SIGKILLs the process at once. Set by the executor after the
	// start; nil for backends without a process.
	ForceKill func()
	StartedAt time.Time
	// def is the definition the run was started from; see cancelOutdated.
	def *model.Task
	// cancelled latches once the kill overlap policy picked this run. A later
	// trigger must not count the same dying run again, or the live runs would
	// grow past max_concurrent. Guarded by m.mu.
	cancelled bool
}

// taskState is a task's runtime state, guarded by m.mu.
type taskState struct {
	task   *model.Task
	active []*ActiveRun

	// queue holds runs waiting for a free slot under PolicyQueue.
	queue []*model.Run
	cond  *sync.Cond

	// supervisor is set for services. A service reloaded into a plain task keeps
	// its own, stopped.
	supervisor *services.Supervisor

	// removed latches when RemoveTask moves the state to removedTasks. It ends
	// the queue loop and has reapRetiredTaskState drop the state after the last
	// run. Cleared when UpsertTask revives the task.
	removed bool

	// queueDraining: a queueProcessLoop is alive. UpsertTask goes by this, since
	// cond stays set after the loop has exited.
	queueDraining bool

	// retryStop is closed to cancel retries waiting out their delay, then reset
	// to nil. A run captures it when it starts, so a stop between the run's end
	// and its retry still cancels that retry.
	retryStop chan struct{}

	// bookkeepingStop: the daemon stopped the supervisor, by removing the task or
	// turning it into a plain one. Only such a stop is undone when the service is
	// revived. An operator's stop must survive a reload, so StopService and
	// RestartServiceInstances clear this.
	bookkeepingStop bool

	// Skip streaks (see noteCreated, endStreak). tailID is the newest run and
	// tailStreak its streak, once it ended skipped. joinID is a run created right
	// after a skipped one, joinStreak that run's streak. In memory only: a
	// restart starts a new streak.
	tailID, tailStreak, joinID, joinStreak string
}

// running counts the runs that take a max_concurrent slot. A reply to an agent
// chat takes none, so it never holds up the schedule. The caller holds m.mu.
func (ts *taskState) running() int {
	n := 0
	for _, ar := range ts.active {
		if !ar.Run.IsReply() {
			n++
		}
	}
	return n
}

// cancelActive's caller holds m.mu.
func (ts *taskState) cancelActive() {
	for _, ar := range ts.active {
		ar.Cancel()
	}
}

// cancelOutdated cancels a service's instances that the current definition no
// longer has or that were started from one whose process would differ. It
// compares with what each instance runs, so repeating it restarts nothing. The
// caller holds m.mu.
func (ts *taskState) cancelOutdated() {
	for _, ar := range ts.active {
		if ar.Run.InstanceIndex >= ts.supervisor.Instances() || ar.def.SpawnDiffers(ts.task) {
			ar.Cancel()
		}
	}
}

// noteCreated lets a new run continue the streak of the run before it. The caller
// holds m.mu.
func (ts *taskState) noteCreated(runID string) {
	if ts.tailStreak != "" {
		ts.joinID, ts.joinStreak = runID, ts.tailStreak
	}
	ts.tailID, ts.tailStreak = runID, ""
}

// endStreak returns the ended run's streak: that of the run created before it when
// both ended skipped, its own ID when it starts one, nil when it isn't skipped. A
// run that ends before its predecessor starts a new streak. The caller holds m.mu.
func (ts *taskState) endStreak(ended *model.Run) *string {
	join := ""
	if ts.joinID == ended.ID {
		join, ts.joinID = ts.joinStreak, ""
	}
	if !ended.IsSkip() {
		return nil
	}
	id := ended.ID
	if join != "" {
		id = join
	}
	if ts.tailID == ended.ID {
		ts.tailStreak = id
	}
	return &id
}

// retryStopChan returns the channel whose close cancels retries of runs started
// now. The caller holds m.mu.
func (ts *taskState) retryStopChan() chan struct{} {
	if ts.retryStop == nil {
		ts.retryStop = make(chan struct{})
	}
	return ts.retryStop
}

// cancelPendingRetries' caller holds m.mu.
func (ts *taskState) cancelPendingRetries() {
	if ts.retryStop != nil {
		close(ts.retryStop)
		ts.retryStop = nil
	}
}

type concurrencyAction int

const (
	actionStart     concurrencyAction = iota // start the run immediately
	actionQueued                             // run was enqueued; do not start
	actionRejected                           // run was rejected (policy: skip)
	actionQueueFull                          // queue at max_queued; drop new firing
)

// evaluateConcurrency decides whether a run can start and changes the queue to
// match. The caller holds m.mu.
func (m *defaultTaskManager) evaluateConcurrency(ts *taskState, run *model.Run, concurrencyLimit int) (concurrencyAction, error) {
	// A free slot starts the run, except when others already queue: between a slot
	// freeing and queueProcessLoop taking the lock, a new trigger would jump the
	// line.
	queuePending := ts.task.OnOverlap == model.PolicyQueue && len(ts.queue) > 0
	if ts.running() < concurrencyLimit && !queuePending {
		return actionStart, nil
	}

	switch ts.task.OnOverlap {
	case model.PolicySkip:
		return actionRejected, ErrOverlapSkipped
	case model.PolicyQueue:
		if maxQueued := ts.task.MaxQueuedValue(); len(ts.queue) >= maxQueued {
			return actionQueueFull, fmt.Errorf("%w (%d pending) for task %s", ErrQueueFull, maxQueued, ts.task.Name)
		}
		ts.queue = append(ts.queue, run)
		ts.cond.Signal()
		slog.Debug("Task queued", "name", ts.task.Name, "active", ts.running(), "limit", concurrencyLimit, "queue", len(ts.queue))
		return actionQueued, nil
	case model.PolicyKill:
		m.cancelExcessRuns(ts, concurrencyLimit)
		return actionStart, nil
	default:
		return actionStart, nil
	}
}

// cancelExcessRuns cancels the oldest runs until active returns to the limit once
// they exit. Only runs not cancelled yet count, both as victims and towards the
// budget: re-cancelling a dying one would let active grow, and counting it would
// kill healthy runs.
func (m *defaultTaskManager) cancelExcessRuns(ts *taskState, concurrencyLimit int) {
	live := 0
	for _, ar := range ts.active {
		if !ar.cancelled && !ar.Run.IsReply() {
			live++
		}
	}
	needed := live - concurrencyLimit + 1
	for _, ar := range ts.active {
		if needed <= 0 {
			break
		}
		if ar.cancelled || ar.Run.IsReply() {
			continue
		}
		ar.cancelled = true
		slog.Info("Terminating run to make room", "run", ar.Run.ID, "task", ts.task.Name)
		ar.Cancel()
		needed--
	}
}

// queueProcessLoop starts queued runs as slots open. It holds m.mu except inside
// cond.Wait. It takes the state, not the name: if a reload removed the task before
// this first ran, a failed lookup would leave queueDraining set for good.
func (m *defaultTaskManager) queueProcessLoop(ts *taskState) {
	defer crashguard.Guard()
	defer m.wg.Done()
	m.mu.Lock()
	defer m.mu.Unlock()

	defer func() { ts.queueDraining = false }()
	for {
		for len(ts.queue) == 0 || ts.running() >= ts.task.MaxConcurrentValue() {
			if m.isShutdown.Load() || ts.removed || ts.task.OnOverlap != model.PolicyQueue {
				return
			}
			ts.cond.Wait()
		}
		// Check again after the inner loop. Shutdown and RemoveTask can wake us with
		// a free slot and a queued run, and one started now would miss the single
		// cancel pass: an orphaned process and a drain that never ends. A reload
		// that dropped the queue policy ends the loop here too.
		if m.isShutdown.Load() || ts.removed || ts.task.OnOverlap != model.PolicyQueue {
			return
		}
		queued := ts.queue[0]
		ts.queue = ts.queue[1:]
		m.startRun(ts.task, queued)
	}
}
