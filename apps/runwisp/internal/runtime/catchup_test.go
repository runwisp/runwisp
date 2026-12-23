// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"testing"
	"time"

	// Embed the zoneinfo database into the test binary so LoadLocation of a
	// named zone (America/New_York, below) does not depend on the host's system
	// tzdata — keeping the timezone catch-up test hermetic per the repo's
	// unit-test philosophy. cmd/runwisp links this for the real binary; the
	// runtime test binary does not, so it is pinned here.
	_ "time/tzdata"

	cron "github.com/netresearch/go-cron"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// runCatchUp resolves anchors then runs catch-up in one call, the way the
// scenario tests below want it. See
// TestSnapshotCatchupAnchors_FreezesBeforeContaminatingWrites for the split
// itself.
func runCatchUp(ctx context.Context, db storage.RunRepository, tasks map[string]*model.Task, runner RunTrigger, now time.Time, loc *time.Location) CatchUpResult {
	anchors, errs := SnapshotCatchupAnchors(ctx, db, tasks, now)
	return RunMissedTickCatchUp(tasks, runner, now, loc, anchors, errs)
}

// newCatchupDB is a mock repository that accepts SnapshotCatchupAnchors'
// bookkeeping of removed and held tasks, which these scenarios don't exercise.
func newCatchupDB() *testutil.MockRunRepository {
	db := new(testutil.MockRunRepository)
	db.On("ForgetTaskRegistrationsExcept", mock.Anything, mock.Anything).Return(nil)
	db.On("MarkTaskUnscheduled", mock.Anything, mock.Anything).Return(nil)
	db.On("AdvanceTaskRegistrationAnchor", mock.Anything, mock.Anything, mock.Anything).Return(nil)
	return db
}

func catchupTask(catchUp int) *model.Task {
	return &model.Task{
		Name:          "my-task",
		Cron:          "*/5 * * * *",
		CatchUp:       &catchUp,
		Run:           "echo hi",
		MaxConcurrent: 1,
		OnOverlap:     model.PolicyQueue,
	}
}

// TestCatchupScheduleHonorsTaskTimezone verifies catch-up evaluates a task's
// cron in the task's own timezone, not the host's. Before the fix the missed-
// tick recalculation always used the host local zone, mis-detecting the gap for
// any task pinned to a different timezone.
func TestCatchupScheduleHonorsTaskTimezone(t *testing.T) {
	task := &model.Task{Name: "tz", Cron: "0 12 * * *", Timezone: "America/New_York"}

	schedule, loc, err := catchupSchedule(cronspec.NewParser(), task, time.UTC)
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, "America/New_York", loc.String())

	// January → EST (UTC-5), so the next noon New York after midnight UTC on the
	// 15th is 17:00 UTC that same day. Evaluated in the host zone this would land
	// on a different instant entirely.
	next := schedule.Next(time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC))
	assert.True(t, next.Equal(time.Date(2026, 1, 15, 17, 0, 0, 0, time.UTC)),
		"per-task timezone must anchor the next tick at noon New York (17:00 UTC), got %s", next.UTC())
}

