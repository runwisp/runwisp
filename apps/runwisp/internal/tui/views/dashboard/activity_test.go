// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The fetched window ends with the current hour.
func TestActivityWindowStart(t *testing.T) {
	got := ActivityWindowStart(time.Date(2026, 12, 4, 14, 37, 12, 0, time.UTC))
	assert.Equal(t, time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC), got)
}

func TestHours(t *testing.T) {
	since := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	hours := Hours(&model.RunActivity{Since: since, Buckets: []model.RunActivityBucket{
		{Succeeded: 2, Failed: 1}, {Other: 3},
	}})
	assert.Equal(t, since.Add(time.Hour), hours[1].Start)
	assert.Equal(t, int64(3), hours[0].Total())
	assert.Equal(t, Outcomes{Succeeded: 2, Failed: 1, Other: 3}, Sum(hours))
	assert.Nil(t, Hours(nil))
}

func TestSuccessPercent(t *testing.T) {
	p, ok := Outcomes{Succeeded: 199, Failed: 1, Other: 50}.SuccessPercent()
	assert.True(t, ok)
	assert.Equal(t, 99, p, "rounds down, ignores other runs")
	_, ok = Outcomes{Other: 4}.SuccessPercent()
	assert.False(t, ok)
}

func TestHealth(t *testing.T) {
	var tasks []TaskOverview
	for _, s := range []State{StateIdle, StateScheduled, StateRunning, StateAttention, StatePaused, StateStopped} {
		tasks = append(tasks, TaskOverview{State: s})
	}
	healthy, attention := Health(tasks)
	assert.Equal(t, 3, healthy)
	assert.Equal(t, 1, attention)
}

func TestNiceCeil(t *testing.T) {
	var got []int64
	for _, p := range []int64{0, 1, 3, 7, 10, 11, 23, 113, 500} {
		got = append(got, NiceCeil(p))
	}
	assert.Equal(t, []int64{1, 1, 5, 10, 10, 20, 50, 200, 500}, got)
}

func TestCompactCount(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 55653: "55.6k", 123456: "123k", 1430092: "1.4m", 1999: "1.9k"} {
		assert.Equal(t, want, CompactCount(n), "%d", n)
	}
}

func TestBarSegments_SmallFailureStillShows(t *testing.T) {
	segs := barSegments(Outcomes{Succeeded: 500, Failed: 1}, 501, 4)
	assert.Equal(t, colorFailed, segs[0].color)
	assert.Equal(t, 0, segs[0].lo)
	assert.Positive(t, segs[0].hi, "one failure in a busy hour keeps an eighth")
	assert.Equal(t, 32, segs[len(segs)-1].hi, "a peak hour fills the chart")
	assert.Nil(t, barSegments(Outcomes{}, 5, 4))
}

// The chart shows as many hours as fit, each bar the same width with a
// one-cell gap, so the spacing stays even at any width. Squeezing a fixed 24
// hours into the width made the gaps, or the band before the labels, uneven.
func TestChartHours(t *testing.T) {
	for _, tc := range []struct{ width, hours, barW int }{
		{30, 13, 1},  // too narrow for 2-cell bars
		{76, 24, 2},  // 71 plot cells: 24 bars of 2 + 23 gaps
		{100, 32, 2}, // a wider panel shows more history
		{200, 36, 2}, // capped at what was fetched
	} {
		hours, barW := ChartHours(tc.width, ActivityHours)
		assert.Equal(t, tc.hours, hours, "width %d", tc.width)
		assert.Equal(t, tc.barW, barW, "width %d", tc.width)
	}
}

func TestRenderChartEvenSpacing(t *testing.T) {
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	all := make([]Hour, ActivityHours)
	for i := range all {
		all[i] = Hour{Start: start.Add(time.Duration(i) * time.Hour), Outcomes: Outcomes{Succeeded: 5}}
	}
	for _, width := range []int{40, 60, 77, 90, 101} {
		n, barW := ChartHours(width, len(all))
		lines := renderChart(all[len(all)-n:], width, barW, 4, time.UTC)
		base := strings.TrimSuffix(strings.TrimRight(ansi.Strip(lines[len(lines)-2]), " "), " 0")
		assert.Equal(t, strings.TrimSuffix(strings.Repeat(strings.Repeat("█", barW)+" ", n), " "), base, "width %d", width)
		assert.LessOrEqual(t, width-chartScaleW-ansi.StringWidth(base), barW, "width %d: leftover before the labels", width)
	}
}

// No hour mark runs into "now", whatever the bar width.
func TestRenderChartMarksClearNow(t *testing.T) {
	for _, width := range []int{20, 26, 30, 35, 39, 60, 77} {
		for offset := range 6 {
			start := time.Date(2026, 12, 4, offset, 0, 0, 0, time.UTC)
			all := make([]Hour, ActivityHours)
			for i := range all {
				all[i] = Hour{Start: start.Add(time.Duration(i) * time.Hour)}
			}
			n, barW := ChartHours(width, len(all))
			lines := renderChart(all[len(all)-n:], width, barW, 2, time.UTC)
			marks := strings.TrimRight(ansi.Strip(lines[len(lines)-1]), " ")
			assert.True(t, strings.HasSuffix(marks, " now") || marks == "now", "width %d offset %d: %q", width, offset, marks)
		}
	}
}

func TestResetRuns(t *testing.T) {
	var d Dashboard
	d.SetRuns(nil, []model.Run{{ID: "r1", Status: model.PhaseRunning}}, 1)
	d.ResetRuns()
	d.SetRuns(nil, nil, 0)
	assert.Empty(t, d.running, "a resync snapshot without the run drops it")
}
