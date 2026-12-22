// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// RunningLimit is how many running runs the model fetches and keeps merged,
// as the web's overview.
const RunningLimit = 8

const (
	// triageMinLines is the fewest body lines a triage list (Needs attention,
	// Running now, Up next) gets: four two-line cards on a narrow panel, eight
	// one-line rows on a wide one. Rows the page leaves empty add to it.
	triageMinLines = 8
	historyLimit   = 120
	chartHeight    = 4
	// gridMinWidth is where the panels form a three-column grid: the activity
	// chart across two columns beside System, the triage lists under them.
	gridMinWidth = 110
	// triageColsMinWidth is where the stacked layout still puts the triage
	// lists in a row.
	triageColsMinWidth = 90
	// tasksChromeLines is the task list's panel around its rows: the borders,
	// the tabs, the search line and the column heads.
	tasksChromeLines = 5
)

// Data is the live task state the model keeps, read on every render.
type Data struct {
	Tasks            []model.Task
	LastRuns         map[string]model.Run
	LastEnded        map[string]model.Run
	NextRuns         map[string]time.Time
	Paused           map[string]time.Time
	Stopped          map[string]bool
	SchedulingActive bool
	StationEnabled   bool
	Loc              *time.Location
	// Unread is how many notifications the bell holds unread; Notes are the
	// loaded ones, newest first.
	Unread int
	Notes  []server.NotificationDTO
}

// TargetKind is what a focusable row opens.
type TargetKind int

const (
	TargetTask          TargetKind = iota // a task's page
	TargetRun                             // a run's log
	TargetMore                            // the task list on Filter in Sort, behind a panel's "+N more"
	TargetTab                             // a task-list filter tab
	TargetNotifications                   // the Notifications page
	TargetNote                            // a notification: its run, else the Notifications page
	targetHour                            // a chart bar: hover only, never focused
)

// Target is one focusable row (or tab) of the dashboard.
type Target struct {
	Kind   TargetKind
	Task   string
	RunID  string
	Note   string // a notification's ID
	Filter Filter
	Sort   SortKey
	Shown  int    // for TargetMore: the rows its panel lists before it
	hour   int    // a chart bar's index into the shown hours
	area   string // the panel it sits in
	y      int    // first content line
	rows   int    // lines it spans
	x0, x1 int    // column span [x0, x1)
}

func (t Target) key() string {
	return t.area + "|" + strconv.Itoa(int(t.Kind)) + "|" + t.Task + "|" + t.RunID + "|" + t.Note + "|" + strconv.Itoa(int(t.Filter))
}

// Dashboard is the Home page: the Web UI overview's panels in terminal cells.
// It keeps the runs and samples the panels need; the task state comes from
// the model on every render (Data).
type Dashboard struct {
	running  []model.Run
	total    int64
	activity *model.RunActivity
	stats    *model.SystemStats
	cpu, mem []float64

	query     string
	searching bool
	filter    Filter
	sort      SortKey
	group     string

	focused   bool   // whether the dashboard holds keyboard focus
	cursor    string // focused target's key, "" when nothing is focused
	cursorIdx int    // its index, to land nearby when the target goes away
	reveal    int    // task-list row to focus on the next render, plus one; 0 for none
	hover     string
	hoverBar  int // the chart bar under the mouse, plus one; 0 for none
	scroll    int
	height    int

	// head is the strip drawn above the panels, scrolling with them.
	head []string

	// From the last render, for keys and the mouse.
	lines            []string
	targets          []Target
	bars             []Target // the chart's bars, for the mouse
	groups           []string
	schedulingActive bool
}

// New returns an empty dashboard.
func New() *Dashboard { return &Dashboard{schedulingActive: true} }

// SetRuns folds a fetched snapshot of the running runs in, with the count of
// every run recorded.
func (d *Dashboard) SetRuns(running []model.Run, total int64) {
	d.running = MergeRuns(d.running, running, RunningLimit, IsRunning)
	d.total = total
}

// ObserveRun applies a live run event; created counts it into the total.
func (d *Dashboard) ObserveRun(run model.Run, created bool) {
	d.running = MergeRuns(d.running, []model.Run{run}, RunningLimit, IsRunning)
	if created {
		d.total++
	}
}

// Waiting reports whether an agent of the task waits for an answer.
func (d *Dashboard) Waiting(task string) bool {
	return slices.ContainsFunc(d.running, func(r model.Run) bool { return r.TaskName == task && r.WaitingSince != nil })
}

// ResetRuns forgets the running runs after events were lost (a resync), so
// the refetch that follows replaces them instead of merging into stale entries.
func (d *Dashboard) ResetRuns() { d.running = nil }

// RemoveRun drops a deleted run.
func (d *Dashboard) RemoveRun(id string) {
	d.running = slices.DeleteFunc(d.running, func(r model.Run) bool { return r.ID == id })
	d.total = max(d.total-1, 0)
}

// SetActivity replaces the activity chart's buckets.
func (d *Dashboard) SetActivity(a *model.RunActivity) { d.activity = a }

// SetStats records the daemon's system stats: its host and the latest
// figures. The sparklines grow from live samples (ApplySample).
func (d *Dashboard) SetStats(s *model.SystemStats) { d.stats = s }

// HasStats reports whether the System panel has its stats yet.
func (d *Dashboard) HasStats() bool { return d.stats != nil }

// ApplySample takes a live system sample: the latest figures and one more
// sparkline point.
func (d *Dashboard) ApplySample(s model.MetricsSample, uptime string) {
	d.addSample(s)
	if d.stats != nil {
		st := *d.stats
		st.CPUUsage, st.MemUsage, st.MemUsed, st.MemTotal = s.CPUUsage, s.MemUsage, s.MemUsed, s.MemTotal
		if uptime != "" {
			st.Uptime = uptime
		}
		d.stats = &st
	}
}

