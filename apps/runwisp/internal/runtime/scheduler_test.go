// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	cron "github.com/netresearch/go-cron"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestScheduler(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name: "task1",
		Cron: "@every 1s",
		Run:  "echo hi",
	}
	tasks := map[string]*model.Task{"task1": task}

	sched := NewScheduler(runner, tasks, time.UTC, nil)
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	// fireOnce is the cron callback; invoking it directly exercises our firing
	// logic without waiting a real second for the @every tick (which would only
	// be testing the cron library).
	sched.fireOnce("task1", time.UTC, false)
	assert.Equal(t, 1, runner.triggerCount(), "a firing must trigger the task once")

	// Start computes next-run instants synchronously, so this is ready now.
	next := sched.GetNextRun("task1")
	assert.NotNil(t, next)
}

func TestSchedulerHonorsTaskTimezone(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	// New York is UTC-5 in winter, UTC-4 in summer. Either way, 02:00 New York
	// is *not* 02:00 UTC, so a per-task TZ override must produce a different
	// next-run instant than the global UTC scheduler would.
	task := &model.Task{
		Name:     "ny-task",
		Cron:     "0 2 * * *",
		Timezone: "America/New_York",
		Run:      "echo hi",
	}
	jm.UpsertTask(task)
	sched := NewScheduler(jm, map[string]*model.Task{"ny-task": task}, time.UTC, nil)
	_, err := sched.Start()
	assert.NoError(t, err)
	defer sched.Stop()

	next := sched.GetNextRun("ny-task")
	require.NotNil(t, next)
	parsed := *next

	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	hourInNY := parsed.In(loc).Hour()
	assert.Equal(t, 2, hourInNY,
		"next run must be 02:00 in America/New_York regardless of the daemon's UTC default")
}

func TestSchedulerDSTWallClockDedup(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	t.Cleanup(jm.Shutdown)

	task := &model.Task{
		Name:     "eu-2am",
		Cron:     "0 2 * * *",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}
	jm.UpsertTask(task)
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	sched := NewScheduler(jm, map[string]*model.Task{"eu-2am": task}, time.UTC, nil)

	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	// 2026-10-25 is the European fall-back day: at 03:00 CEST clocks rewind
	// to 02:00 CET, so wall-clock 02:00 happens twice. Anchor in UTC to
	// dodge time.Date's documented ambiguity for fold instants:
	//   * UTC 00:00 → 02:00 CEST (first 02:00)
	//   * UTC 01:00 → 02:00 CET  (second 02:00, just after fall-back)
	firstFire := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	secondFire := firstFire.Add(time.Hour)

	require.Equal(t, 2, firstFire.In(loc).Hour(), "anchoring sanity: first fire must read 02:00 in Bratislava")
	require.Equal(t, 2, secondFire.In(loc).Hour(), "anchoring sanity: second fire must also read 02:00 (post fall-back)")

	sched.now = func() time.Time { return firstFire }
	sched.fireOnce("eu-2am", loc, false)
	sched.now = func() time.Time { return secondFire }
	sched.fireOnce("eu-2am", loc, false)

	fired := sched.firedTicks["eu-2am"]
	require.NotNil(t, fired)
	assert.True(t, fired.Repeat(secondFire.In(loc)), "firedTicks must hold the 02:00 wall-clock instant on the fall-back day")
}

func TestSchedulerDSTDifferentMinuteFires(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)
	t.Cleanup(jm.Shutdown)

	task := &model.Task{
		Name:     "eu-mins",
		Cron:     "* * * * *",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}
	jm.UpsertTask(task)
	exec.On("Execute", mock.Anything, task, mock.Anything).Return(&executor.ExecuteResult{ExitCode: 0})

	sched := NewScheduler(jm, map[string]*model.Task{"eu-mins": task}, time.UTC, nil)

	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	// Two firings one wall-minute apart must both go through — the dedup
	// only rejects identical (date, hour, minute) tuples.
	first := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)

	sched.now = func() time.Time { return first }
	sched.fireOnce("eu-mins", loc, false)
	sched.now = func() time.Time { return second }
	sched.fireOnce("eu-mins", loc, false)

	fired := sched.firedTicks["eu-mins"]
	require.NotNil(t, fired)
	assert.True(t, fired.Repeat(second.In(loc)), "firedTicks must record the later wall-clock minute when it differs")
}

