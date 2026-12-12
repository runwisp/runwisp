// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"image/color"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// ActivityHours is how many hours the chart covers: the last 24, as the Web
// UI's. A fixed day keeps the title and the totals under it the same at any
// terminal width.
const ActivityHours = 24

// chartScaleW keeps room after the last bar for the scale labels, any
// CompactCount.
const chartScaleW = 5

// ChartHours is how many hours, and how wide each bar, fit a chart width
// cells wide: all available hours, each bar as wide as the plot allows with a
// one-cell gap after it. Only a plot too narrow for one-cell bars shows
// fewer, the latest. The pitch is even, so a few cells may be left over to the
// right of the labels.
func ChartHours(width, available int) (hours, barW int) {
	plot := max(width-chartScaleW, 0)
	pitch := (plot + 1) / max(available, 1)
	if pitch < 2 {
		return min((plot+1)/2, available), 1
	}
	return available, pitch - 1
}

// ActivityWindowStart is the start of the ActivityHours-long window of whole
// hours that ends with the current one, so the bars line up with the clock.
func ActivityWindowStart(now time.Time) time.Time {
	return now.Truncate(time.Hour).Add(-(ActivityHours - 1) * time.Hour)
}

// Counts of one outcome mix: a day's or one hour's.
type Outcomes struct {
	Succeeded, Failed, Other int64
}

// Total is every run counted.
func (o Outcomes) Total() int64 { return o.Succeeded + o.Failed + o.Other }

// SuccessPercent is the share of finished runs that succeeded, rounded down
// so 99.6% never reads 100%; ok is false when none finished. Skipped, missed
// and still-running runs don't count.
func (o Outcomes) SuccessPercent() (int, bool) {
	finished := o.Succeeded + o.Failed
	if finished == 0 {
		return 0, false
	}
	return int(100 * o.Succeeded / finished), true
}

// Hour is one bar of the chart.
type Hour struct {
	Start time.Time
	Outcomes
}

// Hours turns an activity response into one entry per hour.
func Hours(a *model.RunActivity) []Hour {
	if a == nil {
		return nil
	}
	out := make([]Hour, len(a.Buckets))
	for i, b := range a.Buckets {
		out[i] = Hour{
			Start:    a.Since.Add(time.Duration(i) * time.Hour),
			Outcomes: Outcomes{Succeeded: b.Succeeded, Failed: b.Failed, Other: b.Other},
		}
	}
	return out
}

// Sum adds up the hours.
func Sum(hours []Hour) Outcomes {
	var s Outcomes
	for _, h := range hours {
		s.Succeeded += h.Succeeded
		s.Failed += h.Failed
		s.Other += h.Other
	}
	return s
}

// NiceCeil is the chart's top gridline: the smallest 1, 2 or 5 × 10ⁿ at or
// above peak.
func NiceCeil(peak int64) int64 {
	if peak <= 1 {
		return 1
	}
	mag := int64(math.Pow(10, math.Floor(math.Log10(float64(peak)))))
	for _, m := range []int64{1, 2, 5, 10} {
		if m*mag >= peak {
			return m * mag
		}
	}
	return 10 * mag
}

// CompactCount shortens a count so a figure never grows wide: 55653 →
// "55.6k", 123456 → "123k", 1430092 → "1.4m". Truncated, never rounded up.
func CompactCount(n int64) string {
	for _, u := range []struct {
		limit  int64
		suffix string
	}{{1e9, "b"}, {1e6, "m"}, {1e3, "k"}} {
		if n < u.limit {
			continue
		}
		scaled := float64(n) / float64(u.limit)
		if scaled >= 100 {
			return strconv.FormatInt(int64(scaled), 10) + u.suffix
		}
		return strconv.FormatFloat(math.Floor(scaled*10)/10, 'f', -1, 64) + u.suffix
	}
	return strconv.FormatInt(n, 10)
}

// Health splits tasks into healthy (running included), needing attention, and
// paused or stopped, as the web's health ring.
func Health(tasks []TaskOverview) (healthy, attention int) {
	for _, t := range tasks {
		switch t.State {
		case StateAttention:
			attention++
		case StatePaused, StateStopped:
		default:
			healthy++
		}
	}
	return healthy, attention
}

