// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"log/slog"

	cron "github.com/netresearch/go-cron"
	"github.com/runwisp/runwisp/apps/runwisp/internal/crashguard"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/jitter"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// The wrapped message names the reason.
var ErrNotPausable = errors.New("schedule cannot be paused")

// ErrInvalidParams rejects values that don't fit the task's declared params; the
// wrapped message names the offending one.
var ErrInvalidParams = errors.New("invalid parameters")

// ErrOverlapSkipped and ErrQueueFull reject a trigger because the task is busy.
// The run is still recorded, as skipped or queue_full.
var (
	ErrOverlapSkipped = errors.New("task already running, skipping (policy: skip)")
	ErrQueueFull      = errors.New("queue full")
)

type ScheduleResult struct {
	Scheduled int
	// Held counts tasks whose schedule a live system cron still fires. Boot
	// reports it, or a box with every job held would look like one with nothing
	// to do.
	Held     int
	Warnings []string
}

// Scheduler triggers tasks on their cron schedules. When a DST fall-back repeats
// wall-clock time, the second firing is recorded as "dst_skipped" and not run.
type Scheduler struct {
	cron        *cron.Cron
	location    *time.Location
	taskManager RunTrigger
	tasks       map[string]*model.Task
	entryIDs    map[string]cron.EntryID
	// firedTicks holds, per task, the wall-clock seconds already fired in the
	// current wall hour. A repeat is the DST fall-back duplicate.
	firedTicks map[string]*firedHour
	// jitterPlans is rebuilt only when a reload changes the task set, so a task
	// starts at the same place every day. Tasks without jitter are absent.
	jitterPlans map[string]jitterPlan
	// paused maps a task to when it was paused. Its cron entry stays, so
	// reloads, holds and jitter need no special case; fireOnce drops its ticks.
	// pauses persists this; nil keeps it in memory.
	paused  map[string]time.Time
	pauses  *storage.SQLiteDatabase
	now     func() time.Time
	mutex   sync.Mutex
	started bool
}

// jitterPlan is a task's slot offset and window, and the schedule from which the
// gap to the next tick is read at every fire, to clamp both.
type jitterPlan struct {
	offset   time.Duration
	window   time.Duration
	schedule cron.Schedule
}

// wallSecond is t's wall-clock reading as a UTC time, so two firings compare equal
// across a DST offset change. It keeps seconds: with a 6-field spec, :00 and :30
// of a minute are not duplicates.
func wallSecond(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// firedHour is the wall-clock seconds fired within one wall hour, the span a DST
// fall-back can repeat.
type firedHour struct {
	hour  time.Time
	ticks map[time.Time]struct{}
}

// repeat records a firing at wall and reports whether that second already fired in
// its wall hour. The set resets when the hour changes.
func (f *firedHour) repeat(wall time.Time) bool {
	if hour := wall.Truncate(time.Hour); f.ticks == nil || !f.hour.Equal(hour) {
		f.hour, f.ticks = hour, make(map[time.Time]struct{})
	}
	if _, seen := f.ticks[wall]; seen {
		return true
	}
	f.ticks[wall] = struct{}{}
	return false
}

// NewScheduler evaluates crons in location; nil means UTC. A nil clock means
// time.Now.
func NewScheduler(taskManager RunTrigger, tasks map[string]*model.Task, location *time.Location, clock func() time.Time) *Scheduler {
	if location == nil {
		location = time.UTC
	}
	if clock == nil {
		clock = time.Now
	}
	scheduler := &Scheduler{
		cron:        newCronEngine(cron.RealClock{}),
		location:    location,
		taskManager: taskManager,
		tasks:       tasks,
		entryIDs:    make(map[string]cron.EntryID),
		firedTicks:  make(map[string]*firedHour),
		jitterPlans: make(map[string]jitterPlan),
		paused:      make(map[string]time.Time),
		now:         clock,
	}
	return scheduler
}

// newCronEngine's location is UTC on purpose. go-cron runs its own DST dedup in
// the engine's location before the job is called. With a DST zone it would drop
// ticks RunWisp must keep (a UTC task's, or @every in the rewound hour) and hide
// the repeat fireOnce records. Every entry is a zonedSchedule, so it still
// evaluates in its own zone.
func newCronEngine(clock cron.Clock) *cron.Cron {
	return cron.New(cron.WithLocation(time.UTC), cron.WithParser(cronspec.NewParser()), cron.WithClock(wakeClock{clock}))
}

// cronWakeInterval is the longest go-cron sleeps before it reads the wall clock
// again. Its timer is monotonic, so after a clock step (date -s, NTP, a laptop
// resume) entries would wait out the old interval, or stall when the step went
// backward. Waking lets it run what is overdue once and plan anew.
const cronWakeInterval = 5 * time.Second

type wakeClock struct{ cron.Clock }

func (c wakeClock) NewTimer(d time.Duration) cron.Timer {
	return c.Clock.NewTimer(min(d, cronWakeInterval))
}

func (scheduler *Scheduler) Start() (ScheduleResult, error) {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()

	if scheduler.started {
		return ScheduleResult{}, nil
	}

	result := ScheduleResult{}
	for _, task := range scheduler.tasks {
		if !task.Schedulable() {
			if task.Held() {
				result.Held++
			}
			continue
		}
		if err := scheduler.addTask(task); err != nil {
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("failed to schedule %s: %v", task.Name, err))
			continue
		}
		result.Scheduled++
	}

	scheduler.computeJitterPlans()

	scheduler.cron.Start()
	scheduler.started = true
	return result, nil
}