// TestSchedulerFireOnce_GoldenTriggerSkipSequence pins down the firing
// pattern across the 2026-10-25 fall-back in Europe/Bratislava under the
// realistic "0 2 * * *" cron: wall-clock 02:00 happens twice (CEST then
// CET). The dedup must trigger the first instance and skip the second.
// A third firing one wall-minute later must trigger again — proving the
// dedup is per-wall-minute, not a sticky "this hour was already fired".
//
// This is a contract: the (trigger, skip, trigger) sequence is the golden
// outcome; change it only if scheduler semantics intentionally change.
func TestSchedulerFireOnce_GoldenTriggerSkipSequence(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name:     "tick",
		Cron:     "0 2 * * *",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}

	// UTC instants around the 2026-10-25 fall-back, in chronological order:
	//   UTC 00:00 Oct 25 → 02:00 CEST  ← first 02:00 (trigger)
	//   UTC 01:00 Oct 25 → 02:00 CET   ← duplicate 02:00 (skip)
	//   UTC 01:01 Oct 25 → 02:01 CET   ← new wall-minute (trigger)
	stamps := []time.Time{
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 1, 1, 0, 0, time.UTC),
	}
	idx := 0
	clock := func() time.Time {
		t := stamps[idx]
		idx++
		return t
	}

	sched := NewScheduler(
		runner,
		map[string]*model.Task{"tick": task},
		time.UTC,
		clock,
	)

	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	for range stamps {
		sched.fireOnce("tick", loc, false)
	}

	// Observed behavior via the public runner records: two triggers
	// (the unique wall-minutes) and exactly one DST-suppressed skip.
	assert.Equal(t, []string{"tick", "tick"}, runner.triggers,
		"two non-duplicate wall-minutes must each trigger exactly one run")
	assert.Equal(t,
		[]recordedSkip{{taskName: "tick", reason: model.ReasonDSTSkipped}},
		runner.skips,
		"the second 02:00 on the fall-back day must be recorded as dst_skipped")
}

// TestSchedulerDSTFallbackMultipleTicksPerHourSuppressed proves the dedup
// catches EVERY repeat when the rewound hour holds more than one tick. With a
// single-slot "last firing" the interleaved duplicates (02:00, 02:30, 02:00,
// 02:30) slipped past — each duplicate was compared only against the other
// wall-minute — so the task ran 4× instead of 2× on the fall-back day.
func TestSchedulerDSTFallbackMultipleTicksPerHourSuppressed(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name:     "twice-hourly",
		Cron:     "0,30 2 * * *",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}

	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	// 2026-10-25 fall-back: 03:00 CEST rewinds to 02:00 CET, so both 02:00 and
	// 02:30 occur twice. UTC instants in chronological order:
	//   UTC 00:00 → 02:00 CEST (trigger)
	//   UTC 00:30 → 02:30 CEST (trigger)
	//   UTC 01:00 → 02:00 CET  (duplicate, suppressed)
	//   UTC 01:30 → 02:30 CET  (duplicate, suppressed)
	stamps := []time.Time{
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC),
	}
	idx := 0
	sched := NewScheduler(runner, map[string]*model.Task{"twice-hourly": task}, time.UTC, func() time.Time {
		t := stamps[idx]
		idx++
		return t
	})

	for range stamps {
		sched.fireOnce("twice-hourly", loc, false)
	}

	assert.Equal(t, []string{"twice-hourly", "twice-hourly"}, runner.triggers,
		"each distinct wall-minute must trigger exactly once — not once per repeat")
	assert.Equal(t,
		[]recordedSkip{
			{taskName: "twice-hourly", reason: model.ReasonDSTSkipped},
			{taskName: "twice-hourly", reason: model.ReasonDSTSkipped},
		},
		runner.skips,
		"both rewound ticks (02:00 and 02:30) must be recorded as dst_skipped")
}

// TestSchedulerSubMinuteFiresNotSuppressed guards that minute-granular dedup
// does NOT suppress sub-minute firings on a regular (non-DST) day: two firings
// in the same wall-clock minute but at different UTC instants (e.g. */30 firing
// at :00 and :30) each have a distinct UTC timestamp. While their wall-clock
// minute is the same, both are real cron ticks — not DST duplicates — and the
// lastFired tracking only records the latest minute, so the second still fires.
func TestSchedulerSubMinuteFiresNotSuppressed(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name: "sub-minute",
		Cron: "*/30 * * * * *",
		Run:  "echo",
	}

	stamps := []time.Time{
		time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 1, 12, 0, 30, 0, time.UTC),
	}
	idx := 0
	clock := func() time.Time {
		t := stamps[idx]
		idx++
		return t
	}

	sched := NewScheduler(runner, map[string]*model.Task{"sub-minute": task}, time.UTC, clock)

	for range stamps {
		sched.fireOnce("sub-minute", time.UTC, false)
	}

	assert.Equal(t, []string{"sub-minute", "sub-minute"}, runner.triggers,
		"firings at :00 and :30 in the same minute must each trigger a run on a non-DST day")
	assert.Empty(t, runner.skips, "sub-minute firings must not be recorded as DST duplicates")
}

