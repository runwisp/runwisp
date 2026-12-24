// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package cronspec

import (
	"testing"
	"time"

	cron "github.com/netresearch/go-cron"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	tests := []struct {
		name     string
		spec     string
		timezone string
		wantErr  bool
	}{
		{name: "five fields", spec: "0 3 * * *"},
		{name: "step", spec: "*/5 * * * *"},
		{name: "descriptor hourly", spec: "@hourly"},
		{name: "descriptor every", spec: "@every 1h30m"},
		{name: "with timezone", spec: "0 3 * * *", timezone: "Europe/Bratislava"},
		{name: "six fields with seconds", spec: "0 0 3 * * *"},
		{name: "six fields sub-minute step", spec: "*/30 * * * * *"},
		{name: "six fields with timezone", spec: "*/30 * * * * *", timezone: "Europe/Bratislava"},
		{name: "day-of-week 7 is sunday", spec: "47 6 * * 7"},
		{name: "day-of-week list with 7", spec: "0 3 * * 1,7"},
		{name: "day-of-week range ending in 7", spec: "0 3 * * 5-7"},
		{name: "six fields with day-of-week 7", spec: "0 47 6 * * 7"},
		{name: "day-of-week 7 with a timezone", spec: "47 6 * * 7", timezone: "Europe/Bratislava"},
		{name: "named day-of-week range ending in 7", spec: "0 3 * * sun-7"},
		{name: "leap day", spec: "0 0 29 2 *"},
		{name: "every one second", spec: "@every 1s"},
		{name: "christmas on a sunday", spec: "0 9 25 12 */7"},
		{name: "new year on a sunday", spec: "0 0 1 1 */7"},
		{name: "leap day on a stepped weekday", spec: "0 0 29 2 */3"},
		{name: "impossible day or a weekday", spec: "0 0 30 2 1"},
		{name: "never fires feb 30", spec: "0 0 30 2 *", wantErr: true},
		{name: "never fires feb 30 on stepped weekdays", spec: "0 0 30 2 */2", wantErr: true},
		{name: "never fires apr 31", spec: "0 0 31 4 *", wantErr: true},
		{name: "never fires with timezone", spec: "0 0 30 2 *", timezone: "Europe/Bratislava", wantErr: true},
		{name: "every zero", spec: "@every 0s", wantErr: true},
		{name: "every negative", spec: "@every -1s", wantErr: true},
		{name: "every sub-second", spec: "@every 1ms", wantErr: true},
		{name: "every sub-second with timezone", spec: "@every 500ms", timezone: "UTC", wantErr: true},
		{name: "every fractional second", spec: "@every 1500ms", wantErr: true},
		{name: "every fractional second with timezone", spec: "@every 1m0.5s", timezone: "UTC", wantErr: true},
		{name: "every whole seconds in ms", spec: "@every 2000ms"},
		{name: "four fields", spec: "* * * *", wantErr: true},
		{name: "seven fields", spec: "0 0 0 3 * * *", wantErr: true},
		{name: "out of range minute", spec: "61 * * * *", wantErr: true},
		{name: "out of range second", spec: "61 * * * * *", wantErr: true},
		{name: "garbage", spec: "every day at noon", wantErr: true},
		{name: "bad timezone", spec: "0 3 * * *", timezone: "Mars/Olympus", wantErr: true},
		{name: "manual descriptor", spec: "@manual", wantErr: true},
		{name: "triggered descriptor", spec: "@triggered", wantErr: true},
		{name: "none descriptor", spec: "@none", wantErr: true},
		{name: "manual descriptor with timezone", spec: "@manual", timezone: "UTC", wantErr: true},
		{name: "wrapped day-of-week range", spec: "0 3 * * FRI-MON/2"},
		{name: "wrapped day-of-week out of range", spec: "0 3 * * 9-3", wantErr: true},
		{name: "wrapped hour out of range", spec: "0 30-2 * * *", wantErr: true},
		{name: "wrapped minute out of range", spec: "70-2 * * * *", wantErr: true},
		{name: "wrapped month out of range", spec: "0 0 1 13-2 *", wantErr: true},
		{name: "wrapped hour", spec: "0 22-2 * * *"},
		{name: "last day", spec: "0 0 L * *"},
		{name: "last day of february", spec: "0 0 L 2 *"},
		{name: "last day offset", spec: "0 0 L-3 * *"},
		{name: "last weekday", spec: "0 0 LW * *"},
		{name: "nearest weekday", spec: "0 0 15W * *"},
		{name: "nearest weekday to the leap day", spec: "0 0 29W 2 *"},
		{name: "last day in a list", spec: "0 0 1,L * *"},
		{name: "nth weekday", spec: "0 0 * * FRI#3"},
		{name: "last weekday of the month", spec: "0 0 * * 5#L"},
		{name: "last day with seconds", spec: "0 0 0 L * *"},
		{name: "nearest weekday never fires in february", spec: "0 0 30W 2 *", wantErr: true},
		{name: "last day offset never fires in february", spec: "0 0 L-29 2 *", wantErr: true},
		{name: "last day with a step", spec: "0 0 L/2 * *", wantErr: true},
		{name: "last day offset with a step", spec: "0 0 L-3/2 * *", wantErr: true},
		{name: "nearest weekday with a step", spec: "0 0 15W/2 * *", wantErr: true},
		{name: "nth weekday out of range", spec: "0 0 * * FRI#6", wantErr: true},
		{name: "nth weekday with a step", spec: "0 0 * * FRI#3/2", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.spec, tt.timezone)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestParserRejectsWhatValidateRejects: the never-fires and sub-second @every
// checks live in the parser, so callers that parse without Validate (the
// scheduler, the TUI's next-run hint, the demo seeder) never see a schedule
// whose Next is the zero time.
func TestParserRejectsWhatValidateRejects(t *testing.T) {
	for _, spec := range []string{"0 0 30 2 *", "@every 1ms", "@every 1500ms", "@manual", "@triggered", "@none", "CRON_TZ=UTC @manual"} {
		_, err := NewParser().Parse(spec)
		assert.Error(t, err, spec)
	}
}

// TestSundayIsSeven is the regression test for the day-of-week 7 rejection.
// robfig/cron, RunWisp's earlier cron library, bounded dow at 0-6, so `47 6 * * 7` — the line Debian's and
// Ubuntu's own /etc/crontab ships to run /etc/cron.weekly — was refused with
// "end of range (7) above maximum (6)" and the box's housekeeping silently
// stopped being scheduled. Every 7-form must now parse and fire exactly like the
// 0-form it means.
func TestSundayIsSeven(t *testing.T) {
	// tuesday is an ordinary evaluation point with no DST transition near it.
	tuesday := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		spec  string
		equiv string
	}{
		{name: "bare 7", spec: "47 6 * * 7", equiv: "47 6 * * 0"},
		{name: "list containing 7", spec: "0 3 * * 1,7", equiv: "0 3 * * 0,1"},
		{name: "range ending in 7", spec: "0 3 * * 5-7", equiv: "0 3 * * 0,5,6"},
		{name: "range starting at 7", spec: "0 3 * * 7-1", equiv: "0 3 * * 0-1"},
		// vixie folds day 7 into day 0 after expanding the range, so 1-7 is the
		// whole week — not an inverted range, and not Monday alone.
		{name: "named range ending in 7", spec: "0 3 * * sun-7", equiv: "0 3 * * *"},
		{name: "named range ending in 7 from friday", spec: "0 3 * * FRI-7", equiv: "0 3 * * 0,5,6"},
		{name: "range 1-7 is every day", spec: "0 3 * * 1-7", equiv: "0 3 * * *"},
		{name: "range 0-7 is every day", spec: "0 3 * * 0-7", equiv: "0 3 * * *"},
		{name: "range with a step", spec: "0 3 * * 5-7/2", equiv: "0 3 * * 0,5"},
		// A bare 7 is already vixie's field max, so no step can ever add a value
		// beyond Sunday itself — this must resolve to Sunday only, not wrap around
		// into other days.
		{name: "bare 7 with a step", spec: "0 3 * * 7/2", equiv: "0 3 * * 0"},
		{name: "bare 7 with a step of 1", spec: "0 3 * * 7/1", equiv: "0 3 * * 0"},
		// A bare "N/step" (no explicit high) takes vixie's implicit field max of 7,
		// so it must reach Sunday even though the field text contains no literal 7.
		{name: "bare step from 1 reaches sunday", spec: "0 3 * * 1/2", equiv: "0 3 * * 1,3,5,0"},
		{name: "bare step from 5 reaches sunday", spec: "0 3 * * 5/2", equiv: "0 3 * * 5,0"},
		{name: "bare step from 3 reaches sunday", spec: "0 3 * * 3/2", equiv: "0 3 * * 3,5,0"},
		// A bare "N/step" that never lands on 7 is plain 0-6 arithmetic.
		{name: "bare step from 0 unchanged", spec: "0 3 * * 0/2", equiv: "0 3 * * 0,2,4,6"},
		{name: "list with a stepped 7", spec: "0 3 * * 1,7/3", equiv: "0 3 * * 0,1"},
		{name: "six-field form", spec: "30 47 6 * * 7", equiv: "30 47 6 * * 0"},
		{name: "with a CRON_TZ prefix", spec: "CRON_TZ=UTC 47 6 * * 7", equiv: "CRON_TZ=UTC 47 6 * * 0"},
		// Sunday-as-7 must not reach any other field, nor a step of 7.
		{name: "step of 7 in dow untouched", spec: "0 3 * * */7", equiv: "0 3 * * 0"},
		{name: "step of 7 in minutes untouched", spec: "*/7 * * * *", equiv: "*/7 * * * *"},
		{name: "7 in the other fields untouched", spec: "7 7 7 7 *", equiv: "7 7 7 7 *"},
		{name: "named sunday still works", spec: "0 3 * * SUN", equiv: "0 3 * * 0"},
		// Wrap-around ranges walk the 7-day week: Sunday is in it once, not twice.
		{name: "stepped wrap fri-mon", spec: "0 3 * * FRI-MON/2", equiv: "0 3 * * 0,5"},
		{name: "stepped wrap sat-mon", spec: "0 3 * * SAT-MON/2", equiv: "0 3 * * 1,6"},
		{name: "stepped wrap from 7", spec: "0 3 * * 7-3/2", equiv: "0 3 * * 0,2"},
		{name: "unstepped wrap", spec: "0 3 * * fri-tue", equiv: "0 3 * * 0,1,2,5,6"},
		{name: "wrap in a list", spec: "0 3 * * 3,6-1/2", equiv: "0 3 * * 1,3,6"},
		{name: "stepped wrap six-field", spec: "0 0 3 * * 5-1/2", equiv: "0 0 3 * * 0,5"},
		{name: "hour wrap untouched", spec: "0 22-2/2 * * *", equiv: "0 0,2,22 * * *"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := NewParser().Parse(tt.spec)
			require.NoError(t, err)
			want, err := NewParser().Parse(tt.equiv)
			require.NoError(t, err)

			from := tuesday
			for i := 0; i < 10; i++ {
				got := sched.Next(from)
				assert.Equal(t, want.Next(from), got, "firing %d from %s", i, from)
				from = got
			}
		})
	}
}

