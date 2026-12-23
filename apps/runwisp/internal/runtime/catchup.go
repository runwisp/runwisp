// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"log/slog"

	cron "github.com/netresearch/go-cron"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

type CatchUpResult struct {
	Triggered int
	Errors    int
}

// SnapshotCatchupAnchors resolves every schedulable task's catch-up anchor. A task
// absent from the result has none and is skipped. errs counts failed lookups.
//
// tasks must be the whole config: registrations of other tasks are forgotten
// first, so a removed task that comes back doesn't report its absence as missed.
//
// Call it before the scheduler and RunStartupTasks: both can create a run that
// would pass for the last run and hide the gap. RunMissedTickCatchUp runs later,
// once notify has subscribed, so the alert isn't lost.
func SnapshotCatchupAnchors(ctx context.Context, db storage.RunRepository, tasks map[string]*model.Task, now time.Time) (anchors map[string]time.Time, errs int) {
	anchors = make(map[string]time.Time, len(tasks))
	if err := db.ForgetTaskRegistrationsExcept(ctx, slices.Collect(maps.Keys(tasks))); err != nil {
		slog.Warn("Failed to forget registrations of removed tasks", "err", err)
		errs++
	}
	for _, task := range tasks {
		// Even catch_up = 0 records the gap. A held task gets no anchor until it is
		// schedulable, or the operator would be paged for ticks cron ran fine. One
		// registered before the hold is marked instead, so the boot after the hold
		// counts afresh.
		if !task.Schedulable() {
			if err := db.MarkTaskUnscheduled(ctx, task.Name); err != nil {
				slog.Warn("Failed to mark task as unscheduled", "task", task.Name, "err", err)
				errs++
			}
			continue
		}
		// A no-op after the first boot, where firstSeenAt == now yields no missed
		// ticks. An autostart = false task starts paused; RestorePauses loads that
		// later.
		if _, err := db.EnsureTaskRegistered(ctx, task.Name, now, task.StartsPaused()); err != nil {
			slog.Warn("Failed to register task for catch-up", "task", task.Name, "err", err)
			errs++
			continue
		}
		if err := db.AdvanceTaskRegistrationAnchor(ctx, task.Name, now); err != nil {
			slog.Warn("Failed to advance catch-up anchor", "task", task.Name, "err", err)
			errs++
			continue
		}
		at, ok, errCount := resolveCatchupAnchor(ctx, db, task)
		errs += errCount
		if ok {
			anchors[task.Name] = at
		}
	}
	return anchors, errs
}

// RunMissedTickCatchUp triggers the catch-up runs for every task in anchors.
// defaultLoc is the [daemon] timezone, which a task's own overrides.
// snapshotErrors is added to the result's error count.
func RunMissedTickCatchUp(tasks map[string]*model.Task, runner RunTrigger, now time.Time, defaultLoc *time.Location, anchors map[string]time.Time, snapshotErrors int) CatchUpResult {
	result := CatchUpResult{Errors: snapshotErrors}
	parser := cronspec.NewParser()

	for _, task := range tasks {
		if !task.Schedulable() {
			continue
		}
		anchor, ok := anchors[task.Name]
		if !ok {
			continue
		}
		triggered, errors := catchupOneTask(parser, task, runner, now, defaultLoc, anchor)
		result.Triggered += triggered
		result.Errors += errors
	}

	return result
}

// catchupSchedule resolves the zone the way the live scheduler does, or ticks
// would be counted in the wrong one.
func catchupSchedule(parser cron.ScheduleParser, task *model.Task, defaultLoc *time.Location) (cron.Schedule, *time.Location, error) {
	spec, loc := cronspec.Resolve(task.Cron, task.Timezone, defaultLoc)
	schedule, err := parser.Parse(spec)
	if err != nil {
		return nil, nil, err
	}
	return schedule, loc, nil
}

func catchupOneTask(parser cron.ScheduleParser, task *model.Task, runner RunTrigger, now time.Time, defaultLoc *time.Location, anchor time.Time) (triggered, errors int) {
	schedule, loc, err := catchupSchedule(parser, task, defaultLoc)
	if err != nil {
		slog.Warn("Failed to parse schedule for catch-up", "task", task.Name, "err", err)
		return 0, 1
	}
	// A schedule without its own zone keeps its input's location, so this is what
	// pins it to defaultLoc.
	now = now.In(loc)
	anchor = anchor.In(loc)

	// +1 so computeCatchupTriggers can still see that the backlog exceeds
	// catch_up. The floor keeps the reported gap right for realistic backlogs.
	countCap := max(task.CatchUpValue(), catchupCountDisplayFloor) + 1
	missedCount, lastTick, truncated := countMissedTicks(schedule, anchor, now, countCap)
	if missedCount == 0 {
		return 0, 0
	}

	triggerCount, capped := computeCatchupTriggers(task, missedCount)
	if capped {
		slog.Warn("Catch-up backlog exceeded catch_up; dropping older missed ticks",
			"task", task.Name,
			"missed", missedCount,
			"catch_up", task.CatchUpValue(),
			"triggering", triggerCount,
			"dropped", missedCount-triggerCount,
		)
	} else {
		// DEBUG: the startup banner already reports the total.
		slog.Debug("Recorded missed cron ticks",
			"task", task.Name,
			"missed", missedCount,
			"triggering", triggerCount,
			"catch_up", task.CatchUpValue(),
		)
	}

	// One "missed" row and alert per task and gap, whatever the re-run policy, with
	// the full count even when catch_up drops older ticks.
	firstTick := schedule.Next(anchor)
	// The row's CreatedAt anchors the next restart. After a truncated count
	// lastTick is only the maxCount-th tick, so anchor at now, or the next restart
	// would report this gap again.
	anchorTick := lastTick
	if truncated {
		anchorTick = now
	}
	reason := MissedRunReason(missedCount, firstTick, capped, triggerCount, truncated)
	if err := runner.RecordMissedRun(task.Name, anchorTick, reason); err != nil {
		slog.Error("Failed to record missed run", "task", task.Name, "err", err)
		errors++
	}

	for range triggerCount {
		if _, err := runner.TriggerRunWithOptions(task.Name, TriggerRunOptions{TriggeredBy: model.TriggeredByCron}); err != nil {
			slog.Error("Failed to trigger catch-up run", "task", task.Name, "err", err)
			errors++
		} else {
			triggered++
		}
	}
	return triggered, errors
}