// TestSchedulerEverySecondDSTFallbackSuppressed proves the minute-granular dedup
// catches the real DST duplicate: on a fall-back day, two wall-clock minutes
// that repeat fire once and suppress the second.
func TestSchedulerEverySecondDSTFallbackSuppressed(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name:     "per-minute",
		Cron:     "* * * * *",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}

	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	// 2026-10-25 fall-back: wall-clock 02:00 happens twice.
	//   UTC 00:00 → 02:00 CEST (trigger)
	//   UTC 01:00 → 02:00 CET  (duplicate, suppressed)
	stamps := []time.Time{
		time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 25, 1, 0, 0, 0, time.UTC),
	}
	require.Equal(t, 2, stamps[0].In(loc).Hour(), "anchoring sanity: first fire must read 02:xx")
	require.Equal(t, 2, stamps[1].In(loc).Hour(), "anchoring sanity: second fire must read 02:xx (post fall-back)")

	idx := 0
	sched := NewScheduler(runner, map[string]*model.Task{"per-minute": task}, time.UTC, func() time.Time {
		t := stamps[idx]
		idx++
		return t
	})

	for range stamps {
		sched.fireOnce("per-minute", loc, false)
	}

	assert.Equal(t, []string{"per-minute"}, runner.triggers,
		"the first 02:00 must trigger exactly once")
	assert.Equal(t,
		[]recordedSkip{{taskName: "per-minute", reason: model.ReasonDSTSkipped}},
		runner.skips,
		"the rewound 02:00 must be recorded as dst_skipped")
}

// TestSchedulerWiresDSTGapRecovery proves the scheduler consults a schedule
// that recovers a spring-forward gap tick instead of dropping it. The cron
// engine (scheduler.go) and the jitter gap math both parse through
// cronspec.NewParser; this asserts the schedule the scheduler actually stores
// fires "0 2 * * *" at the 03:00 gap end on the 2024-03-31 spring-forward day
// in Europe/Bratislava, where 02:00 never occurs. (The cron loop runs on the
// real clock, so the firing *time*, not a live trigger count, is the
// deterministic contract here.)
func TestSchedulerWiresDSTGapRecovery(t *testing.T) {
	runner := &fakeTaskRunner{}
	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	// A normal day so the jitter plan computes a real window; the schedule it
	// stores is the very one the scheduler consults for every fire.
	now := time.Date(2024, 6, 10, 1, 0, 0, 0, loc)
	task := &model.Task{
		Name:     "nightly",
		Cron:     "0 2 * * *",
		Timezone: "Europe/Bratislava",
		Jitter:   new(10 * time.Minute),
		Run:      "echo",
	}
	sched := NewScheduler(runner, map[string]*model.Task{"nightly": task}, time.UTC, func() time.Time { return now })
	_, err = sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	plan, ok := sched.jitterPlans["nightly"]
	require.True(t, ok, "jittered task must have a plan whose schedule the scheduler consults")

	from := time.Date(2024, 3, 31, 0, 30, 0, 0, loc)
	next := plan.schedule.Next(from)
	want := time.Date(2024, 3, 31, 3, 0, 0, 0, loc)
	assert.True(t, want.Equal(next),
		"scheduler's schedule must fire the gap tick at the 03:00 gap end, not drop it: want %s, got %s",
		want, next.In(loc))
}

// TestSchedulerRecomputeJitterOnReload proves a reload gives a jittered task
// its start-spread without a restart: a task added or rescheduled after Start
// must not fire at the raw tick.
func TestSchedulerRecomputeJitterOnReload(t *testing.T) {
	runner := &fakeTaskRunner{}
	now := time.Date(2024, 6, 10, 1, 0, 0, 0, time.UTC)

	// Start with a single non-jittered task, so no plan exists yet.
	plain := &model.Task{Name: "plain", Cron: "0 2 * * *", Run: "echo"}
	sched := NewScheduler(runner, map[string]*model.Task{"plain": plain}, time.UTC, func() time.Time { return now })
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()
	require.Empty(t, sched.jitterPlans, "no jittered task yet")

	// Reload adds a jittered task.
	jittered := &model.Task{Name: "nightly", Cron: "0 2 * * *", Jitter: new(10 * time.Minute), Run: "echo"}
	require.NoError(t, sched.AddTask(jittered))
	sched.RecomputeJitter(map[string]*model.Task{"plain": plain, "nightly": jittered})

	_, ok := sched.jitterPlans["nightly"]
	assert.True(t, ok, "reload must build the added jittered task's plan without a restart")

	// Reload removes it again: the plan must go with it.
	sched.RemoveTask("nightly")
	sched.RecomputeJitter(map[string]*model.Task{"plain": plain})
	_, ok = sched.jitterPlans["nightly"]
	assert.False(t, ok, "removing the task must drop its jitter plan")
}

// jitterTasks returns two identical cron tasks sharing a jitter window. The
// placement levels them to slots {a: 0, b: window}, so "a" takes the earliest
// slot and "b" the far end — a deterministic fixture for the tests below
// without reaching into the placement internals.
func jitterTasks(window time.Duration) map[string]*model.Task {
	mk := func(name string) *model.Task {
		return &model.Task{Name: name, Cron: "0 2 * * *", Jitter: new(window), Run: "echo hi"}
	}
	return map[string]*model.Task{"a": mk("a"), "b": mk("b")}
}