// TestStockDebianWeeklyLineFiresOnSunday pins the actual behaviour the alias
// exists for, rather than only an equivalence between two specs.
func TestStockDebianWeeklyLineFiresOnSunday(t *testing.T) {
	sched, err := NewParser().Parse("47 6 * * 7")
	require.NoError(t, err)

	next := sched.Next(time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC))
	assert.Equal(t, time.Sunday, next.Weekday())
	assert.Equal(t, time.Date(2026, 8, 9, 6, 47, 0, 0, time.UTC), next)
}

// TestSupersetOfStandardParser guards the contract that cronspec's grammar is a
// superset of go-cron's standard parser — the one cron.New would use without an
// explicit WithParser. Every spec the standard parser accepts, cronspec must
// also accept (no 5-field regression); cronspec additionally accepts a leading
// seconds field. If parseOptions ever dropped a standard option, validation and
// scheduling would reject specs the userbase already relies on.
func TestSupersetOfStandardParser(t *testing.T) {
	specs := []string{
		"0 3 * * *",
		"*/5 * * * *",
		"@hourly",
		"@daily",
		"@every 90m",
		"CRON_TZ=UTC 0 3 * * *",
		"* * * *",
		"61 * * * *",
		"nonsense",
	}
	for _, spec := range specs {
		_, oursErr := NewParser().Parse(spec)
		_, stdErr := cron.ParseStandard(spec)
		if stdErr == nil {
			require.NoError(t, oursErr,
				"cronspec rejected a spec the standard parser accepts (5-field regression): %q", spec)
		}
	}
}

