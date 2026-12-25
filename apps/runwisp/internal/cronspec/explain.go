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

// FiredHour is the wall-clock seconds fired within one wall hour, the span a DST
// fall-back can repeat. The live scheduler and the previews share it, so they skip
// the same ticks.
type FiredHour struct {
	hour  time.Time
	ticks map[time.Time]struct{}
}

// Repeat records a firing at t and reports whether that wall-clock second already
// fired in its wall hour. The rewound hour replays every tick in it (02:00 CEST,
// 02:30 CEST, 02:00 CET, 02:30 CET), so a repeat need not be adjacent.
func (f *FiredHour) Repeat(t time.Time) bool {
	// Read as UTC, so two firings compare equal across the offset change. Seconds
	// count: with a 6-field spec, :00 and :30 of a minute are not repeats.
	wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	if hour := wall.Truncate(time.Hour); f.ticks == nil || !f.hour.Equal(hour) {
		f.hour, f.ticks = hour, make(map[time.Time]struct{})
	}
	if _, seen := f.ticks[wall]; seen {
		return true
	}
	f.ticks[wall] = struct{}{}
	return false
}

// maxDSTRewind is the furthest a fall-back turns the clock back.
const maxDSTRewind = 2 * time.Hour

// Fires yields the ticks after from that the daemon runs, forever: Firings without
// the skipped repeats. It walks from before from, to know which ticks a later
// repeat would duplicate. @every has no repeats and counts from from.
func Fires(sched cron.Schedule, loc *time.Location, from time.Time) iter.Seq[time.Time] {
	return func(yield func(time.Time) bool) {
		start := from
		if !IsFixedInterval(sched) {
			start = from.Add(-maxDSTRewind)
		}
		for f := range Firings(sched, loc, start) {
			if f.Skipped || !f.At.After(from) {
				continue
			}
			if !yield(f.At) {
				return
			}
		}
	}
}

// Firings yields sched's ticks after from, forever, unless sched stops matching.
func Firings(sched cron.Schedule, loc *time.Location, from time.Time) iter.Seq[Firing] {
	return func(yield func(Firing) bool) {
		fixed := IsFixedInterval(sched)
		gap, hasGap := sched.(dstGapSchedule)
		var fired FiredHour
		for t := from; ; {
			var next time.Time
			shifted := false
			if hasGap {
				next, shifted = gap.next(t.In(loc))
			} else {
				next = sched.Next(t.In(loc))
			}
			// A zero or non-advancing Next ends the walk instead of spinning.
			if !next.After(t) {
				return
			}
			next = next.In(loc)
			t = next
			if !yield(Firing{At: next, Shifted: shifted, Skipped: !fixed && fired.Repeat(next)}) {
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