func TestSchedulerJitterRoutesThroughGate(t *testing.T) {
	runner := &fakeTaskRunner{}
	// 01:00 sits an hour before the 02:00 tick, so the live gap comfortably
	// exceeds the 30m offset and no clamp kicks in.
	now := time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC)
	tasks := jitterTasks(30 * time.Minute)

	sched := NewScheduler(runner, tasks, time.UTC, func() time.Time { return now })
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	sched.fireOnce("a", time.UTC, false)
	sched.fireOnce("b", time.UTC, false)

	// Every jittered task — including the offset-0 one — is submitted to the
	// gate rather than triggered directly, so the gate can hold peers while one
	// runs. Nothing takes the immediate TriggerRun path.
	assert.Empty(t, runner.triggers, "jittered tasks route through the gate, not direct trigger")

	calls := runner.jitteredCalls()
	require.Len(t, calls, 2)
	byName := map[string]jitteredCall{calls[0].taskName: calls[0], calls[1].taskName: calls[1]}

	// "a" takes the earliest slot (offset 0): its slot deadline is the tick.
	a := byName["a"]
	assert.Equal(t, now, a.tick)
	assert.Equal(t, now, a.slot, "the earliest-slot task's deadline is the tick itself")

	// "b" sits a 30m offset later: slot = tick + 30m, both backdated to the tick.
	b := byName["b"]
	assert.Equal(t, now, b.tick, "the run is backdated to the tick, not the delayed start")
	assert.Equal(t, now.Add(30*time.Minute), b.slot, "b's slot is the tick plus its 30m offset")
	assert.Equal(t, 30*time.Minute, b.window)
}

// TestSchedulerJitterClampsSlotToLiveGap proves the per-fire safety clamp: an
// offset wider than the gap to the next tick is trimmed to just under it, so a
// jittered slot can never land on or past its own next firing.
func TestSchedulerJitterClampsSlotToLiveGap(t *testing.T) {
	runner := &fakeTaskRunner{}
	now := time.Date(2026, 6, 10, 1, 30, 0, 0, time.UTC) // 30m before the 02:00 tick
	// A 2h window is far wider than the 30m gap to the next tick.
	tasks := jitterTasks(2 * time.Hour)

	sched := NewScheduler(runner, tasks, time.UTC, func() time.Time { return now })
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	sched.fireOnce("b", time.UTC, false)

	calls := runner.jitteredCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, now.Add(30*time.Minute-time.Second), calls[0].slot,
		"the slot must clamp to one second under the gap to the next tick")
	assert.Equal(t, 30*time.Minute-time.Second, calls[0].window,
		"the window horizon clamps to the live gap too")
}

// TestSchedulerJitterLiveGapClampUsesConfiguredTimezone proves the live-gap
// clamp in fireOnce evaluates a task's schedule in the configured daemon
// timezone (scheduler.location), not the host OS's time.Local — the same
// reprojection catchup.go does explicitly via now.In(loc) before calling
// Schedule.Next. A task with no per-task timezone parses to a bare schedule
// whose Location defaults to time.Local; go-cron's SpecSchedule.Next then
// evaluates directly off the clock reading's own Location() whenever it
// matches time.Local, silently falling back to the host's zone instead of the
// operator's configured one.
func TestSchedulerJitterLiveGapClampUsesConfiguredTimezone(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	nyLoc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	// now stands in for a real, uninjected clock.Now(), whose Location() is the
	// host's zone rather than the configured scheduler location. Tokyo plays the
	// host zone. The test doesn't assign time.Local for it: a bare schedule is
	// evaluated in the input time's own Location() either way, and writing that
	// global races with every goroutine calling time.Now (timers left running
	// by other tests in this package), which failed this test under -race.
	now := time.Date(2024, 1, 15, 1, 0, 0, 0, tokyo)

	runner := &fakeTaskRunner{}
	task := &model.Task{Name: "nightly", Cron: "0 3 * * *", Jitter: new(10 * time.Hour), Run: "echo"}
	sched := NewScheduler(runner, map[string]*model.Task{"nightly": task}, nyLoc, func() time.Time { return now })
	_, err = sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	plan, ok := sched.jitterPlans["nightly"]
	require.True(t, ok)

	// Anchoring sanity: reprojecting now into the configured timezone (the
	// correct behavior) puts the next 03:00 tick 16h away — comfortably wider
	// than the 10h window, so a correct clamp leaves the window untouched.
	// Reading now's Tokyo wall-clock directly (the bug) puts 03:00 only 2h
	// away, which WOULD clamp the window down from 10h.
	correctGap := plan.schedule.Next(now.In(nyLoc)).Sub(now)
	require.Greater(t, correctGap-time.Second, task.JitterValue(),
		"anchoring sanity: the configured-timezone gap must be wider than the window so an incorrect (host-zone) gap would visibly clamp it")

	sched.fireOnce("nightly", nyLoc, false)

	calls := runner.jitteredCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, task.JitterValue(), calls[0].window,
		"the live-gap clamp must evaluate the schedule against the configured daemon timezone, not the host OS's time.Local")
}