// TestAcceptsSixFieldSeconds is the additive half of the superset contract: the
// leading seconds field that the standard parser rejects, cronspec accepts.
func TestAcceptsSixFieldSeconds(t *testing.T) {
	spec := "*/30 * * * * *"

	_, oursErr := NewParser().Parse(spec)
	require.NoError(t, oursErr, "cronspec should accept a 6-field spec")

	_, stdErr := cron.ParseStandard(spec)
	require.Error(t, stdErr, "standard parser should still reject a 6-field spec")
}

// TestSpringForwardGapRecovered is the regression test for the spring-forward
// DST skip: a daily tick whose wall-clock time falls in the missing hour must
// fire at the gap end ("the next valid time, once"), not silently vanish and
// wrap to the next day. Europe/Bratislava springs forward on 2024-03-31, when
// 02:00 → 03:00 and the whole 02:00 hour never occurs locally.
func TestSpringForwardGapRecovered(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	parser := NewParser()
	// Evaluate from just after midnight on the spring-forward day.
	from := time.Date(2024, 3, 31, 0, 30, 0, 0, loc)

	tests := []struct {
		name string
		spec string
		// want is the expected local wall-clock of the next firing, in loc.
		want time.Time
	}{
		{
			// The bug: naive Next steps 01:xx straight to 03:00, never matches
			// hour 2, and wraps to 2024-04-01 02:00. We must fire at the gap end.
			name: "tick in the gap fires at gap end",
			spec: "0 2 * * *",
			want: time.Date(2024, 3, 31, 3, 0, 0, 0, loc),
		},
		{
			// :30 inside the missing hour normalizes forward by the gap (one
			// hour), exactly as time.Date would for the non-existent 02:30.
			name: "sub-hour tick in the gap normalizes forward",
			spec: "30 2 * * *",
			want: time.Date(2024, 3, 31, 3, 30, 0, 0, loc),
		},
		{
			// A tick after the gap is untouched — the recovery must not move it.
			name: "tick after the gap is untouched",
			spec: "0 5 * * *",
			want: time.Date(2024, 3, 31, 5, 0, 0, 0, loc),
		},
		{
			// The gap-end time itself exists and is matched normally.
			name: "tick at the gap end is untouched",
			spec: "0 3 * * *",
			want: time.Date(2024, 3, 31, 3, 0, 0, 0, loc),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := parser.Parse(tt.spec)
			require.NoError(t, err)
			got := sched.Next(from)
			assert.True(t, tt.want.Equal(got),
				"want %s, got %s", tt.want.Format("2006-01-02 15:04:05 MST"), got.In(loc).Format("2006-01-02 15:04:05 MST"))
		})
	}
}