func (d *Dashboard) addSample(s model.MetricsSample) {
	d.cpu = appendCapped(d.cpu, s.CPUUsage)
	d.mem = appendCapped(d.mem, s.MemUsage)
}

// LoadHistory replaces the sparklines with historical samples, oldest first.
func (d *Dashboard) LoadHistory(samples []model.MetricsSample) {
	d.cpu, d.mem = nil, nil
	for _, s := range samples {
		d.addSample(s)
	}
}

func appendCapped(s []float64, v float64) []float64 {
	s = append(s, v)
	if len(s) > historyLimit {
		s = s[len(s)-historyLimit:]
	}
	return s
}

// --- focus and scrolling ---

// SetFocused says whether the dashboard holds keyboard focus; the cursor row
// only lights up while it does, and stays put while it doesn't.
func (d *Dashboard) SetFocused(f bool) { d.focused = f }

// Current is the focused target.
func (d *Dashboard) Current() (Target, bool) {
	i := d.index(d.cursor)
	if i < 0 {
		return Target{}, false
	}
	return d.targets[i], true
}

func (d *Dashboard) index(key string) int {
	if key == "" {
		return -1
	}
	return slices.IndexFunc(d.targets, func(t Target) bool { return t.key() == key })
}

func (d *Dashboard) focus(i int) {
	t := d.targets[i]
	d.cursor, d.cursorIdx = t.key(), i
	d.ensureVisible(t.y + t.rows - 1)
	d.ensureVisible(t.y)
}

// Select focuses t.
func (d *Dashboard) Select(t Target) {
	if i := d.index(t.key()); i >= 0 {
		d.focus(i)
	}
}

// IsCurrent reports whether t is the focused target.
func (d *Dashboard) IsCurrent(t Target) bool { return d.cursor != "" && d.cursor == t.key() }

// FocusFirst focuses the first row; false when there is none.
func (d *Dashboard) FocusFirst() bool {
	if len(d.targets) == 0 {
		return false
	}
	d.focus(0)
	return true
}

// FocusLast focuses the last row.
func (d *Dashboard) FocusLast() {
	if len(d.targets) > 0 {
		d.focus(len(d.targets) - 1)
	}
}

// Dir is an arrow key's direction.
type Dir int

const (
	DirUp Dir = iota
	DirDown
	DirLeft
	DirRight
)

// MoveDir moves the focus to the row the arrow points at on screen; false
// when nothing is that way, so the caller can hand focus on. It prefers rows
// in line with the focused one (the same column going up or down, the same
// lines going sideways), then the nearest, then the most in line: ↓ off the
// end of a panel goes to what sits under it, not into the panel beside it.
func (d *Dashboard) MoveDir(dir Dir) bool {
	i := d.index(d.cursor)
	if i < 0 {
		return d.FocusFirst()
	}
	cur := d.targets[i]
	best, bestScore := -1, [3]int{}
	for j, t := range d.targets {
		var gap, off int
		switch dir {
		case DirDown:
			gap, off = t.y-(cur.y+cur.rows), spanGap(cur.x0, cur.x1, t.x0, t.x1)
		case DirUp:
			gap, off = cur.y-(t.y+t.rows), spanGap(cur.x0, cur.x1, t.x0, t.x1)
		case DirRight:
			gap, off = t.x0-cur.x1, spanGap(cur.y, cur.y+cur.rows, t.y, t.y+t.rows)
		case DirLeft:
			gap, off = cur.x0-t.x1, spanGap(cur.y, cur.y+cur.rows, t.y, t.y+t.rows)
		}
		if gap < 0 {
			continue // not that way
		}
		score := [3]int{min(off, 1), gap, off}
		if best < 0 || slices.Compare(score[:], bestScore[:]) < 0 {
			best, bestScore = j, score
		}
	}
	if best < 0 {
		return false
	}
	d.focus(best)
	return true
}

// spanGap is how far apart the spans [a0, a1) and [b0, b1) are, 0 when they
// overlap.
func spanGap(a0, a1, b0, b1 int) int {
	return max(b0-a1+1, a0-b1+1, 0)
}

// Page moves the focus about a screen up (dir < 0) or down.
func (d *Dashboard) Page(dir int) {
	i := d.index(d.cursor)
	if i < 0 {
		d.FocusFirst()
		return
	}
	goal := d.targets[i].y + dir*max(d.height-2, 1)
	j := i
	for k, t := range d.targets {
		if (dir < 0 && t.y >= goal) || (dir > 0 && t.y <= goal) {
			j = k
			if dir < 0 {
				break
			}
		}
	}
	d.focus(j)
}

// NextPanel moves the focus to the first row of the next (dir > 0) or
// previous panel, wrapping around.
func (d *Dashboard) NextPanel(dir int) {
	n := len(d.targets)
	if n == 0 {
		return
	}
	i := d.index(d.cursor)
	if i < 0 {
		d.FocusFirst()
		return
	}
	area := d.targets[i].area
	j := i
	for range n {
		j = (j + dir + n) % n
		if d.targets[j].area != area {
			break
		}
	}
	// Going back lands on the panel's first row, not its last.
	for dir < 0 && j > 0 && d.targets[j-1].area == d.targets[j].area {
		j--
	}
	d.focus(j)
}

// TargetAt is the target under (x, y), y relative to the top of the view.
func (d *Dashboard) TargetAt(x, y int) (Target, bool) {
	y += d.scroll
	for _, t := range d.targets {
		if t.contains(x, y) {
			return t, true
		}
	}
	return Target{}, false
}