// TestSchedulerJitterSkipsDSTDuplicate proves a DST wall-clock duplicate is
// recorded as dst_skipped and never jittered, even for a task that carries an
// offset — jitter applies only to genuine firings.
func TestSchedulerJitterSkipsDSTDuplicate(t *testing.T) {
	runner := &fakeTaskRunner{}
	now := time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC)
	tasks := jitterTasks(30 * time.Minute)

	sched := NewScheduler(runner, tasks, time.UTC, func() time.Time { return now })
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	sched.fireOnce("b", time.UTC, false) // genuine firing → jittered
	sched.fireOnce("b", time.UTC, false) // same wall-minute → DST duplicate

	assert.Len(t, runner.jitteredCalls(), 1, "only the genuine firing is jittered")
	assert.Equal(t,
		[]recordedSkip{{taskName: "b", reason: model.ReasonDSTSkipped}},
		runner.skips,
		"the duplicate must be recorded as dst_skipped, not jittered")
}

// TestSchedulerJitterGetNextRunShowsTick proves the API/TUI/UI see the bare
// cron tick, not tick + slot. Under the gate a task starts at min(when the gate
// frees for it, its slot), so the tick is the earliest and most common actual
// start; surfacing the slot would overstate the delay. Both tasks share a cron,
// so both display the same tick despite carrying different slots.
func TestSchedulerJitterGetNextRunShowsTick(t *testing.T) {
	runner := &fakeTaskRunner{}
	now := time.Date(2026, 6, 10, 1, 0, 0, 0, time.UTC)
	tasks := jitterTasks(30 * time.Minute)

	sched := NewScheduler(runner, tasks, time.UTC, func() time.Time { return now })
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	nextA := sched.GetNextRun("a")
	nextB := sched.GetNextRun("b")
	require.NotNil(t, nextA)
	require.NotNil(t, nextB)
	assert.Equal(t, *nextA, *nextB,
		"both jittered tasks display the same bare tick, not tick + slot")

	// The displayed instant is the bare cron tick (02:00), with no slot offset
	// folded in. (The cron entry's next-fire is keyed off the real clock, so
	// only the time-of-day is asserted, not the date.)
	parsed := *nextB
	assert.Equal(t, 2, parsed.Hour(), "next run is the 02:00 tick, not an offset start")
	assert.Equal(t, 0, parsed.Minute())
}

func TestSchedulerRejectsBadTaskTimezone(t *testing.T) {
	exec := new(testutil.MockExecutor)
	eb := events.NewEventBus()
	jm := NewTaskManager(exec, eb, time.Now)

	task := &model.Task{Name: "bad", Cron: "0 2 * * *", Timezone: "Atlantis/Lost", Run: "echo"}
	jm.UpsertTask(task)
	sched := NewScheduler(jm, map[string]*model.Task{"bad": task}, time.UTC, nil)
	res, err := sched.Start()
	assert.NoError(t, err)
	defer sched.Stop()
	assert.Equal(t, 0, res.Scheduled)
	assert.NotEmpty(t, res.Warnings, "invalid timezone should produce a warning, not a panic")
}

func TestSchedulerAddTaskAfterStart(t *testing.T) {
	runner := &fakeTaskRunner{}
	sched := NewScheduler(runner, map[string]*model.Task{}, time.UTC, nil)
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	task := &model.Task{Name: "added", Cron: "@every 1h", Run: "echo hi"}
	require.NoError(t, sched.AddTask(task))

	_, hasEntry := sched.entryIDs["added"]
	assert.True(t, hasEntry, "AddTask must record a cron entry")
	assert.NotNil(t, sched.GetNextRun("added"), "an added task must have a next run")

	// A firing on the freshly added entry triggers the task.
	sched.fireOnce("added", time.UTC, false)
	assert.Equal(t, 1, runner.triggerCount())
}

func TestSchedulerAddTaskIgnoresNonCron(t *testing.T) {
	runner := &fakeTaskRunner{}
	sched := NewScheduler(runner, map[string]*model.Task{}, time.UTC, nil)
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	// A service (no cron) must not get a scheduler entry.
	require.NoError(t, sched.AddTask(&model.Task{Name: "svc", Run: "serve"}))
	_, hasEntry := sched.entryIDs["svc"]
	assert.False(t, hasEntry, "a task without a cron expression must not be scheduled")
}