func TestCountMissedTicks(t *testing.T) {
	parser := cronspec.NewParser()

	tests := []struct {
		name          string
		schedule      string
		lastRun       time.Time
		now           time.Time
		maxCount      int
		want          int
		wantLast      time.Time
		wantTruncated bool
	}{
		{
			name:     "no missed ticks",
			schedule: "*/5 * * * *",
			lastRun:  time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:      time.Date(2026, 4, 7, 10, 3, 0, 0, time.UTC),
			maxCount: 1000,
			want:     0,
			wantLast: time.Time{},
		},
		{
			name:     "one missed tick",
			schedule: "*/5 * * * *",
			lastRun:  time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:      time.Date(2026, 4, 7, 10, 6, 0, 0, time.UTC),
			maxCount: 1000,
			want:     1,
			wantLast: time.Date(2026, 4, 7, 10, 5, 0, 0, time.UTC),
		},
		{
			name:     "multiple missed ticks",
			schedule: "*/5 * * * *",
			lastRun:  time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:      time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC),
			maxCount: 1000,
			want:     12,
			wantLast: time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC),
		},
		{
			name:     "hourly schedule missed for 3 hours",
			schedule: "0 * * * *",
			lastRun:  time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:      time.Date(2026, 4, 7, 13, 30, 0, 0, time.UTC),
			maxCount: 1000,
			want:     3,
			wantLast: time.Date(2026, 4, 7, 13, 0, 0, 0, time.UTC),
		},
		{
			name:     "exactly on next tick",
			schedule: "*/5 * * * *",
			lastRun:  time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:      time.Date(2026, 4, 7, 10, 5, 0, 0, time.UTC),
			maxCount: 1000,
			want:     1,
			wantLast: time.Date(2026, 4, 7, 10, 5, 0, 0, time.UTC),
		},
		{
			// A per-second schedule over an hour is 3600 ticks; counting stops
			// at maxCount and reports truncated so the caller can say "at least
			// N+" instead of walking the whole backlog.
			name:          "per-second backlog truncated at maxCount",
			schedule:      "* * * * * *",
			lastRun:       time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
			now:           time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC),
			maxCount:      5,
			want:          5,
			wantLast:      time.Date(2026, 4, 7, 10, 0, 5, 0, time.UTC),
			wantTruncated: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := parser.Parse(tt.schedule)
			assert.NoError(t, err)
			got, lastTick, truncated := countMissedTicks(sched, tt.lastRun, tt.now, tt.maxCount)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantTruncated, truncated)
			assert.True(t, tt.wantLast.Equal(lastTick),
				"last tick: want %s, got %s", tt.wantLast, lastTick)
		})
	}
}

// TestCountMissedTicks_DSTFallbackDuplicateNotDoubleCounted guards against
// catch-up over-reporting the 2026-10-25 Europe/Bratislava fall-back as twice
// as many missed runs as ever could have fired. schedule.Next walks in
// absolute time, so it yields four ticks across the rewound hour — 02:00 CEST,
// 02:30 CEST, 02:00 CET, 02:30 CET — but only the first two wall-clock
// readings are real: the live scheduler's fireOnce would suppress the CET
// pair as ReasonDSTSkipped, never a genuine missed run. Before the fix,
// countMissedTicks counted all four.
func TestCountMissedTicks_DSTFallbackDuplicateNotDoubleCounted(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bratislava")
	assert.NoError(t, err)

	parser := cronspec.NewParser()
	sched, err := parser.Parse("CRON_TZ=Europe/Bratislava 0,30 2 * * *")
	assert.NoError(t, err)

	// Anchor the day before, in the same location countupOneTask would use
	// (anchor.In(loc)) — well before any of the fall-back day's ticks.
	lastRun := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC).In(loc)
	// After all four absolute ticks (00:00, 00:30, 01:00, 01:30 UTC) have passed.
	now := time.Date(2026, 10, 25, 3, 0, 0, 0, time.UTC).In(loc)

	got, lastTick, truncated := countMissedTicks(sched, lastRun, now, 1000)
	assert.False(t, truncated)
	assert.Equal(t, 2, got,
		"only the two distinct wall-clock ticks (02:00, 02:30) are real misses; the DST-rewound duplicates must not double the count")
	assert.Equal(t, 2, lastTick.In(loc).Hour())
	assert.Equal(t, 30, lastTick.In(loc).Minute())
}

// TestCountMissedTicks_DSTFallbackAnchorInsideRewoundHour: the daemon ran the
// 02:00 and 02:30 CEST ticks live, then went down before the clock fell back.
// The CET replays of those ticks are duplicates fireOnce would have recorded
// as dst_skipped, so nothing was missed. Counting started with an empty
// dedup set at the anchor, so both replays were reported (and re-run) as
// missed ticks.
func TestCountMissedTicks_DSTFallbackAnchorInsideRewoundHour(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)
	sched, err := cronspec.NewParser().Parse("CRON_TZ=Europe/Bratislava 0,30 2 * * *")
	require.NoError(t, err)

	lastRun := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC).In(loc) // 02:30 CEST, ran live
	now := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC).In(loc)      // 03:00 CET

	got, _, truncated := countMissedTicks(sched, lastRun, now, 1000)
	assert.False(t, truncated)
	assert.Equal(t, 0, got, "02:00 CET and 02:30 CET replay ticks that already ran; none was missed")
}