// SetHover highlights the target under (x, y), or the chart bar there; y < 0
// clears it.
func (d *Dashboard) SetHover(x, y int) {
	d.hover, d.hoverBar = "", 0
	if y < 0 {
		return
	}
	if t, ok := d.TargetAt(x, y); ok {
		d.hover = t.key()
	}
	y += d.scroll
	for _, b := range d.bars {
		if b.contains(x, y) {
			d.hoverBar = b.hour + 1
		}
	}
}

func (t Target) contains(x, y int) bool {
	return y >= t.y && y < t.y+t.rows && x >= t.x0 && x < t.x1
}

// Scroll is how many lines are scrolled off the top.
func (d *Dashboard) Scroll() int { return d.scroll }

// ScrollToTop brings the head strip into view.
func (d *Dashboard) ScrollToTop() { d.scroll = 0 }

// ScrollBy scrolls by n lines (negative is up).
func (d *Dashboard) ScrollBy(n int) {
	d.scroll = min(max(d.scroll+n, 0), d.maxScroll())
}

func (d *Dashboard) maxScroll() int { return max(len(d.lines)-d.height, 0) }

// ensureVisible scrolls so content line y shows, with the panel title above
// the first row in view.
func (d *Dashboard) ensureVisible(y int) {
	if y-1 < d.scroll {
		d.scroll = max(y-1, 0)
	}
	if d.height > 0 && y >= d.scroll+d.height {
		d.scroll = y - d.height + 1
	}
}

// --- task list controls ---

// SetFilter picks a task-list tab.
func (d *Dashboard) SetFilter(f Filter) { d.filter = f }

// ShowTasks opens the full list behind a panel's "+N more": the task list on
// tab f in order s, so it picks up where the panel stopped. The search and
// group clear, as the panel counts every task. The list's title scrolls to
// the top, and the focus lands on the first row the panel had no room for
// (shown), so the eye follows the jump to the rows it asked for.
func (d *Dashboard) ShowTasks(f Filter, s SortKey, shown int) {
	d.filter, d.sort, d.query, d.searching, d.group = f, s, "", false, ""
	if i := d.index(Target{Kind: TargetTab, Filter: f, area: "tasks"}.key()); i >= 0 {
		d.focus(i)
		d.scroll = max(d.targets[i].y-1, 0) // View clamps it to the new list
		d.reveal = shown + 1
	}
}

// CycleFilter steps to the next task-list tab.
func (d *Dashboard) CycleFilter() {
	tabs := d.tabs()
	i := slices.Index(tabs, d.filter)
	d.filter = tabs[(i+1)%len(tabs)]
}

// CycleSort steps to the next task-list order.
func (d *Dashboard) CycleSort() {
	d.sort = SortKeys[(slices.Index(SortKeys, d.sort)+1)%len(SortKeys)]
}

// CycleGroup steps the task list through All and each group.
func (d *Dashboard) CycleGroup() {
	options := append([]string{""}, d.groups...)
	d.group = options[(slices.Index(options, d.group)+1)%len(options)]
}

// Grouped reports whether the task list has groups to step through.
func (d *Dashboard) Grouped() bool { return len(d.groups) > 1 }

// Searching reports whether the task search takes typed keys.
func (d *Dashboard) Searching() bool { return d.searching }

// StartSearch focuses the task search.
func (d *Dashboard) StartSearch() { d.searching = true }

// HandleSearchKey edits the task search: esc clears it, enter keeps it, and
// backspace on an empty search closes it.
func (d *Dashboard) HandleSearchKey(msg tea.KeyPressMsg) {
	switch {
	case msg.String() == "esc" || d.query == "" && uikit.IsBackspace(msg):
		d.query, d.searching = "", false
	case msg.String() == "enter":
		d.searching = false
	default:
		d.query, _ = uikit.EditQuery(d.query, msg)
	}
}

// tabs are the task-list tabs on show: the scheduling ones only while the
// local scheduler computes next runs.
func (d *Dashboard) tabs() []Filter {
	if d.schedulingActive {
		return Filters
	}
	return slices.DeleteFunc(slices.Clone(Filters), Filter.schedulingOwned)
}

// --- rendering ---

// View renders head, then the dashboard, w cells wide, the h lines in view.
// head scrolls with the panels; its lines must already be w wide.
func (d *Dashboard) View(data Data, head string, w, h int, now time.Time) string {
	d.height = h
	d.head = nil
	if head != "" {
		d.head = strings.Split(strings.TrimSuffix(head, "\n"), "\n")
	}
	d.schedulingActive = data.SchedulingActive
	if !slices.Contains(d.tabs(), d.filter) {
		d.filter = FilterAll
	}
	if data.Loc == nil {
		data.Loc = time.Local
	}
	ov := Build(Inputs{
		Tasks: data.Tasks, LastRuns: data.LastRuns, LastEnded: data.LastEnded, Running: d.running,
		NextRuns: data.NextRuns, Paused: data.Paused, Stopped: data.Stopped,
	})
	d.groups = Groups(ov)
	if !slices.Contains(d.groups, d.group) {
		d.group = ""
	}
	d.render(data, ov, w, h, now)
	// The focused row went away (a run finished, the list was filtered):
	// focus whatever took its place.
	if d.cursor != "" && d.index(d.cursor) < 0 {
		d.cursor = ""
		if len(d.targets) > 0 {
			d.cursorIdx = min(d.cursorIdx, len(d.targets)-1)
			d.cursor = d.targets[d.cursorIdx].key()
			d.render(data, ov, w, h, now)
		}
	}
	if d.reveal > 0 {
		d.revealRow(d.reveal - 1)
		d.render(data, ov, w, h, now)
	}
	d.scroll = min(d.scroll, d.maxScroll())

	lines := d.lines[d.scroll:min(d.scroll+h, len(d.lines))]
	out := make([]string, h)
	copy(out, lines)
	for i := len(lines); i < h; i++ {
		out[i] = uikit.FillBg(w, uikit.ColorBg)
	}
	return strings.Join(out, "\n")
}