// computeJitterPlans places every jittered task on a 24-hour dial against the
// others. The caller holds scheduler.mutex. Only the clock and the task set go in,
// so the same TOML and clock give the same slots.
//
// A task at offset 0 gets a plan too: it joins the gate and holds its peers while
// it runs. The dial is base mod 24h, so a weekly "0 3 * * 1" is spread against a
// daily "0 3 * * *". Schedules that don't align to 24h (@every 7h) are spread only
// approximately.
func (scheduler *Scheduler) computeJitterPlans() {
	// A schedule without its own zone evaluates in its input's location, so a raw
	// clock reading would use the host zone.
	now := scheduler.now().In(scheduler.location)
	var windows []jitter.Window
	schedules := make(map[string]cron.Schedule)
	lengths := make(map[string]time.Duration)

	for _, task := range scheduler.tasks {
		jitterWindow := task.JitterValue()
		if jitterWindow <= 0 || !task.Schedulable() {
			continue
		}
		spec, _ := scheduler.effectiveSpec(task)
		sched, err := cronspec.NewParser().Parse(spec)
		if err != nil {
			// addTask already warned about it.
			continue
		}
		base := sched.Next(now)
		gap := sched.Next(base).Sub(base)
		length := min(jitterWindow, gap-time.Second)
		if length <= 0 {
			// Too small a gap to spread in: the task just fires at once.
			continue
		}
		phase := time.Duration(base.UnixNano()) % (24 * time.Hour)
		windows = append(windows, jitter.Window{Name: task.Name, Phase: phase, Length: length})
		schedules[task.Name] = sched
		lengths[task.Name] = length
	}

	if len(windows) == 0 {
		return
	}

	for name, offset := range jitter.Place(windows) {
		scheduler.jitterPlans[name] = jitterPlan{
			offset:   offset,
			window:   lengths[name],
			schedule: schedules[name],
		}
	}
	slog.Info("Jitter: routing cron tasks through the work-conserving gate",
		"tasks", len(scheduler.jitterPlans))
}

// RecomputeJitter places the whole set again after a reload, since the dial
// coordinates all tasks. An unchanged task may move within its window, never onto
// another tick.
func (scheduler *Scheduler) RecomputeJitter(tasks map[string]*model.Task) {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	scheduler.tasks = tasks
	scheduler.jitterPlans = make(map[string]jitterPlan)
	scheduler.computeJitterPlans()
}