// Chart colours: successes calm teal, failures the one red thing.
var (
	colorSucceeded color.Color = uikit.ColorPrimaryDim
	colorFailed    color.Color = uikit.ColorError
	colorOther     color.Color = uikit.ColorButtonRaisedHover
)

// eighths are the partial blocks, index = filled eighths of the cell.
var eighths = []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}

// segment is one outcome's slice of a bar, in eighths of a cell from the
// baseline.
type segment struct {
	lo, hi int
	color  color.Color
}

// barSegments stacks an hour's outcomes into eighths of a height-cell bar,
// failures on the baseline. Every non-empty outcome gets at least one eighth,
// so a single failure in a busy hour still shows.
func barSegments(h Outcomes, scaleTop int64, height int) []segment {
	total := h.Total()
	if total == 0 {
		return nil
	}
	full := height * 8
	barH := max(int(math.Ceil(float64(total)/float64(scaleTop)*float64(full))), 1)
	parts := []struct {
		n int64
		c color.Color
	}{{h.Failed, colorFailed}, {h.Succeeded, colorSucceeded}, {h.Other, colorOther}}
	var segs []segment
	lo := 0
	for i, p := range parts {
		if p.n == 0 {
			continue
		}
		size := max(int(math.Round(float64(p.n)/float64(total)*float64(barH))), 1)
		if i == len(parts)-1 || lo+size > barH {
			size = max(barH-lo, 1)
		}
		segs = append(segs, segment{lo, lo + size, p.c})
		lo += size
	}
	// The last segment absorbs rounding so the bar ends exactly at barH (or a
	// little above when every outcome needed its minimum eighth).
	segs[len(segs)-1].hi = max(segs[len(segs)-1].hi, barH)
	return segs
}

// barCell renders cell row (0 = bottom) of a bar: the lower segment as the
// foreground block, whatever sits above it inside the cell as background.
func barCell(segs []segment, row int, bg color.Color) string {
	base := row * 8
	for i, s := range segs {
		if s.lo > base || s.hi <= base {
			continue
		}
		k := min(s.hi-base, 8)
		above := bg
		if k < 8 && i+1 < len(segs) {
			above = segs[i+1].color
		}
		return uikit.OnBg(above, s.color).Render(eighths[k])
	}
	return uikit.OnBg(bg, bg).Render(" ")
}

// renderChart draws the hours as height rows of stacked bars barW cells wide
// with one-cell gaps, the scale labelled on the right, then a row of hour
// marks. ChartHours picks how many hours fit width.
func renderChart(hours []Hour, width, barW, height int, loc *time.Location) []string {
	bg := uikit.ColorBg
	muted := uikit.OnBg(bg, uikit.ColorTextMuted)
	var peak int64
	for _, h := range hours {
		peak = max(peak, h.Total())
	}
	scaleTop := NiceCeil(peak)
	plotW := max(width-chartScaleW, 0)
	pitch := barW + 1
	colX := func(i int) int { return i * pitch }
	chartW := max(colX(len(hours))-1, 0)

	lines := make([]string, 0, height+1)
	for r := height - 1; r >= 0; r-- {
		var b strings.Builder
		for i, h := range hours {
			if i > 0 {
				b.WriteString(uikit.FillBg(1, bg))
			}
			b.WriteString(strings.Repeat(barCell(barSegments(h.Outcomes, scaleTop, height), r, bg), barW))
		}
		label := ""
		switch r {
		case height - 1:
			label = CompactCount(scaleTop)
		case 0:
			label = "0"
		}
		line := b.String() + muted.Render(" "+label)
		lines = append(lines, uikit.PadLine(line, width, bg))
	}

	// Hour marks every six hours at the start of their column, none close
	// enough to "now" to run into it.
	marks := []rune(strings.Repeat(" ", plotW))
	now := []rune("now")
	const markW = len("15:04")
	for i, h := range hours {
		// By cell, not by hour: with 1-cell bars a mark three hours back
		// still reaches "now". One space must stay between them.
		if colX(i)+markW >= chartW-len(now) || h.Start.In(loc).Hour()%6 != 0 {
			continue
		}
		copy(marks[colX(i):], []rune(h.Start.In(loc).Format("15:04")))
	}
	if chartW >= len(now) {
		copy(marks[chartW-len(now):], now)
	}
	lines = append(lines, uikit.PadLine(muted.Render(string(marks)), width, bg))
	return lines
}