// revealRow focuses the task list's nth row, or its last when it is shorter.
func (d *Dashboard) revealRow(n int) {
	d.reveal = 0
	last := -1
	for i, t := range d.targets {
		if t.area == "tasks" && t.Kind == TargetTask {
			last = i
			if n--; n < 0 {
				break
			}
		}
	}
	if last >= 0 {
		d.focus(last)
	}
}

// render lays the page out w cells wide for a screen h lines tall.
func (d *Dashboard) render(data Data, ov []TaskOverview, w, h int, now time.Time) {
	top := d.renderTop(data, ov, w)
	out := d.withTriage(top, data, ov, w, triageMinLines, now)
	// Fill the screen before scrolling: rows the page would leave empty go to
	// the triage lists, split between them when they stack. The task list
	// counts at its unfiltered height, so a tab, a search or a group never
	// resizes the panels above it.
	if spare := h - len(out.lines) - (tasksChromeLines + max(len(ov), 1)); spare > 0 {
		if w < triageColsMinWidth {
			spare /= len(d.triage(data, ov, 0, now))
		}
		out = d.withTriage(top, data, ov, w, triageMinLines+spare, now)
	}
	out.below(boxRow([]panelFunc{d.tasksPanel(data, ov, now)}, []int{w}))
	d.lines, d.targets, d.bars = out.lines, out.targets, out.bars
}

// triage is the row of lists under the chart, each budget body lines at most.
func (d *Dashboard) triage(data Data, ov []TaskOverview, budget int, now time.Time) []panelFunc {
	panels := []panelFunc{d.attentionPanel(ov, data, budget, now), d.runningPanel(data, budget, now)}
	if data.SchedulingActive {
		panels = append(panels, d.upNextPanel(ov, budget, now))
	}
	return panels
}

// renderTop renders the head strip, the activity chart and System.
func (d *Dashboard) renderTop(data Data, ov []TaskOverview, w int) block {
	out := block{lines: slices.Clone(d.head)}
	if w >= gridMinWidth {
		// One three-column grid: the chart across two columns beside System,
		// the triage lists in a row under them.
		side := splitWidths(w, 3)[2]
		out.below(boxRow([]panelFunc{d.heroPanel(data, ov), d.systemPanel()}, []int{w - side - 1, side}))
		return out
	}
	out.below(boxRow([]panelFunc{d.heroPanel(data, ov)}, []int{w}))
	out.below(boxRow([]panelFunc{d.systemPanel()}, []int{w}))
	return out
}

// withTriage is top with the triage lists under it.
func (d *Dashboard) withTriage(top block, data Data, ov []TaskOverview, w, budget int, now time.Time) block {
	out := block{lines: slices.Clone(top.lines), targets: slices.Clone(top.targets), bars: slices.Clone(top.bars)}
	triage := d.triage(data, ov, budget, now)
	if w >= triageColsMinWidth {
		out.below(boxRow(triage, splitWidths(w, len(triage))))
		return out
	}
	for _, p := range triage {
		out.below(boxRow([]panelFunc{p}, []int{w}))
	}
	return out
}

// splitWidths splits total cells into n columns one cell apart.
func splitWidths(total, n int) []int {
	base := (total - (n - 1)) / n
	out := make([]int, n)
	for i := range out {
		out[i] = base
	}
	out[0] += total - (n - 1) - base*n
	return out
}

// block is rendered lines, the targets on them, and the chart's bars (hover
// zones that never take the focus).
type block struct {
	lines   []string
	targets []Target
	bars    []Target
}

func (b *block) below(o block) {
	b.targets = append(b.targets, shift(o.targets, 0, len(b.lines))...)
	b.bars = append(b.bars, shift(o.bars, 0, len(b.lines))...)
	b.lines = append(b.lines, o.lines...)
}

// shift moves targets dx cells right and dy lines down.
func shift(ts []Target, dx, dy int) []Target {
	out := make([]Target, len(ts))
	for i, t := range ts {
		t.x0, t.x1, t.y = t.x0+dx, t.x1+dx, t.y+dy
		out[i] = t
	}
	return out
}

// panel is a boxed card: a title (and an aside on the right) in its top
// border, then body lines inner cells wide.
type panel struct {
	title, aside string
	asideColor   color.Color
	body         block
}

// panelFunc renders a panel for an inner width.
type panelFunc func(inner int) panel

// boxRow boxes panels side by side at widths, padded to one height so the
// row shares a top and a bottom.
func boxRow(fns []panelFunc, widths []int) block {
	panels := make([]panel, len(fns))
	height := 0
	for i, fn := range fns {
		panels[i] = fn(widths[i] - 4)
		height = max(height, len(panels[i].body.lines))
	}
	var out block
	out.lines = make([]string, height+2)
	x := 0
	for i, p := range panels {
		boxed := p.box(widths[i], height)
		for j, ln := range boxed.lines {
			if i > 0 {
				out.lines[j] += uikit.FillBg(1, uikit.ColorBg)
			}
			out.lines[j] += ln
		}
		out.targets = append(out.targets, shift(boxed.targets, x, 0)...)
		out.bars = append(out.bars, shift(boxed.bars, x, 0)...)
		x += widths[i] + 1
	}
	return out
}