// SetLocation applies a new [daemon] timezone. Only wall-clock tasks without their
// own zone are re-added, and their dedup state is dropped, as it is wall-clock in
// the old zone. @every and pinned tasks keep their next tick. It returns a warning
// per task that failed.
func (scheduler *Scheduler) SetLocation(location *time.Location, tasks map[string]*model.Task) []string {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()

	scheduler.location = location
	scheduler.tasks = tasks
	// One snapshot: cron.Entry copies all entries on every call, which would make
	// this O(n²) under the mutex.
	schedules := make(map[cron.EntryID]cron.Schedule, len(scheduler.entryIDs))
	for _, entry := range scheduler.cron.Entries() {
		schedules[entry.ID] = entry.Schedule
	}
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(scheduler.entryIDs)) {
		entryID, task := scheduler.entryIDs[name], tasks[name]
		zoned, ok := schedules[entryID].(zonedSchedule)
		if task == nil || task.Timezone != "" || !ok || cronspec.IsFixedInterval(zoned.Schedule) {
			continue
		}
		scheduler.cron.Remove(entryID)
		delete(scheduler.entryIDs, name)
		delete(scheduler.firedTicks, name)
		if err := scheduler.addTask(task); err != nil {
			warnings = append(warnings, fmt.Sprintf("failed to schedule %s: %v", name, err))
		}
	}
	scheduler.jitterPlans = make(map[string]jitterPlan)
	scheduler.computeJitterPlans()
	return warnings
}

func (scheduler *Scheduler) Stop() {
	scheduler.mutex.Lock()
	if !scheduler.started {
		scheduler.mutex.Unlock()
		return
	}

	ctx := scheduler.cron.Stop()
	scheduler.started = false
	scheduler.mutex.Unlock()

	<-ctx.Done()
}

// AddTask schedules a task on the running scheduler. It ignores tasks that aren't
// Schedulable.
func (scheduler *Scheduler) AddTask(task *model.Task) error {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	if !task.Schedulable() {
		return nil
	}
	return scheduler.addTask(task)
}

// RemoveTask is a no-op when the task has no entry. The dedup state goes with it,
// so a later re-add starts clean.
func (scheduler *Scheduler) RemoveTask(name string) {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	if entryID, ok := scheduler.entryIDs[name]; ok {
		scheduler.cron.Remove(entryID)
		delete(scheduler.entryIDs, name)
	}
	delete(scheduler.firedTicks, name)
	delete(scheduler.jitterPlans, name)
}

func (scheduler *Scheduler) effectiveSpec(task *model.Task) (string, *time.Location) {
	return cronspec.Resolve(task.Cron, task.Timezone, scheduler.location)
}

// maxDSTRewind is the furthest a fall-back turns the clock back. Walks start this
// far early, so they know which ticks a later repeat would duplicate.
const maxDSTRewind = 2 * time.Hour

// NextFirings returns the next n times after from that the scheduler fires task,
// with DST gap ticks recovered and repeats dropped as fireOnce does. Fewer when
// the schedule stops matching. @every counts from from.
func NextFirings(task *model.Task, defaultLoc *time.Location, from time.Time, n int) ([]time.Time, error) {
	spec, loc := cronspec.Resolve(task.Cron, task.Timezone, defaultLoc)
	schedule, err := cronspec.NewParser().Parse(spec)
	if err != nil {
		return nil, err
	}
	zoned := zonedSchedule{schedule, loc}
	fixedInterval := cronspec.IsFixedInterval(schedule)
	start := from
	if !fixedInterval {
		start = from.Add(-maxDSTRewind)
	}
	var fired firedHour
	out := make([]time.Time, 0, n)
	for next := zoned.Next(start); len(out) < n && !next.IsZero(); next = zoned.Next(next) {
		if !fixedInterval && fired.repeat(wallSecond(next)) {
			continue
		}
		if next.After(from) {
			out = append(out, next)
		}
	}
	return out, nil
}

func (scheduler *Scheduler) addTask(task *model.Task) error {
	taskName := task.Name
	spec, loc := scheduler.effectiveSpec(task)
	// Parsed here, not by cron.AddFunc, so the callback knows whether the
	// interval is fixed and the DST dedup doesn't apply.
	schedule, err := cronspec.NewParser().Parse(spec)
	if err != nil {
		return err
	}
	fixedInterval := cronspec.IsFixedInterval(schedule)
	entryID, err := scheduler.cron.ScheduleJob(zonedSchedule{schedule, loc}, cron.FuncJob(func() {
		scheduler.fireOnce(taskName, loc, fixedInterval)
	}))
	if err != nil {
		return err
	}
	scheduler.entryIDs[taskName] = entryID
	return nil
}