// resolveCatchupAnchor returns the latest of the task's first-seen time, its last
// run (known even after retention deleted the row) and its last schedule resume,
// since a paused window isn't missed. ok is false when the task is paused now or
// has no registration, and when the lookup failed, which alone counts as an error.
func resolveCatchupAnchor(ctx context.Context, db storage.RunRepository, task *model.Task) (time.Time, bool, int) {
	reg, err := db.GetTaskRegistration(ctx, task.Name)
	if err != nil {
		slog.Warn("Failed to query task registration for catch-up", "task", task.Name, "err", err)
		return time.Time{}, false, 1
	}
	if reg == nil || reg.PausedAt != nil {
		return time.Time{}, false, 0
	}
	anchor := reg.FirstSeenAt
	for _, floor := range []*time.Time{reg.LastRunAt, reg.ResumedAt} {
		if floor != nil && floor.After(anchor) {
			anchor = *floor
		}
	}
	return anchor, true, 0
}

// computeCatchupTriggers returns how many ticks to re-run, the newest catch_up of
// them. capped is true only when a nonzero catch_up dropped older ones.
func computeCatchupTriggers(task *model.Task, missedCount int) (triggers int, capped bool) {
	catchUpCap := task.CatchUpValue()
	if missedCount > catchUpCap {
		return catchUpCap, catchUpCap > 0
	}
	return missedCount, false
}

// catchupCountDisplayFloor is how far countMissedTicks walks at least, so the
// reported gap is right for realistic backlogs. Without a bound, a sub-minute
// schedule over a long outage would step millions of ticks.
const catchupCountDisplayFloor = 1000

// countMissedTicks counts the ticks after lastRunTime up to now and returns the
// latest. It stops at maxCount with truncated=true.
//
// A DST fall-back duplicate is walked past: live, fireOnce suppresses it as
// ReasonDSTSkipped. The rewound hour replays every tick in it (02:00 CEST, 02:30
// CEST, 02:00 CET, 02:30 CET), so a duplicate need not be adjacent. This must
// mirror fireOnce's firedHour. @every schedules are exempt, as there.
func countMissedTicks(schedule cron.Schedule, lastRunTime, now time.Time, maxCount int) (count int, lastTick time.Time, truncated bool) {
	fixedInterval := cronspec.IsFixedInterval(schedule)
	var fired firedHour
	if !fixedInterval {
		// Seed with the ticks up to lastRunTime: when the daemon stopped inside a
		// rewound hour, a later replay duplicates one that already fired.
		for prev, next := lastRunTime.Add(-maxDSTRewind), schedule.Next(lastRunTime.Add(-maxDSTRewind)); next.After(prev) && !next.After(lastRunTime); prev, next = next, schedule.Next(next) {
			fired.repeat(wallSecond(next))
		}
	}
	// A zero or non-advancing Next ends the walk instead of spinning.
	for prev, next := lastRunTime, schedule.Next(lastRunTime); next.After(prev) && !next.After(now); prev, next = next, schedule.Next(next) {
		if !fixedInterval && fired.repeat(wallSecond(next)) {
			continue
		}

		count++
		lastTick = next
		if count >= maxCount {
			return count, lastTick, true
		}
	}
	return count, lastTick, false
}

// MissedRunReason is the sentence on the missed run and in the notification. It
// gives the full count, or "at least N+" after a truncated one, and how many were
// re-run when catch_up capped it.
func MissedRunReason(missedCount int, since time.Time, capped bool, triggered int, truncated bool) string {
	atLeast, plus := "", ""
	if truncated {
		atLeast, plus = "at least ", "+"
	}
	reason := fmt.Sprintf("%s%d%s scheduled run%s missed since %s (daemon was down)",
		atLeast, missedCount, plus, textutil.Pluralize(missedCount, "", "s"), since.Format("2006-01-02 15:04"))
	if capped {
		reason += fmt.Sprintf("; re-ran the most recent %d, older ticks dropped per catch_up", triggered)
	}
	return reason
}