func (p panel) box(w, height int) block {
	bg := uikit.ColorBg
	border := uikit.OnBg(bg, uikit.ColorButtonRaised)
	inner := max(w-4, 0)
	title := " " + p.title + " "
	aside := ""
	if p.aside != "" {
		aside = " " + p.aside + " "
	}
	if uikit.VisibleWidth(title)+uikit.VisibleWidth(aside) > w-4 {
		aside = ""
	}
	title = ansi.Truncate(title, max(w-4, 0), "…")
	fill := max(w-4-uikit.VisibleWidth(title)-uikit.VisibleWidth(aside), 0)
	top := border.Render("┌─") +
		uikit.OnBg(bg, uikit.ColorTextBright).Bold(true).Render(title) +
		border.Render(strings.Repeat("─", fill)) +
		uikit.OnBg(bg, p.asideColor).Render(aside) +
		border.Render("─┐")

	out := block{lines: make([]string, 0, height+2)}
	out.lines = append(out.lines, uikit.PadLine(top, w, bg))
	edge := border.Render("│")
	pad := uikit.FillBg(1, bg)
	for i := range height {
		ln := ""
		if i < len(p.body.lines) {
			ln = uikit.TruncateToWidth(p.body.lines[i], inner)
		}
		out.lines = append(out.lines, edge+pad+uikit.PadLine(ln, inner, bg)+pad+edge)
	}
	out.lines = append(out.lines, border.Render("└"+strings.Repeat("─", max(w-2, 0))+"┘"))
	for _, t := range p.body.targets {
		t.x1 = min(t.x1, inner)
		out.targets = append(out.targets, shift([]Target{t}, 2, 1)...)
	}
	out.bars = shift(p.body.bars, 2, 1)
	return out
}

// seg is a run of text in one colour.
type seg struct {
	text string
	fg   color.Color
	bold bool
}

func muted(s string) seg { return seg{text: s, fg: uikit.ColorTextMuted} }
func link(s string) seg  { return seg{text: s, fg: uikit.ColorPrimary} }
func plain(s string) seg { return seg{text: s, fg: uikit.ColorText} }

// line lays left and right out across w cells on bg, cutting the left side
// short (with an ellipsis) when they don't both fit.
func line(bg color.Color, w int, left, right []seg) string {
	rw := segsWidth(right)
	if rw > w {
		right, rw = nil, 0
	}
	room := w - rw
	if rw > 0 {
		room-- // keep a cell between the sides
	}
	var b strings.Builder
	lw := 0
	for _, s := range left {
		text := s.text
		if sw := uikit.VisibleWidth(text); lw+sw > room {
			text = ansi.Truncate(text, max(room-lw, 0), "…")
		}
		b.WriteString(uikit.OnBg(bg, s.fg).Bold(s.bold).Render(text))
		lw += uikit.VisibleWidth(text)
		if lw >= room {
			break
		}
	}
	b.WriteString(uikit.FillBg(w-lw-rw, bg))
	for _, s := range right {
		b.WriteString(uikit.OnBg(bg, s.fg).Bold(s.bold).Render(s.text))
	}
	return b.String()
}

// row adds a focusable full-width line to body.
func (d *Dashboard) row(body *block, t Target, inner int, left, right []seg) {
	t.y, t.rows, t.x0, t.x1 = len(body.lines), 1, 0, inner
	body.lines = append(body.lines, line(d.rowBg(t), inner, left, right))
	body.targets = append(body.targets, t)
}

// card is a row that wraps its right side onto a second, indented line when
// both sides don't fit, so a narrow panel still shows the whole name.
func (d *Dashboard) card(body *block, t Target, inner int, left, right []seg) {
	if segsWidth(left)+1+segsWidth(right) <= inner {
		d.row(body, t, inner, left, right)
		return
	}
	t.y, t.rows, t.x0, t.x1 = len(body.lines), 2, 0, inner
	bg := d.rowBg(t)
	body.lines = append(body.lines, line(bg, inner, left, nil), line(bg, inner, append([]seg{muted("  ")}, right...), nil))
	body.targets = append(body.targets, t)
}

func segsWidth(ss []seg) int {
	w := 0
	for _, s := range ss {
		w += uikit.VisibleWidth(s.text)
	}
	return w
}

func (d *Dashboard) rowBg(t Target) color.Color {
	switch k := t.key(); {
	case d.focused && k == d.cursor:
		return uikit.ColorSidebarActive
	case k == d.hover:
		return uikit.ColorBgRaised
	}
	return uikit.ColorBg
}

func text(body *block, inner int, left, right []seg) {
	body.lines = append(body.lines, line(uikit.ColorBg, inner, left, right))
}

// --- panels ---