// zonedSchedule evaluates a schedule in loc, whatever zone go-cron's clock reads
// in. A zone per entry lets SetLocation re-base one entry without rebuilding the
// cron.
type zonedSchedule struct {
	cron.Schedule
	loc *time.Location
}

func (z zonedSchedule) Next(t time.Time) time.Time { return z.Schedule.Next(t.In(z.loc)) }

// fireOnce is the cron callback. A DST fall-back duplicate (see firedHour) is
// recorded as ReasonDSTSkipped and never executed; fixedInterval tasks are exempt.
func (scheduler *Scheduler) fireOnce(taskName string, loc *time.Location, fixedInterval bool) {
	// go-cron's goroutine has no panic recovery: an unguarded panic would crash
	// the process and leave an attached TUI's terminal in raw mode.
	defer crashguard.Guard()

	now := scheduler.now()
	nowLocal := now.In(loc)

	scheduler.mutex.Lock()
	if _, paused := scheduler.paused[taskName]; paused {
		scheduler.mutex.Unlock()
		slog.Debug("Skipped cron tick: schedule paused", "task", taskName)
		return
	}
	duplicate := false
	if !fixedInterval {
		fired, ok := scheduler.firedTicks[taskName]
		if !ok {
			fired = &firedHour{}
			scheduler.firedTicks[taskName] = fired
		}
		duplicate = fired.repeat(wallSecond(nowLocal))
	}
	plan, hasJitter := scheduler.jitterPlans[taskName]
	scheduler.mutex.Unlock()

	if duplicate {
		slog.Info("Suppressed duplicate cron firing on DST fall-back",
			"task", taskName,
			"wall_clock", nowLocal.Format("2006-01-02 15:04:05 MST"),
		)
		if err := scheduler.taskManager.RecordSkippedFiring(taskName, model.ReasonDSTSkipped, model.TriggeredByCron); err != nil {
			slog.Error("Failed to record DST-skipped firing", "task", taskName, "err", err)
		}
		return
	}

	// Clamp offset and window to just under the gap to the next tick, so a
	// window that is too long can't push a slot past it. The gap is computed from
	// now, since the cron loop has already advanced entry.Next, and from nowLocal
	// for the reason given in computeJitterPlans.
	if hasJitter {
		gapLive := plan.schedule.Next(nowLocal).Sub(nowLocal)
		limit := max(gapLive-time.Second, 0)
		offset := min(plan.offset, limit)
		window := min(plan.window, limit)
		slot := now.Add(offset)
		slog.Debug("Cron submitting jittered task to gate", "name", taskName, "slot_offset", offset)
		scheduler.taskManager.ScheduleJitteredRun(taskName, now, slot, window)
		return
	}

	slog.Debug("Cron triggering task", "name", taskName)
	if _, err := scheduler.taskManager.TriggerRunWithOptions(taskName, TriggerRunOptions{TriggeredBy: model.TriggeredByCron}); err != nil {
		slog.Error("Failed to trigger task", "name", taskName, "err", err)
	}
}

// GetNextRun is nil when the task isn't scheduled.
func (scheduler *Scheduler) GetNextRun(taskName string) *time.Time {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()

	entryID, ok := scheduler.entryIDs[taskName]
	if !ok {
		return nil
	}
	if _, paused := scheduler.paused[taskName]; paused {
		return nil
	}
	entry := scheduler.cron.Entry(entryID)
	if entry.Next.IsZero() {
		// Not placed by the run loop yet, or no next tick.
		return nil
	}
	// The bare tick, even with jitter: the slot is only the latest a start may
	// slip.
	next := entry.Next.In(scheduler.location)
	return &next
}

// pauseClearReason names why a task can't be paused, or "" when it can. nil means
// the task is no longer defined.
func pauseClearReason(task *model.Task) string {
	switch {
	case task == nil:
		return "not in runwisp.toml"
	case task.Kind.IsService():
		return "it is a service"
	case task.Cron == "":
		return "it has no cron schedule"
	case !task.ManualTrigger:
		return "manual_trigger = false"
	}
	return ""
}

