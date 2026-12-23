// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import "strings"

// Each column grows from its floor to its cap. Past the caps, Home gives the
// surplus to TASK; a list scoped to one task leads with the start time instead and
// widens its gaps. When a scoped list is too narrow, TRIGGER drops first, then
// OUTPUT, RAM and CPU. Home shows those three only when every column fits at its
// cap.
const (
	// Floors fit the header and common values. Below them a column is dropped, or
	// truncates if it always shows.
	taskColMin     = 14
	startedColMin  = 8
	durationColMin = 8
	triggerColMin  = 7
	usageColMin    = 7 // CPU "12m 30s", RAM "1023 MB"
	outputColMin   = 7 // "3 lines"

	// statusColW fits the longest uikit.StatusLabel ("needs input", 11) after its
	// glyph (" ! ").
	statusColW = 14

	// Caps: longest renderable value + 2 cells of padding.
	//   STARTED  "Jan _2 15:04  11mo ago" (22) → 24
	//   DURATION "9999h59m"       (≈8) → 10
	//   TRIGGER  "service"/"startup" (7) → 9
	//   CPU, RAM "12m 30s"/"1023 MB" (7) → 9
	//   OUTPUT   "1.2K lines"    (10) → 12
	//   time     as STARTED, plus " #12" for a multi-instance service
	startedColCap   = 24
	durationColCap  = 10
	triggerColCap   = 9
	usageColCap     = 9
	outputColCap    = 12
	timeColW        = 24
	instanceSuffixW = 4

	// maxColGap keeps a wide pane from scattering the table of a scoped list.
	maxColGap = 4

	// taskColIdeal is a target, not a ceiling: TASK takes the surplus past the caps.
	taskColIdeal = 28
)

// colWidths is in on-screen order. A zero width means the column is hidden.
type colWidths struct {
	// scoped marks a list of one task's runs, where the first column is the start time
	// because the task name would only repeat.
	scoped   bool
	first    int
	status   int
	started  int
	duration int
	cpu      int
	mem      int
	output   int
	trigger  int
	// gap is the space between columns beyond the one separating space.
	gap int
}

func (c colWidths) sep() string { return strings.Repeat(" ", 1+c.gap) }

func (c colWidths) trailing() []int {
	return []int{c.started, c.duration, c.cpu, c.mem, c.output, c.trigger}
}

// rowWidth includes the 2-cell indent and the space between columns.
func (c colWidths) rowWidth() int {
	w := 2 + c.first + 1 + c.gap + c.status
	for _, col := range c.trailing() {
		if col > 0 {
			w += 1 + c.gap + col
		}
	}
	return w
}

// gutter is the 2-space indent plus one space between each pair of n columns.
func gutter(n int) int { return 2 + n - 1 }

// computeColWidths never overflows contentW. timeW is the width of a scoped list's
// start-time column, 0 on Home.
func computeColWidths(contentW, timeW int) colWidths {
	if timeW > 0 {
		w := fitColumns(contentW,
			[]int{timeW, statusColW, durationColMin, usageColMin, usageColMin, outputColMin, triggerColMin},
			[]int{timeW, statusColW, durationColCap, usageColCap, usageColCap, outputColCap, triggerColCap})
		// The surplus widens every gap alike, up to maxColGap. The rest pads the last
		// column, so a highlighted row still spans the pane.
		cw := colWidths{
			scoped: true, first: timeW, status: w[1],
			duration: w[2], cpu: at(w, 3), mem: at(w, 4), output: at(w, 5), trigger: at(w, 6),
		}
		if extra := w[0] - timeW; extra > 0 {
			cw.gap = min(extra/(len(w)-1), maxColGap)
			last := []*int{&cw.duration, &cw.cpu, &cw.mem, &cw.output, &cw.trigger}[len(w)-3]
			*last += extra - cw.gap*(len(w)-1)
		}
		return cw
	}
	// All columns at their caps take 124 cells, plus the scrollbar, within
	// uikit.MaxContentWidth.
	wide := colWidths{first: taskColIdeal, status: statusColW, started: startedColCap, duration: durationColCap,
		cpu: usageColCap, mem: usageColCap, output: outputColCap, trigger: triggerColCap}
	if spare := contentW - wide.rowWidth(); spare >= 0 {
		wide.first += spare
		return wide
	}
	w := fitColumns(contentW,
		[]int{taskColMin, statusColW, startedColMin, durationColMin, triggerColMin},
		[]int{taskColIdeal, statusColW, startedColCap, durationColCap, triggerColCap})
	return colWidths{first: w[0], status: w[1], started: w[2], duration: at(w, 3), trigger: at(w, 4)}
}

// fitColumns drops trailing columns, never the first three, until the floors fit.
func fitColumns(contentW int, floors, ideals []int) []int {
	n := len(floors)
	for n > 3 && contentW-gutter(n) < sum(floors[:n]) {
		n--
	}
	return distribute(contentW-gutter(n), floors[:n], ideals[:n])
}

func at(w []int, i int) int {
	if i < len(w) {
		return w[i]
	}
	return 0
}

// distribute grows each column from its floor toward its ideal. Column 0 takes any
// surplus.
func distribute(avail int, floors, ideals []int) []int {
	sumFloor := sum(floors)
	// Too cramped even for the floors: shrink so the row never outgrows the pane.
	if avail <= sumFloor {
		return shrinkToFit(avail, floors)
	}

	growCap := 0
	for i := range ideals {
		growCap += ideals[i] - floors[i]
	}

	w := append([]int(nil), floors...)
	rem := avail - sumFloor

	if rem >= growCap {
		copy(w, ideals)
		w[0] += rem - growCap
		return w
	}

	// Grow each column in proportion to its headroom; rounding slack lands on the
	// first.
	distributed := 0
	for i := range w {
		grow := (ideals[i] - floors[i]) * rem / growCap
		w[i] += grow
		distributed += grow
	}
	w[0] += rem - distributed
	return w
}

// shrinkToFit gives each column at least one cell and never exceeds avail.
func shrinkToFit(avail int, floors []int) []int {
	total := sum(floors)
	w := make([]int, len(floors))
	used := 0
	for i := range floors {
		w[i] = max(floors[i]*avail/total, 1)
		used += w[i]
	}
	for used > avail {
		widest := 0
		for i := range w {
			if w[i] > w[widest] {
				widest = i
			}
		}
		if w[widest] <= 1 {
			break
		}
		w[widest]--
		used--
	}
	return w
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}