func TestSchedulerRemoveTaskClearsState(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{Name: "tick", Cron: "@every 1h", Run: "echo hi"}
	sched := NewScheduler(runner, map[string]*model.Task{"tick": task}, time.UTC, nil)
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	// Fire once so the DST dedup state is populated, then remove.
	sched.fireOnce("tick", time.UTC, false)
	_, hadEntry := sched.entryIDs["tick"]
	require.True(t, hadEntry)
	_, hadFired := sched.firedTicks["tick"]
	require.True(t, hadFired)

	sched.RemoveTask("tick")

	_, hasEntry := sched.entryIDs["tick"]
	assert.False(t, hasEntry, "RemoveTask must drop the cron entry")
	_, hasFired := sched.firedTicks["tick"]
	assert.False(t, hasFired, "RemoveTask must drop the DST dedup state")

	// Removing again, or a never-scheduled name, is a no-op.
	sched.RemoveTask("tick")
	sched.RemoveTask("never")
}

func TestSchedulerRemoveThenAddTaskReschedules(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{Name: "tick", Cron: "0 2 * * *", Run: "echo hi"}
	sched := NewScheduler(runner, map[string]*model.Task{"tick": task}, time.UTC, nil)
	_, err := sched.Start()
	require.NoError(t, err)
	defer sched.Stop()

	first := sched.entryIDs["tick"]

	// Change the spec and reschedule via RemoveTask+AddTask (what the
	// reconciler does on a reload); the entry must be rebuilt (new ID).
	task.Cron = "0 3 * * *"
	sched.RemoveTask(task.Name)
	require.NoError(t, sched.AddTask(task))

	second, ok := sched.entryIDs["tick"]
	require.True(t, ok)
	assert.NotEqual(t, first, second, "reschedule must build a fresh cron entry")
}

// TestSchedulerEveryFiresThroughDSTFallback proves an @every task keeps running
// through the repeated hour. Its interval is real elapsed time, so every firing
// in that hour is genuine — but an interval that divides an hour evenly lands
// each one on a wall-clock time already seen an hour earlier. The fall-back
// dedup must not drop them as dst_skipped (silently, since that reason never
// alerts).
func TestSchedulerEveryFiresThroughDSTFallback(t *testing.T) {
	runner := &fakeTaskRunner{}
	task := &model.Task{
		Name:     "every-30m",
		Cron:     "@every 30m",
		Timezone: "Europe/Bratislava",
		Run:      "echo",
	}

	// 2026-10-25 fall-back: 03:00 CEST rewinds to 02:00 CET, so 02:25 and 02:55
	// each occur twice. All four are 30 minutes of real time apart.
	stamps := []time.Time{
		time.Date(2026, 10, 25, 0, 25, 0, 0, time.UTC), // 02:25 CEST
		time.Date(2026, 10, 25, 0, 55, 0, 0, time.UTC), // 02:55 CEST
		time.Date(2026, 10, 25, 1, 25, 0, 0, time.UTC), // 02:25 CET
		time.Date(2026, 10, 25, 1, 55, 0, 0, time.UTC), // 02:55 CET
	}
	idx := 0
	sched := NewScheduler(runner, map[string]*model.Task{"every-30m": task}, time.UTC, func() time.Time {
		at := stamps[idx]
		idx++
		return at
	})

	// Go through the real registration path so the exemption is exercised as
	// wired, not as a hand-passed flag.
	require.NoError(t, sched.AddTask(task))
	entry := sched.cron.Entry(sched.entryIDs["every-30m"])
	require.NotNil(t, entry.Job)

	for range stamps {
		entry.Job.Run()
	}

	assert.Len(t, runner.triggers, 4, "every @every firing in the rewound hour is a real run")
	assert.Empty(t, runner.skips, "a fixed-interval schedule has no wall-clock time to repeat")
}

// TestSchedulerEngineKeepsFallBackTicks drives the real go-cron engine on its
// FakeClock across the Europe/Bratislava fall-back (2024-10-27, 03:00 CEST →
// 02:00 CET). go-cron dedups a repeated wall-clock time in its own location
// before the job runs; evaluated in the daemon zone that dropped ticks of a
// UTC-pinned task and of @every, and swallowed the repeat fireOnce must record
// as dst_skipped.
func TestSchedulerEngineKeepsFallBackTicks(t *testing.T) {
	bratislava, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)
	start := time.Date(2024, 10, 26, 23, 15, 0, 0, time.UTC) // 01:15 CEST
	until := time.Date(2024, 10, 27, 2, 45, 0, 0, time.UTC)  // 03:45 CET

	tests := []struct {
		name         string
		task         *model.Task
		wantTriggers int
		wantSkips    int
	}{
		{
			// 00:00, 01:00, 02:00 UTC: the first two read 02:00 in Bratislava.
			name:         "hourly task pinned to UTC",
			task:         &model.Task{Name: "t", Cron: "0 * * * *", Timezone: "UTC"},
			wantTriggers: 3,
		},
		{
			// 00:15, 01:15, 02:15 UTC: real hours apart, two read 02:15.
			name:         "every hour",
			task:         &model.Task{Name: "t", Cron: "@every 1h"},
			wantTriggers: 3,
		},
		{
			// 02:30 CEST runs; the repeated 02:30 CET is recorded, not dropped.
			name:         "wall-clock tick in the repeated hour",
			task:         &model.Task{Name: "t", Cron: "30 2 * * *"},
			wantTriggers: 1,
			wantSkips:    1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := &fakeTaskRunner{}
				clock := cron.NewFakeClock(start)
				sched := NewScheduler(runner, map[string]*model.Task{"t": tt.task}, bratislava, clock.Now)
				sched.cron = newCronEngine(clock)
				_, err := sched.Start()
				require.NoError(t, err)
				defer sched.Stop()

				fires := func() int {
					runner.mu.Lock()
					defer runner.mu.Unlock()
					return len(runner.triggers) + len(runner.skips)
				}
				for {
					clock.BlockUntil(1)
					next := sched.cron.Entries()[0].Next
					if next.IsZero() || next.After(until) {
						break
					}
					before := fires()
					clock.Set(next)
					synctest.Wait()
					require.Greater(t, fires(), before)
				}

				runner.mu.Lock()
				defer runner.mu.Unlock()
				assert.Len(t, runner.triggers, tt.wantTriggers)
				assert.Len(t, runner.skips, tt.wantSkips)
			})
		})
	}
}