// RestorePauses loads the stored pauses at boot, before Start, and clears those
// the config no longer allows, described in the returned strings. Later pauses are
// written to store.
func (scheduler *Scheduler) RestorePauses(ctx context.Context, store *storage.SQLiteDatabase) ([]string, error) {
	paused, err := store.ListPausedTaskSchedules(ctx)
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	scheduler.pauses = store
	if err != nil {
		return nil, err
	}
	scheduler.paused = paused
	cleared := scheduler.prunePausesLocked(ctx, scheduler.tasks)
	for name, at := range scheduler.paused {
		slog.Info("Cron schedule is paused", "task", name, "since", at)
	}
	return cleared, nil
}

// Pause stops the task's ticks until Resume. The cron entry stays, so the pause
// survives a reload. Pausing twice keeps the first time. The check runs under the
// scheduler's lock, so a racing reload can't leave a pause on a task it locked.
// ponytail: the single-row SQLite write runs under the scheduler lock; move it
// to a dedicated pause lock if it ever shows up in fire latency.
func (scheduler *Scheduler) Pause(ctx context.Context, name string) error {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	task := scheduler.tasks[name]
	if reason := pauseClearReason(task); reason != "" {
		return fmt.Errorf("%w: %s", ErrNotPausable, reason)
	}
	if task.Held() {
		return fmt.Errorf("%w: a system cron daemon still owns it", ErrNotPausable)
	}
	if _, ok := scheduler.paused[name]; ok {
		return nil
	}
	at := scheduler.now()
	if scheduler.pauses != nil {
		if err := scheduler.pauses.PauseTaskSchedule(ctx, name, at); err != nil {
			return fmt.Errorf("persist schedule pause: %w", err)
		}
	}
	scheduler.paused[name] = at
	slog.Info("Cron schedule paused", "task", name)
	return nil
}

// adoptPause records a pause that the task's first registration already stored
// (autostart = false), so it applies before the next boot's RestorePauses.
func (scheduler *Scheduler) adoptPause(name string, at time.Time) {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	scheduler.paused[name] = at
	slog.Info("Cron schedule starts paused (autostart = false)", "task", name)
}

// Resume continues from the next tick; ticks inside the pause are not caught up. A
// no-op when not paused.
func (scheduler *Scheduler) Resume(ctx context.Context, name string) error {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	if _, ok := scheduler.paused[name]; !ok {
		return nil
	}
	if scheduler.pauses != nil {
		if err := scheduler.pauses.ResumeTaskSchedule(ctx, name, scheduler.now()); err != nil {
			return fmt.Errorf("persist schedule resume: %w", err)
		}
	}
	delete(scheduler.paused, name)
	slog.Info("Cron schedule resumed", "task", name)
	return nil
}

// PausedAt is nil when the task isn't paused.
func (scheduler *Scheduler) PausedAt(name string) *time.Time {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	at, ok := scheduler.paused[name]
	if !ok {
		return nil
	}
	return &at
}

func (scheduler *Scheduler) IsPaused(name string) bool {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	_, ok := scheduler.paused[name]
	return ok
}

// PrunePauses clears the pauses the given task set no longer allows (task removed,
// now a service, no cron, manual_trigger = false): TOML wins. It returns a notice
// for each.
func (scheduler *Scheduler) PrunePauses(tasks map[string]*model.Task) []string {
	scheduler.mutex.Lock()
	defer scheduler.mutex.Unlock()
	return scheduler.prunePausesLocked(context.Background(), tasks)
}

func (scheduler *Scheduler) prunePausesLocked(ctx context.Context, tasks map[string]*model.Task) []string {
	var cleared []string
	// Name order, so notices read the same every time.
	for _, name := range slices.Sorted(maps.Keys(scheduler.paused)) {
		reason := pauseClearReason(tasks[name])
		if reason == "" {
			continue
		}
		// Drop it from memory even if the write fails: the config says it can't be
		// paused. The next boot's RestorePauses tries the write again.
		if scheduler.pauses != nil {
			if err := scheduler.pauses.ResumeTaskSchedule(ctx, name, scheduler.now()); err != nil {
				slog.Error("Failed to persist cleared schedule pause", "task", name, "err", err)
			}
		}
		delete(scheduler.paused, name)
		notice := fmt.Sprintf("task %q: schedule pause cleared (%s)", name, reason)
		slog.Warn("Schedule pause cleared", "task", name, "reason", reason)
		cleared = append(cleared, notice)
	}
	return cleared
}