func TestRunMissedTickCatchUp(t *testing.T) {
	t.Run("policy=latest triggers one run", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC) // 4 missed ticks

		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 1, result.Triggered)
		assert.Len(t, runner.triggers, 1)
		assert.Equal(t, []TriggerRunOptions{{TriggeredBy: model.TriggeredByCron}}, runner.triggerOpts)
	})

	t.Run("policy=all triggers all missed runs", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC) // 4 missed ticks

		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		tasks := map[string]*model.Task{
			"my-task": catchupTask(100),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 4, result.Triggered)
		assert.Len(t, runner.triggers, 4)
	})

	t.Run("counts missed ticks in the task's own timezone, not the host's", func(t *testing.T) {
		// End-to-end guard for M4: catchupOneTask must evaluate the schedule in
		// the task's timezone before counting missed ticks (the helper-only test
		// covers only that the schedule is *built* in the right zone). A daily
		// midnight cron pinned to New York fires at 05:00 UTC (EST, UTC-5 in
		// January); evaluated in UTC it would fire at 00:00 UTC — a different
		// instant that yields a different missed count over the same window.
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		// Window straddles the offset so the two zones disagree on the count:
		//   New York midnights (05:00 UTC): Jan 15 05:00 and Jan 16 05:00 both
		//     fall in (anchor, now] → 2 missed ticks (the correct answer).
		//   UTC midnights (00:00 UTC): only Jan 16 00:00 falls in the window → 1.
		anchor := time.Date(2026, 1, 15, 3, 0, 0, 0, time.UTC)
		now := time.Date(2026, 1, 16, 6, 0, 0, 0, time.UTC)

		lastRun := &model.Run{ID: "last-run", TaskName: "my-task", CreatedAt: anchor}

		task := catchupTask(100)
		task.Cron = "0 0 * * *"
		task.Timezone = "America/New_York"
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 2, result.Triggered,
			"the New York midnights in the window must be counted in America/New_York, not UTC")
		assert.Len(t, runner.triggers, 2)
	})

	t.Run("policy=skip records the gap but triggers nothing", func(t *testing.T) {
		// Detection is independent of the re-run policy: skip alerts on the
		// miss (one browsable row + notification) while re-firing nothing.
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC) // 4 missed ticks
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}
		tasks := map[string]*model.Task{
			"my-task": catchupTask(0),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 0, result.Triggered, "skip never re-fires a missed tick")
		assert.Equal(t, 0, result.Errors)
		assert.Empty(t, runner.triggers)
		assert.Len(t, runner.missed, 1)
	})

	t.Run("never-run task first startup has no catch-up", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)

		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		// On first startup EnsureTaskRegistered inserts now; GetTaskRegistration
		// returns that same timestamp so countMissedTicks yields zero.
		reg := &model.TaskRegistration{TaskName: "my-task", FirstSeenAt: now}
		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(reg, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 0, result.Triggered)
		assert.Empty(t, runner.triggers)
		assert.Empty(t, runner.missed)
	})

	t.Run("never-run task catches up with policy=latest on subsequent restart", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		firstSeen := time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC) // 4 missed ticks ago

		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		reg := &model.TaskRegistration{TaskName: "my-task", FirstSeenAt: firstSeen}
		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(reg, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 1, result.Triggered)
		assert.Len(t, runner.triggers, 1)
	})

	t.Run("never-run task catches up all missed ticks with policy=all on subsequent restart", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		firstSeen := time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC) // 4 missed ticks ago

		tasks := map[string]*model.Task{
			"my-task": catchupTask(100),
		}

		reg := &model.TaskRegistration{TaskName: "my-task", FirstSeenAt: firstSeen}
		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(reg, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 4, result.Triggered)
		assert.Len(t, runner.triggers, 4)
	})

	t.Run("catch_up caps the backfill", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC) // 12 missed ticks at */5
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		task := catchupTask(100)
		*task.CatchUp = 5
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 5, result.Triggered, "cap of 5 must clamp the 12-tick backlog")
		assert.Len(t, runner.triggers, 5)
	})

	t.Run("per-second backlog is bounded by cap and reported as 'at least'", func(t *testing.T) {
		// A per-second schedule over a 2h outage is 7200 ticks. countMissedTicks
		// stops at the display floor instead of walking all of them, the re-run
		// caps at catch_up, and the recorded gap is reported honestly as
		// "at least N+" rather than understated.
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 12, 0, 0, 0, time.UTC)
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		task := catchupTask(100)
		task.Cron = "* * * * * *"
		*task.CatchUp = 5
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 5, result.Triggered, "cap of 5 must clamp the per-second backlog")
		assert.Len(t, runner.triggers, 5)
		require.Len(t, runner.missed, 1)
		assert.Contains(t, runner.missed[0].reason, "at least")
		assert.Contains(t, runner.missed[0].reason, "+")
	})

	t.Run("truncated backlog anchors the missed row at now, not the capped tick", func(t *testing.T) {
		// When counting truncates, the recorded anchor must be now — not the
		// maxCount-th tick — so a rapid restart doesn't re-count and re-alert the
		// same gap. policy=skip is the exposed case: it triggers no catch-up run
		// whose CreatedAt=now would otherwise advance the anchor.
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 12, 0, 0, 0, time.UTC)
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC), // 7200 per-second ticks
		}

		task := catchupTask(0)
		task.Cron = "* * * * * *"
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 0, result.Triggered, "skip policy re-runs nothing")
		require.Len(t, runner.missed, 1)
		assert.True(t, runner.missed[0].scheduledAt.Equal(now), "anchored at now, got %s", runner.missed[0].scheduledAt)
	})

	t.Run("catch_up above the backlog backfills everything", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC) // 12 missed ticks at */5
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		task := catchupTask(100)
		*task.CatchUp = 100
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 12, result.Triggered, "backlog under the cap must be backfilled in full")
		assert.Len(t, runner.triggers, 12)
	})

	t.Run("EnsureTaskRegistered error increments errors", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(false, assert.AnError)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)
		assert.Equal(t, 0, result.Triggered)
		assert.Equal(t, 1, result.Errors,
			"failure to register the task surfaces as a catch-up error, not a silent skip")
		assert.Empty(t, runner.triggers)
	})

	t.Run("invalid cron expression is treated as a catch-up error", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		// Tasks-with-cron go through validation upstream, but defence-in-depth
		// inside catchup itself shouldn't crash if it ever sees a bad cron.
		task := catchupTask(1)
		task.Cron = "not-a-cron"
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		// A valid anchor, so SnapshotCatchupAnchors doesn't skip the task before
		// RunMissedTickCatchUp ever reaches the cron parse this test targets.
		db.On("GetTaskRegistration", mock.Anything, "my-task").
			Return(&model.TaskRegistration{TaskName: "my-task", FirstSeenAt: now.Add(-time.Hour)}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)
		assert.Equal(t, 0, result.Triggered)
		assert.Equal(t, 1, result.Errors)
		assert.Empty(t, runner.triggers)
	})

	t.Run("GetTaskRegistration error is surfaced via resolveCatchupAnchor", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return((*model.TaskRegistration)(nil), assert.AnError)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)
		assert.Equal(t, 0, result.Triggered)
		assert.Equal(t, 1, result.Errors)
		assert.Empty(t, runner.triggers)
	})

	t.Run("missing registration skips silently", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return((*model.TaskRegistration)(nil), nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)
		assert.Equal(t, 0, result.Triggered)
		assert.Equal(t, 0, result.Errors,
			"missing registration isn't an error — the task simply has no anchor yet")
		assert.Empty(t, runner.triggers)
	})

	t.Run("TriggerRun failure counts as a catch-up error", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC) // 4 missed ticks
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)
		runner.triggerErr = assert.AnError

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)
		assert.Equal(t, 0, result.Triggered)
		assert.Equal(t, 1, result.Errors)
	})

	t.Run("no missed ticks no trigger", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 3, 0, 0, time.UTC) // 0 missed ticks

		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}

		tasks := map[string]*model.Task{
			"my-task": catchupTask(1),
		}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		result := runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		assert.Equal(t, 0, result.Triggered)
		assert.Empty(t, runner.triggers)
		assert.Empty(t, runner.missed)
	})

	t.Run("records one missed row anchored at the latest tick with the detected count", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC) // 4 missed ticks at */5
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}
		tasks := map[string]*model.Task{"my-task": catchupTask(1)}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		require.Len(t, runner.missed, 1)
		gotTick, gotReason := runner.missed[0].scheduledAt, runner.missed[0].reason
		wantTick := time.Date(2026, 4, 7, 10, 20, 0, 0, time.UTC)
		assert.True(t, wantTick.Equal(gotTick),
			"scheduledAt is the latest missed tick (the next-boot anchor): want %s, got %s", wantTick, gotTick)
		assert.Contains(t, gotReason, "4 scheduled runs missed")
		assert.Contains(t, gotReason, "since 2026-04-07 10:05")
	})

	t.Run("capped reason reports the full detected count, not the trigger count", func(t *testing.T) {
		db := newCatchupDB()
		runner := &fakeTaskRunner{}

		now := time.Date(2026, 4, 7, 11, 0, 0, 0, time.UTC) // 12 missed ticks at */5
		lastRun := &model.Run{
			ID:        "last-run",
			TaskName:  "my-task",
			CreatedAt: time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC),
		}
		task := catchupTask(100)
		*task.CatchUp = 5
		tasks := map[string]*model.Task{"my-task": task}

		db.On("EnsureTaskRegistered", mock.Anything, "my-task", now, false).Return(true, nil)
		db.On("GetTaskRegistration", mock.Anything, "my-task").Return(&model.TaskRegistration{TaskName: "my-task", LastRunAt: &lastRun.CreatedAt}, nil)

		runCatchUp(context.Background(), db, tasks, runner, now, time.UTC)

		require.Len(t, runner.missed, 1)
		gotReason := runner.missed[0].reason
		assert.Contains(t, gotReason, "12 scheduled runs missed",
			"alert reports the detected total even though only 5 were re-run")
		assert.Contains(t, gotReason, "catch_up")
	})
}