func (d *Dashboard) heroPanel(data Data, ov []TaskOverview) panelFunc {
	return func(inner int) panel {
		var body block
		hours := Hours(d.activity)
		shown, barW := ChartHours(inner, ActivityHours)
		hours = hours[max(len(hours)-shown, 0):]
		sum := Sum(hours)

		if data.StationEnabled {
			text(&body, inner, []seg{muted("Managed by RunWisp Station · scheduling handled in the station.")}, nil)
		}
		text(&body, inner, []seg{
			{text: "■ ", fg: colorSucceeded}, plain(CompactCount(sum.Succeeded)), muted(" succeeded  "),
			{text: "■ ", fg: colorFailed}, plain(CompactCount(sum.Failed)), muted(" failed  "),
			{text: "■ ", fg: colorOther}, plain(CompactCount(sum.Other)), muted(" other"),
		}, nil)
		hovered := d.hoverBar - 1
		if hovered >= len(hours) {
			hovered = -1
		}
		switch {
		case d.activity == nil:
			text(&body, inner, []seg{muted("Loading activity…")}, nil)
		case sum.Total() == 0:
			text(&body, inner, []seg{muted(fmt.Sprintf("No runs in the last %d hours", shown))}, nil)
		default:
			chart, left := renderChart(hours, inner, barW, chartHeight, hovered, data.Loc)
			for i := range hours {
				x := left + i*(barW+1)
				body.bars = append(body.bars, Target{Kind: targetHour, hour: i, area: "chart", y: len(body.lines), rows: len(chart), x0: x, x1: x + barW + 1})
			}
			body.lines = append(body.lines, chart...)
		}

		healthy, attention := Health(ov)
		facts := []seg{plain(fmt.Sprintf("%d/%d", healthy, len(ov))), muted(" tasks healthy")}
		if attention > 0 {
			facts = append(facts, muted(" · "), seg{text: fmt.Sprintf("%d need attention", attention), fg: uikit.ColorError})
		}
		if pct, ok := sum.SuccessPercent(); ok {
			facts = append(facts, muted(" · "), plain(strconv.Itoa(pct)+"%"), muted(" succeeded"))
		}
		facts = append(facts, muted(" · "), plain(CompactCount(d.total)), muted(" all time"))
		if hovered >= 0 { // the footer tells the hovered bar's hour instead
			facts = hourDetail(hours[hovered], data.Loc)
		}
		text(&body, inner, facts, nil)
		return panel{title: fmt.Sprintf("Last %d hours", shown), aside: CompactCount(sum.Total()) + " runs", asideColor: uikit.ColorTextMuted, body: body}
	}
}

func (d *Dashboard) systemPanel() panelFunc {
	return func(inner int) panel {
		var body block
		s := d.stats
		if s == nil {
			text(&body, inner, []seg{muted("Loading metrics…")}, nil)
			return panel{title: "System", body: body}
		}
		// The daemon's platform and host, from its stats: the TUI may be
		// attached from another machine.
		platform := s.OS + "/" + s.Arch
		if s.Host != "" {
			text(&body, inner, []seg{plain(s.Host)}, []seg{muted(platform)})
		} else {
			text(&body, inner, []seg{muted(platform)}, nil)
		}
		var up []seg
		if s.Uptime != "" {
			up = []seg{muted("up " + s.Uptime)}
		}
		text(&body, inner, up, []seg{muted(fmt.Sprintf("%d cores", s.CPUCores))})
		text(&body, inner, nil, nil)
		spark := func(history []float64, fg color.Color) {
			body.lines = append(body.lines, uikit.OnBg(uikit.ColorBgRaised, fg).Render(uikit.Sparkline(history, inner)))
		}
		text(&body, inner, []seg{muted("CPU")}, []seg{{text: uikit.FormatCPU(s.CPUUsage), fg: uikit.ColorTextBright, bold: true}})
		spark(d.cpu, uikit.ColorRunning)
		text(&body, inner, []seg{muted("Memory")}, []seg{
			muted(config.FormatByteSize(int64(s.MemUsed)) + " / " + config.FormatByteSize(int64(s.MemTotal)) + "  "),
			{text: fmt.Sprintf("%.0f%%", s.MemUsage), fg: uikit.ColorTextBright, bold: true},
		})
		spark(d.mem, uikit.ColorSecondary)
		aside, asideColor := "Steady", uikit.ColorSuccess
		if s.CPUUsage >= 85 || s.MemUsage >= 85 {
			aside, asideColor = "High load", uikit.ColorWarning
		}
		return panel{title: "System", aside: aside, asideColor: asideColor, body: body}
	}
}

// list adds n items to body while they fit budget lines (an item is a row or
// a card, so one or two lines). When some don't fit, the last line is a
// "+N more ↓" row that opens the rest in the task list below (more).
func (d *Dashboard) list(body *block, inner, n, budget int, more Target, add func(i int)) {
	shown := 0
	for ; shown < n; shown++ {
		lines, targets := len(body.lines), len(body.targets)
		add(shown)
		limit := budget
		if shown < n-1 {
			limit-- // keep a line for "+N more"
		}
		if len(body.lines) > limit {
			body.lines, body.targets = body.lines[:lines], body.targets[:targets]
			break
		}
	}
	if rest := n - shown; rest > 0 {
		more.Shown = shown
		d.row(body, more, inner, []seg{link(fmt.Sprintf("+%d more ↓", rest))}, nil)
	}
}

// attentionPanel lists the tasks that wait for an answer or fail, then fills the rows left with the
// unread notifications about anything else, so the bell's count reads here
// too.
func (d *Dashboard) attentionPanel(ov []TaskOverview, data Data, budget int, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		all := Select(ov, "", FilterAttention, SortPriority)
		more := Target{Kind: TargetMore, Filter: FilterAttention, Sort: SortPriority, area: "attention"}
		d.list(&body, inner, len(all), budget, more, func(i int) {
			o := all[i]
			var right []seg
			target := Target{Kind: TargetTask, Task: o.Task.Name, area: "attention"}
			mark := uikit.MarkFailed
			if run := o.Attention; run != nil {
				if run.WaitingSince != nil {
					// Straight to where it can be answered.
					target.Kind, target.RunID = TargetRun, run.ID
					mark = uikit.MarkWaiting
				}
				if run.ExitCode > 0 {
					right = append(right, muted(fmt.Sprintf("exit %d · ", run.ExitCode)))
				} else {
					status := run.DisplayStatus()
					right = append(right, seg{text: uikit.StatusLabel(status) + " · ", fg: uikit.StatusColor(status)})
				}
				right = append(right, muted(uikit.RelativeTime(startTime(*run), now)))
			}
			d.card(&body, target, inner,
				[]seg{{text: mark.Glyph + " ", fg: mark.Color}, plain(o.Task.Name)}, right)
		})
		switch {
		case len(all) > 0:
		case data.Unread > 0:
			text(&body, inner, []seg{{text: "✓ ", fg: uikit.ColorSuccess}, muted("Nothing failing now")}, nil)
		default:
			text(&body, inner, []seg{{text: "✓ ", fg: uikit.ColorSuccess}, muted("All clear")}, nil)
		}
		d.notes(&body, inner, data, all, budget, now)
		return panel{title: "Needs attention", aside: countAside(len(all)), asideColor: countColor(len(all), uikit.ColorError), body: body}
	}
}