// TestSpringForwardGapBeyondOneHourStep covers gaps go-cron's own h → h+2
// recovery misses: a gap at midnight and a 30-minute shift. Each tick must run
// once at the first valid instant after the gap, not wrap to the next match.
func TestSpringForwardGapBeyondOneHourStep(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	lordHowe, err := time.LoadLocation("Australia/Lord_Howe")
	require.NoError(t, err)

	tests := []struct {
		name string
		spec string
		from time.Time
		want time.Time
	}{
		{
			// Chile skips 00:00-01:00 on 2025-09-07.
			name: "midnight gap",
			spec: "0 0 * * *",
			from: time.Date(2025, 9, 6, 12, 0, 0, 0, santiago),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
		{
			// 2025-09-07 is a Sunday: the week's only tick is in the gap.
			name: "weekly in a midnight gap",
			spec: "@weekly",
			from: time.Date(2025, 9, 6, 12, 0, 0, 0, santiago),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
		{
			// Lord Howe skips 02:00-02:30 on 2025-10-05.
			name: "thirty-minute gap",
			spec: "0 2 * * *",
			from: time.Date(2025, 10, 5, 0, 30, 0, 0, lordHowe),
			want: time.Date(2025, 10, 5, 2, 30, 0, 0, lordHowe),
		},
		{
			// The first Sunday of September 2025 is the gap day.
			name: "nth weekday in a midnight gap",
			spec: "0 0 * * SUN#1",
			from: time.Date(2025, 9, 6, 12, 0, 0, 0, santiago),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
		{
			// L-23 is September 7th, the gap day.
			name: "last-day offset in a midnight gap",
			spec: "0 0 L-23 9 *",
			from: time.Date(2025, 9, 6, 12, 0, 0, 0, santiago),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
		{
			// Months from `from` to the tick, in the same UTC offset as it: the
			// winter in between must not hide the gap.
			name: "yearly tick in a midnight gap",
			spec: "0 0 7 9 *",
			from: time.Date(2025, 1, 1, 0, 0, 0, 0, santiago),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
		{
			name: "pinned zone, evaluated from UTC",
			spec: "CRON_TZ=America/Santiago 0 0 * * *",
			from: time.Date(2025, 9, 6, 16, 0, 0, 0, time.UTC),
			want: time.Date(2025, 9, 7, 1, 0, 0, 0, santiago),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := NewParser().Parse(tt.spec)
			require.NoError(t, err)
			got := sched.Next(tt.from)
			require.True(t, tt.want.Equal(got), "want %s, got %s", tt.want, got)
			// Fires once: the next tick is the following regular one.
			after := sched.Next(got)
			assert.True(t, after.Sub(got) >= 23*time.Hour, "repeat at %s", after)
		})
	}
}

// TestSpringForwardFiresOnce confirms the recovered gap tick is a single real
// instant: stepping Next forward from it yields the following day's tick, not a
// repeat of the same firing.
func TestSpringForwardFiresOnce(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Bratislava")
	require.NoError(t, err)

	sched, err := NewParser().Parse("0 2 * * *")
	require.NoError(t, err)

	first := sched.Next(time.Date(2024, 3, 31, 0, 30, 0, 0, loc))
	require.True(t, time.Date(2024, 3, 31, 3, 0, 0, 0, loc).Equal(first))

	next := sched.Next(first)
	want := time.Date(2024, 4, 1, 2, 0, 0, 0, loc)
	assert.True(t, want.Equal(next), "want %s, got %s", want, next.In(loc))
}

// TestSteppedStarDaysAreAnded is the regression test for "*/N" in a day field.
// vixie and cronie set DOM_STAR / DOW_STAR whenever the field starts with '*',
// so "0 0 */2 * 1" is odd days that are also Mondays. go-cron drops its star flag
// for any step above 1 and ORs the two fields instead, firing on every odd day
// plus every Monday.
func TestSteppedStarDaysAreAnded(t *testing.T) {
	from := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC) // a Saturday
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }

	tests := []struct {
		name string
		spec string
		want []time.Time
	}{
		{
			name: "stepped star day-of-month with a weekday",
			spec: "0 0 */2 * 1",
			want: []time.Time{day(8, 3), day(8, 17), day(8, 31), day(9, 7)},
		},
		{
			name: "stepped star day-of-week with a day of month",
			spec: "0 0 1 * */2",
			want: []time.Time{day(9, 1), day(10, 1), day(11, 1), day(12, 1)},
		},
		{
			name: "six-field form",
			spec: "0 0 0 */2 * 1",
			want: []time.Time{day(8, 3), day(8, 17), day(8, 31), day(9, 7)},
		},
		{
			name: "behind a CRON_TZ prefix",
			spec: "CRON_TZ=UTC 0 0 */2 * 1",
			want: []time.Time{day(8, 3), day(8, 17), day(8, 31), day(9, 7)},
		},
		{
			// No leading '*': vixie ORs these, so the fix must not touch it.
			name: "explicit stepped range still ORs",
			spec: "0 0 1-31/2 * 1",
			want: []time.Time{day(8, 3), day(8, 5), day(8, 7), day(8, 9)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := NewParser().Parse(tt.spec)
			require.NoError(t, err)
			var got []time.Time
			for next := from; len(got) < len(tt.want); {
				next = sched.Next(next)
				got = append(got, next.UTC())
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestOversizedStepsSelectRangeStart guards configs written for robfig/cron and
// vixie cron, which accept a step at or above its range size and fire only on
// the range start. go-cron rejects them, so cronspec rewrites them.
func TestOversizedStepsSelectRangeStart(t *testing.T) {
	tests := []struct {
		name  string
		spec  string
		equiv string
	}{
		{name: "star step equal to the range", spec: "*/60 * * * *", equiv: "0 * * * *"},
		{name: "star step above the range", spec: "0 */24 * * *", equiv: "0 0 * * *"},
		{name: "range step", spec: "0-5/10 * * * *", equiv: "0 * * * *"},
		{name: "wraparound range step", spec: "0 22-2/30 * * *", equiv: "0 22 * * *"},
		{name: "named month", spec: "0 0 1 jan/12 *", equiv: "0 0 1 1 *"},
		{name: "list keeps its other terms", spec: "0,*/60 9 * * *", equiv: "0 9 * * *"},
		{name: "six-field seconds", spec: "*/60 * * * * *", equiv: "0 * * * * *"},
		{name: "behind a CRON_TZ prefix", spec: "CRON_TZ=UTC */60 * * * *", equiv: "CRON_TZ=UTC 0 * * * *"},
	}
	from := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := NewParser().Parse(tt.spec)
			require.NoError(t, err)
			want, err := NewParser().Parse(tt.equiv)
			require.NoError(t, err)
			got, exp := from, from
			for range 5 {
				got, exp = sched.Next(got), want.Next(exp)
				require.Equal(t, exp, got)
			}
		})
	}

	// The day-of-month is still a '*' field to vixie, so the 1st is ANDed with
	// Monday: the next Monday the 1st, not the next 1st or the next Monday.
	sched, err := NewParser().Parse("0 0 */40 * 1")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC), sched.Next(from))

	for _, spec := range []string{"*/0 * * * *", "*/x * * * *", "61/60 * * * *"} {
		_, err := NewParser().Parse(spec)
		assert.Error(t, err, spec)
	}
}

// TestExplain pins the expanded fields and the per-field errors behind
// `runwisp sdk-cron --json` (and the SDK's validateDetailed and parse).
func TestExplain(t *testing.T) {
	fields, errs := Explain("*/20 9-10 * jan sun,7")
	require.Empty(t, errs)
	assert.Equal(t, &Fields{
		Second:     []int{0},
		Minute:     []int{0, 20, 40},
		Hour:       []int{9, 10},
		DayOfMonth: []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31},
		Month:      []int{1},
		DayOfWeek:  []any{0},
	}, fields)

	// The day specials are not bitset days, so they are listed as written.
	fields, errs = Explain("0 0 1,L,L-2,LW,15W * 5#3,0#L")
	require.Empty(t, errs)
	assert.Equal(t, []any{1, "L", "L-2", "LW", "15W"}, fields.DayOfMonth)
	assert.Equal(t, []any{"5#3", "0#L"}, fields.DayOfWeek)

	fields, errs = Explain("@hourly")
	require.Empty(t, errs)
	assert.Equal(t, []int{0}, fields.Minute)
	assert.Len(t, fields.Hour, 24)

	fields, errs = Explain("@every 5m")
	assert.Nil(t, fields)
	assert.Empty(t, errs)

	_, errs = Explain("@every 1500ms")
	assert.Equal(t, []FieldError{{Field: "expression", Value: "@every 1500ms", Message: "@every 1500ms: the interval must be a whole number of seconds"}}, errs)

	fields, errs = Explain("1 61 25 * * *")
	assert.Nil(t, fields)
	require.Len(t, errs, 2)
	assert.Equal(t, "minute", errs[0].Field)
	assert.Equal(t, "61", errs[0].Value)
	assert.Equal(t, "minute: 61 is out of range, valid values are 0 through 59", errs[0].Message)
	assert.Equal(t, "hour", errs[1].Field)
	assert.Equal(t, "25", errs[1].Value)

	_, errs = Explain("0 3 30 2 *")
	require.Len(t, errs, 1)
	assert.Equal(t, FieldError{Field: "dayOfMonth", Value: "30", Message: `day of the month: "30" matches no day when the month is "2"`}, errs[0])

	for _, spec := range []string{"* * *", "@fortnightly", "@every 10ms", "@every 1500ms", "CRON_TZ=Nowhere/Land 0 3 * * *", ""} {
		_, errs = Explain(spec)
		require.Len(t, errs, 1, spec)
		assert.Equal(t, "expression", errs[0].Field, spec)
	}
}

// TestExtendedDaySpecials pins the Quartz-style L / W / # forms to calendar
// dates: month ends, weekend-adjusted weekdays and nth weekdays.
func TestExtendedDaySpecials(t *testing.T) {
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	aug1 := day(2026, 8, 1) // a Saturday

	tests := []struct {
		name string
		spec string
		from time.Time
		want []time.Time
	}{
		{"last day", "0 0 L * *", aug1, []time.Time{day(2026, 8, 31), day(2026, 9, 30), day(2026, 10, 31)}},
		{"last day of february", "0 0 L 2 *", day(2027, 1, 1), []time.Time{day(2027, 2, 28), day(2028, 2, 29)}},
		{"last day offset", "0 0 L-2 * *", aug1, []time.Time{day(2026, 8, 29), day(2026, 9, 28), day(2026, 10, 29)}},
		{"last weekday", "0 0 LW * *", aug1, []time.Time{day(2026, 8, 31), day(2026, 9, 30), day(2026, 10, 30)}},
		{"last weekday backs off a sunday", "0 0 LW * *", day(2026, 12, 1), []time.Time{day(2026, 12, 31), day(2027, 1, 29), day(2027, 2, 26)}},
		{"nearest weekday", "0 0 15W * *", aug1, []time.Time{day(2026, 8, 14), day(2026, 9, 15), day(2026, 10, 15), day(2026, 11, 16)}},
		{"nearest weekday stays in the month", "0 0 1W * *", aug1, []time.Time{day(2026, 8, 3), day(2026, 9, 1), day(2026, 10, 1), day(2026, 11, 2)}},
		{"nth weekday", "0 0 * * FRI#3", aug1, []time.Time{day(2026, 8, 21), day(2026, 9, 18), day(2026, 10, 16)}},
		{"last weekday of the month", "0 0 * * 5#L", aug1, []time.Time{day(2026, 8, 28), day(2026, 9, 25), day(2026, 10, 30)}},
		{"list with a plain day", "0 0 1,L * *", aug1, []time.Time{day(2026, 8, 31), day(2026, 9, 1), day(2026, 9, 30), day(2026, 10, 1)}},
		{"behind a CRON_TZ prefix", "CRON_TZ=UTC 0 0 L * *", aug1, []time.Time{day(2026, 8, 31), day(2026, 9, 30)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched, err := NewParser().Parse(tt.spec)
			require.NoError(t, err)
			var got []time.Time
			for next := tt.from; len(got) < len(tt.want); {
				next = sched.Next(next)
				got = append(got, next.UTC())
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// Some crontabs switch a job off with a date that never comes. cron accepts the
// line, so it must not read as a broken one.
func TestNeverFires(t *testing.T) {
	for spec, want := range map[string]bool{
		"0 0 31 2 *":   true,
		"0 0 30 2 *":   true,
		"0 0 31 4,6 *": true,
		"0 0 29 2 *":   false,
		"0 0 31 2,3 *": false,
		"0 0 32 2 *":   false,
		"61 0 31 2 *":  false,
		"0 0 31 2":     false,
		"* * * * *":    false,
	} {
		assert.Equal(t, want, NeverFires(spec), spec)
	}
}

// cron users write it, and it has a key of its own here.
func TestRebootPointsToRunOnStart(t *testing.T) {
	assert.ErrorContains(t, Validate("@reboot", ""), `run_on_start = "boot"`)
}