// steppedClock is a cron.Clock whose wall clock can jump while its timers keep
// counting on the underlying fake clock, the way a real timer runs on the
// monotonic clock through an NTP step or a VM snapshot restore.
type steppedClock struct {
	*cron.FakeClock
	mu     sync.Mutex
	offset time.Duration
}

func (c *steppedClock) step(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

func (c *steppedClock) wall(t time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return t.Add(c.offset)
}

func (c *steppedClock) Now() time.Time { return c.wall(c.FakeClock.Now()) }

// NewTimer forwards the fake timer's tick shifted onto the stepped wall clock,
// since go-cron takes "now" from the value a timer delivers.
func (c *steppedClock) NewTimer(d time.Duration) cron.Timer {
	inner := c.FakeClock.NewTimer(d)
	t := &steppedTimer{Timer: inner, ch: make(chan time.Time, 1), done: make(chan struct{})}
	go func() {
		select {
		case at := <-inner.C():
			t.ch <- c.wall(at)
		case <-t.done:
		}
	}()
	return t
}

type steppedTimer struct {
	cron.Timer
	ch   chan time.Time
	done chan struct{}
	once sync.Once
}

func (t *steppedTimer) C() <-chan time.Time { return t.ch }

func (t *steppedTimer) Stop() bool {
	t.once.Do(func() { close(t.done) })
	return t.Timer.Stop()
}

// TestSchedulerFiresOnTimeAfterClockStep steps the wall clock under a running
// engine. go-cron sleeps on a monotonic timer, so before the wake cap a +3h
// step fired nothing until the timer armed for 20:20 ran out, and a -8h step
// left the task waiting for a tick eight hours away.
func TestSchedulerFiresOnTimeAfterClockStep(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 10, 20, h, m, s, 0, time.UTC) }
	tests := []struct {
		name      string
		fireFirst bool // let the 20:20 tick fire before the step
		step      time.Duration
		wantNext  time.Time
	}{
		{name: "forward step runs the overdue tick once", step: 3 * time.Hour, wantNext: at(23, 20, 0)},
		{name: "backward step re-plans from the new time", fireFirst: true, step: -8 * time.Hour, wantNext: at(12, 30, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := &fakeTaskRunner{}
				clock := &steppedClock{FakeClock: cron.NewFakeClock(at(20, 10, 22))}
				task := &model.Task{Name: "t", Cron: "*/10 * * * *"}
				sched := NewScheduler(runner, map[string]*model.Task{"t": task}, time.UTC, clock.Now)
				sched.cron = newCronEngine(clock)
				_, err := sched.Start()
				require.NoError(t, err)
				defer sched.Stop()

				fires := func() int {
					runner.mu.Lock()
					defer runner.mu.Unlock()
					return len(runner.triggers)
				}
				advance := func(d time.Duration) {
					clock.BlockUntil(1)
					clock.Advance(d)
					synctest.Wait()
				}
				if tt.fireFirst {
					for range 200 {
						advance(cronWakeInterval)
						if fires() > 0 {
							break
						}
					}
					require.Equal(t, 1, fires())
				}
				clock.BlockUntil(1) // the engine has planned from the pre-step clock
				clock.step(tt.step)
				advance(cronWakeInterval)

				assert.WithinDuration(t, tt.wantNext, sched.cron.Entries()[0].Next, 0,
					"the next tick is planned from the stepped clock")
				assert.Equal(t, 1, fires(), "the overdue tick runs once, late, and none are replayed")
			})
		})
	}
}