// TestCountMissedTicks_EveryNotDeduped mirrors
// TestSchedulerEveryFiresThroughDSTFallback for startup catch-up: the two must
// agree on what would have fired. An @every tick whose wall-clock reading
// repeats one from an hour earlier is still a missed run, so undercounting it
// would understate the downtime gap.
func TestCountMissedTicks_EveryNotDeduped(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bratislava")
	assert.NoError(t, err)

	sched, err := cronspec.NewParser().Parse("@every 30m")
	assert.NoError(t, err)

	// 02:00 CEST through 03:00 CET on the fall-back day: four 30-minute ticks,
	// of which 02:30 CEST and 02:30 CET share a wall-clock reading.
	lastRun := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC).In(loc)
	now := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC).In(loc)

	got, _, truncated := countMissedTicks(sched, lastRun, now, 1000)
	assert.False(t, truncated)
	assert.Equal(t, 4, got, "all four fixed-interval ticks were missed; none is a DST duplicate")
}

// TestCountMissedTicks_StopsOnZeroNext: a schedule whose Next is the zero time
// (go-cron's @manual) used to spin forever at startup, the zero tick reading as
// a DST duplicate of itself on every pass.
func TestCountMissedTicks_StopsOnZeroNext(t *testing.T) {
	lastRun := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	done := make(chan int, 1)
	go func() {
		got, _, _ := countMissedTicks(cron.TriggeredSchedule{}, lastRun, lastRun.Add(time.Hour), 1000)
		done <- got
	}()
	got := await.Recv(t, done, 5*time.Second, "countMissedTicks did not return for a schedule that never fires")
	assert.Equal(t, 0, got)
}