// notes adds the unread notifications to Needs attention while they fit
// budget, under a heading, skipping those about a task listed above. The bell
// keeps a failure until it's read, even once its task recovered, so without
// them the panel would contradict its badge. The rest are a "+N more" that
// opens the Notifications page.
func (d *Dashboard) notes(body *block, inner int, data Data, failing []TaskOverview, budget int, now time.Time) {
	rows := budget - len(body.lines) - 2 // under the blank line and the heading
	if data.Unread == 0 || rows < 1 {
		return
	}
	var notes []server.NotificationDTO
	for _, n := range data.Notes {
		if !slices.ContainsFunc(failing, func(o TaskOverview) bool { return o.Task.Name == n.TaskName }) {
			notes = append(notes, n)
		}
	}
	shown := min(len(notes), rows)
	if data.Unread > shown && shown == rows {
		shown-- // keep a line for "+N more"
	}
	text(body, inner, nil, nil) // a blank line under what's failing, or "Nothing failing now"
	if shown == 0 {             // none to list here: just the way to them
		d.row(body, Target{Kind: TargetNotifications, area: "attention"}, inner,
			[]seg{link(textutil.Count(data.Unread, "unread notification", "unread notifications") + " →")}, nil)
		return
	}
	text(body, inner, []seg{muted("Unread notifications")}, nil)
	for _, n := range notes[:shown] {
		d.row(body, Target{Kind: TargetNote, Task: n.TaskName, RunID: n.RunID, Note: n.ID, area: "attention"}, inner,
			[]seg{{text: "● ", fg: uikit.SeverityColor(n.Severity)}, plain(uikit.NotificationTitle(n))},
			[]seg{muted(uikit.RelativeTime(n.LastOccurredAt, now))})
	}
	if rest := data.Unread - shown; rest > 0 {
		d.row(body, Target{Kind: TargetNotifications, area: "attention"}, inner, []seg{link(fmt.Sprintf("+%d more →", rest))}, nil)
	}
}

func (d *Dashboard) runningPanel(data Data, budget int, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		runs := SortRunsByStartDesc(d.running)
		more := Target{Kind: TargetMore, Filter: FilterRunning, Sort: SortLastActivity, area: "running"}
		d.list(&body, inner, len(runs), budget, more, func(i int) {
			run := runs[i]
			duration := "starting"
			if run.StartedAt != nil {
				duration = uikit.FormatElapsed(now.Sub(*run.StartedAt))
			}
			d.card(&body, Target{Kind: TargetRun, Task: run.TaskName, RunID: run.ID, area: "running"}, inner,
				[]seg{{text: uikit.MarkRunning.Glyph + " ", fg: uikit.MarkRunning.Color}, plain(d.runLabel(data, run))},
				[]seg{muted(strings.TrimSuffix(duration+" · "+string(run.TriggeredBy), " · "))})
		})
		if len(runs) == 0 {
			text(&body, inner, []seg{muted("Nothing is running")}, nil)
		}
		return panel{title: "Running now", aside: countAside(len(runs)), asideColor: countColor(len(runs), uikit.ColorRunning), body: body}
	}
}

func (d *Dashboard) upNextPanel(ov []TaskOverview, budget int, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		all := Select(ov, "", FilterScheduled, SortNextRun)
		more := Target{Kind: TargetMore, Filter: FilterScheduled, Sort: SortNextRun, area: "upnext"}
		d.list(&body, inner, len(all), budget, more, func(i int) {
			d.card(&body, Target{Kind: TargetTask, Task: all[i].Task.Name, area: "upnext"}, inner,
				[]seg{plain(all[i].Task.Name)}, []seg{muted(untilLabel(*all[i].NextRun, now))})
		})
		if len(all) == 0 {
			text(&body, inner, []seg{muted("Nothing scheduled")}, nil)
		}
		return panel{title: "Up next", aside: countAside(len(all)), asideColor: uikit.ColorTextMuted, body: body}
	}
}

func (d *Dashboard) tasksPanel(data Data, ov []TaskOverview, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		inGroup := InGroup(ov, d.group)
		counts := Count(inGroup)
		rows := Select(inGroup, d.query, d.filter, d.sort)

		d.taskTabs(&body, counts)
		search, controls := d.taskControls()
		text(&body, inner, search, controls)

		cols := taskColumns(inner, longestName(ov))
		text(&body, inner, []seg{muted(cols.cells("  NAME", "SCHEDULE", "LAST RUN", "NEXT RUN"))}, nil)
		for _, o := range rows {
			d.taskRow(&body, o, cols, inner, now)
		}
		if len(rows) == 0 {
			text(&body, inner, []seg{muted("No tasks match")}, nil)
		}
		return panel{title: "Tasks", aside: fmt.Sprintf("%d of %d", len(rows), len(ov)), asideColor: uikit.ColorTextMuted, body: body}
	}
}