// TestSchedulerSetLocationRebasesOnlyDaemonZoneTasks proves a [daemon]
// timezone reload moves only the wall-clock tasks that follow the daemon zone:
// an @every interval and a task that pins its own zone keep their next tick.
func TestSchedulerSetLocationRebasesOnlyDaemonZoneTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tasks := map[string]*model.Task{
			"wall":   {Name: "wall", Cron: "0 3 * * *"},
			"pinned": {Name: "pinned", Cron: "0 3 * * *", Timezone: "America/New_York"},
			"every":  {Name: "every", Cron: "@every 24h"},
		}
		sched := NewScheduler(&fakeTaskRunner{}, tasks, time.UTC, nil)
		_, err := sched.Start()
		require.NoError(t, err)
		defer sched.Stop()

		next := func(name string) time.Time {
			synctest.Wait()
			n := sched.GetNextRun(name)
			require.NotNil(t, n)
			return *n
		}
		pinned, every := next("pinned"), next("every")

		tokyo, err := time.LoadLocation("Asia/Tokyo") // UTC+9, no DST
		require.NoError(t, err)
		assert.Empty(t, sched.SetLocation(tokyo, tasks))

		assert.Equal(t, 18, next("wall").UTC().Hour(), "03:00 Tokyo is 18:00 UTC")
		assert.True(t, pinned.Equal(next("pinned")), "a pinned-zone task keeps its tick")
		assert.True(t, every.Equal(next("every")), "an @every interval keeps its tick")
	})
}

// TestNextFirings pins NextFirings to what the scheduler fires: the task's own
// zone over the default, spring-forward gap ticks recovered, and fall-back
// repeats dropped even when the first of the pair falls before from.
func TestNextFirings(t *testing.T) {
	bratislava, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	tests := []struct {
		name     string
		task     model.Task
		from     string
		n        int
		want     []string
		wantZone *time.Location
	}{
		{
			name: "default zone", task: model.Task{Cron: "0 3 * * *"},
			from: "2026-10-10T12:00:00Z", n: 2,
			want: []string{"2026-10-11T01:00:00Z", "2026-10-12T01:00:00Z"}, wantZone: bratislava,
		},
		{
			name: "task zone wins", task: model.Task{Cron: "0 3 * * *", Timezone: "UTC"},
			from: "2026-10-10T12:00:00Z", n: 1,
			want: []string{"2026-10-11T03:00:00Z"}, wantZone: time.UTC,
		},
		{
			name: "fall-back repeats dropped", task: model.Task{Cron: "*/30 * * * *"},
			from: "2026-10-25T00:15:00Z", n: 2,
			want: []string{"2026-10-25T00:30:00Z", "2026-10-25T02:00:00Z"}, wantZone: bratislava,
		},
		{
			name: "repeat of a tick before from dropped", task: model.Task{Cron: "*/30 * * * *"},
			from: "2026-10-25T01:10:00Z", n: 1,
			want: []string{"2026-10-25T02:00:00Z"}, wantZone: bratislava,
		},
		{
			name: "spring-forward gap tick recovered", task: model.Task{Cron: "30 2 * * *"},
			from: "2027-03-27T12:00:00Z", n: 2,
			want: []string{"2027-03-28T01:30:00Z", "2027-03-29T00:30:00Z"}, wantZone: bratislava,
		},
		{
			name: "every counts from from", task: model.Task{Cron: "@every 90s"},
			from: "2026-10-10T12:00:00Z", n: 2,
			want: []string{"2026-10-10T12:01:30Z", "2026-10-10T12:03:00Z"}, wantZone: bratislava,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextFirings(&tc.task, bratislava, utc(tc.from), tc.n)
			require.NoError(t, err)
			require.Len(t, got, len(tc.want))
			for i, want := range tc.want {
				assert.True(t, utc(want).Equal(got[i]), "firing %d: want %s, got %s", i, want, got[i])
				assert.Equal(t, tc.wantZone, got[i].Location())
			}
		})
	}

	_, err = NextFirings(&model.Task{Cron: "61 * * * *"}, bratislava, time.Now(), 1)
	assert.Error(t, err)
}

// An overlap policy at work filled the daemon log with errors, one per tick.
func TestSchedulerBusyTaskIsNotLoggedAsAnError(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	runner := &fakeTaskRunner{}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	task := &model.Task{Name: "tick", Cron: "* * * * *", Run: "echo"}
	sched := NewScheduler(runner, map[string]*model.Task{"tick": task}, time.UTC, func() time.Time { return now })

	for _, err := range []error{ErrOverlapSkipped, fmt.Errorf("%w (3 pending)", ErrQueueFull)} {
		runner.triggerErr = err
		sched.fireOnce("tick", time.UTC, false)
		now = now.Add(time.Minute)
	}
	assert.Empty(t, logs.String())

	runner.triggerErr = errors.New("database is locked")
	sched.fireOnce("tick", time.UTC, false)
	assert.Contains(t, logs.String(), "Failed to trigger task")
}
