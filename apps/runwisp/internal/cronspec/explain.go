// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cronspec

import (
	"fmt"
	"iter"
	"strings"
	"time"

	cron "github.com/netresearch/go-cron"

	lnquy "github.com/lnquy/cron"
)

// Resolve returns the spec to parse, with CRON_TZ= when the task has its own
// timezone, and the location for wall-clock evaluation: the task's, else
// defaultLoc, else time.Local. Shared so the scheduler, catch-up and config
// checks read a schedule the same way.
func Resolve(cronExpr, taskTZ string, defaultLoc *time.Location) (spec string, loc *time.Location) {
	spec, loc = cronExpr, defaultLoc
	if loc == nil {
		loc = time.Local
	}
	if taskTZ != "" {
		spec = "CRON_TZ=" + taskTZ + " " + cronExpr
		// If this fails, the caller's Parse reports the error.
		if l, err := time.LoadLocation(taskTZ); err == nil {
			loc = l
		}
	}
	return spec, loc
}

// IsFixedInterval reports whether a schedule is an @every. It fires on elapsed
// time, so the fall-back dedup of repeated wall-clock seconds must skip it. Its
// phase depends on when the task was registered, so it can't be previewed.
func IsFixedInterval(schedule cron.Schedule) bool {
	_, ok := schedule.(cron.ConstantDelaySchedule)
	return ok
}

type Firing struct {
	At time.Time
	// Shifted: the wall time falls in a spring-forward gap.
	Shifted bool
	// Skipped: a fall-back repeat, which the scheduler records as dst_skipped
	// instead of running. Never set for @every.
	Skipped bool
}

// wall is a wall-clock second without its UTC offset, so it compares equal
// across a fall-back.
type wall struct {
	year        int
	month       time.Month
	day, hour   int
	minute, sec int
}

// Firings yields sched's ticks after from, forever. The DST rules must mirror
// the live scheduler (Scheduler.fireOnce), so `validate --explain` prints what
// the daemon will do.
func Firings(sched cron.Schedule, loc *time.Location, from time.Time) iter.Seq[Firing] {
	return func(yield func(Firing) bool) {
		fixed := IsFixedInterval(sched)
		gap, hasGap := sched.(dstGapSchedule)
		seen := map[wall]struct{}{}
		var seenHour wall
		for t := from; ; {
			var next time.Time
			shifted := false
			if hasGap {
				next, shifted = gap.next(t.In(loc))
			} else {
				next = sched.Next(t.In(loc))
			}
			if next.IsZero() {
				return
			}
			next = next.In(loc)
			t = next

			w := wall{next.Year(), next.Month(), next.Day(), next.Hour(), next.Minute(), next.Second()}
			if hour := (wall{year: w.year, month: w.month, day: w.day, hour: w.hour}); hour != seenHour {
				seenHour, seen = hour, map[wall]struct{}{}
			}
			_, skipped := seen[w]
			seen[w] = struct{}{}
			if !yield(Firing{At: next, Shifted: shifted, Skipped: skipped && !fixed}) {
				return
			}
		}
	}
}

var descriptors = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0", "@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

// Describe renders a cron expression in plain English. It ignores a TZ= prefix
// and returns the expression itself when it can't describe it.
func Describe(spec string) string {
	expr := strings.Join(fieldsAfterTZ(spec), " ")
	if every, ok := strings.CutPrefix(expr, "@every "); ok {
		if words := describeEvery(strings.TrimSpace(every)); words != "" {
			return words
		}
		return expr
	}
	if five, ok := descriptors[expr]; ok {
		expr = five
	}
	// The descriptor only knows a last weekday as Quartz's "5L".
	expr = strings.NewReplacer("#L", "L", "#l", "l").Replace(expr)
	d, err := lnquy.NewDescriptor(lnquy.Use24HourTimeFormat(true))
	if err != nil {
		return expr
	}
	words, err := d.ToDescription(expr, lnquy.Locale_en)
	if err != nil {
		return expr
	}
	return words
}

// describeEvery returns "" for a duration it can't parse or below a second.
func describeEvery(duration string) string {
	d, err := time.ParseDuration(duration)
	if err != nil || d < time.Second {
		return ""
	}
	var parts []string
	for _, u := range []struct {
		unit time.Duration
		name string
	}{{time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		n := int64(d / u.unit)
		d %= u.unit
		if n == 0 {
			continue
		}
		if n != 1 {
			u.name += "s"
		}
		parts = append(parts, fmt.Sprintf("%d %s", n, u.name))
	}
	return "Every " + strings.Join(parts, " ")
}

// FormatInstant renders "Mon 2026-10-19 03:00 CEST", with seconds only when they
// aren't zero.
func FormatInstant(t time.Time) string {
	layout := "Mon 2006-01-02 15:04 MST"
	if t.Second() != 0 {
		layout = "Mon 2006-01-02 15:04:05 MST"
	}
	return t.Format(layout)
}