// taskTabs writes the filter tabs on one line, each its own target.
func (d *Dashboard) taskTabs(body *block, counts Counts) {
	var tabs strings.Builder
	x := 0
	for _, f := range d.tabs() {
		label := fmt.Sprintf(" %s %d ", f, counts[f])
		t := Target{Kind: TargetTab, Filter: f, area: "tasks", y: len(body.lines), rows: 1, x0: x, x1: x + len(label)}
		fg := uikit.ColorTextMuted
		if f == d.filter {
			fg = uikit.ColorPrimary
		}
		tabs.WriteString(uikit.OnBg(d.rowBg(t), fg).Bold(f == d.filter).Render(label))
		tabs.WriteString(uikit.FillBg(1, uikit.ColorBg))
		body.targets = append(body.targets, t)
		x += len(label) + 1
	}
	body.lines = append(body.lines, tabs.String())
}

// taskControls are the search field (left) and the sort and group pickers
// (right) above the task list.
func (d *Dashboard) taskControls() (search, controls []seg) {
	search = []seg{{text: "/", fg: uikit.ColorText}, muted(" search")}
	if d.query != "" || d.searching {
		search = []seg{{text: "/ ", fg: uikit.ColorText}, {text: d.query, fg: uikit.ColorTextBright}}
		if d.searching {
			search = append(search, seg{text: "▏", fg: uikit.ColorPrimary})
		}
	}
	controls = []seg{{text: "o", fg: uikit.ColorText}, muted(" " + d.sort.String())}
	if d.Grouped() {
		group := d.group
		if group == "" {
			group = "all groups"
		}
		controls = append(controls, muted("  "), seg{text: "t", fg: uikit.ColorText}, muted(" "+group))
	}
	return search, controls
}

// taskCols are the task list's column widths; schedule is 0 when narrow.
type taskCols struct{ name, schedule, last, next int }

// taskColumns fits the columns in inner cells. NAME is as wide as the longest
// name (plus the mark and a gap), so on a wide terminal the other columns stay
// next to the names instead of drifting to the far edge.
func taskColumns(inner, longest int) taskCols {
	c := taskCols{last: 14, next: 13}
	switch {
	case inner >= 90: // room for "service · 1 instance"
		c.schedule = 22
	case inner >= 70:
		c.schedule = 18
	}
	c.name = max(min(inner-c.schedule-c.last-c.next, max(longest+4, len("  NAME")+2)), 8)
	return c
}

// longestName is the widest task name, in cells.
func longestName(ov []TaskOverview) int {
	w := 0
	for _, o := range ov {
		w = max(w, uikit.VisibleWidth(o.Task.Name))
	}
	return w
}

func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w-1, "…")
	return s + strings.Repeat(" ", w-uikit.VisibleWidth(s))
}

func (c taskCols) cells(name, schedule, last, next string) string {
	return fit(name, c.name) + fit(schedule, c.schedule) + fit(last, c.last) + next
}

func (d *Dashboard) taskRow(body *block, o TaskOverview, c taskCols, inner int, now time.Time) {
	mark, glyph := stateMark(o.State)
	last, lastColor := "no runs yet", uikit.ColorTextMuted
	if run := o.LastRun; run != nil {
		last = uikit.RelativeTime(startTime(*run), now)
		if run.IsFailure {
			lastColor = uikit.ColorError
		}
	}
	d.row(body, Target{Kind: TargetTask, Task: o.Task.Name, area: "tasks"}, inner, []seg{
		{text: glyph + " ", fg: mark},
		plain(fit(o.Task.Name, c.name-2)),
		muted(fit(uikit.ScheduleLabel(o.Task), c.schedule)),
		{text: fit(last, c.last), fg: lastColor},
		muted(nextRunLabel(o, now)),
	}, nil)
}

// stateMark is the glyph a task-list row leads with: the sidebar's marks for
// the states that have one, a quiet dot otherwise.
func stateMark(s State) (color.Color, string) {
	switch s {
	case StateRunning:
		return uikit.MarkRunning.Color, uikit.MarkRunning.Glyph
	case StateAttention:
		return uikit.MarkFailed.Color, uikit.MarkFailed.Glyph
	case StateStopped:
		return uikit.MarkStopped.Color, uikit.MarkStopped.Glyph
	case StatePaused:
		return uikit.MarkPaused.Color, uikit.MarkPaused.Glyph
	}
	return uikit.ColorTextMuted, "·"
}

func nextRunLabel(o TaskOverview, now time.Time) string {
	switch {
	case o.Task.Kind.IsService() && o.Stopped:
		return "stopped"
	case o.Task.Kind.IsService():
		return "always on"
	case o.Paused:
		return "paused"
	case o.NextRun != nil:
		return untilLabel(*o.NextRun, now)
	case o.APIOnly:
		return "manual only"
	}
	return "not scheduled"
}

// untilLabel reads a future time as "in 5m"; a time already due reads "now".
func untilLabel(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case d < time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("in %ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("in %dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("in %dh", int(d.Hours()))
	}
	return fmt.Sprintf("in %dd", int(d.Hours()/24))
}

// runLabel is a run's task name, with "#N" for one instance of several.
func (d *Dashboard) runLabel(data Data, run model.Run) string {
	count := 1
	for _, t := range data.Tasks {
		if t.Name == run.TaskName {
			count = t.Instances
			break
		}
	}
	return model.InstanceLabel(run.TaskName, run.InstanceIndex, count)
}

func countAside(n int) string { return strconv.Itoa(n) }

func countColor(n int, c color.Color) color.Color {
	if n == 0 {
		return uikit.ColorTextMuted
	}
	return c
}
