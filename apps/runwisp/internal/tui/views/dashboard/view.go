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
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// The run lists the model fetches and keeps merged, as the web's overview.
const (
	RecentLimit  = 16
	RunningLimit = 8
)

const (
	attentionLimit      = 4
	runningLimit        = 4
	upNextLimit         = 4
	recentActivityLimit = 6
	historyLimit        = 120
	chartHeight         = 4
	// gridMinWidth is where the panels go side by side, the web's xl grid:
	// the activity card beside System, the triage lists beside Recent
	// activity. sideWidth is that right column.
	gridMinWidth = 110
	sideWidth    = 38
	// triageColsMinWidth is where the stacked layout still puts the triage
	// lists in a row.
	triageColsMinWidth = 90
)

// Data is the live task state the model keeps, read on every render.
type Data struct {
	Tasks            []model.Task
	LastRuns         map[string]model.Run
	NextRuns         map[string]time.Time
	Paused           map[string]time.Time
	Stopped          map[string]bool
	SchedulingActive bool
	StationEnabled   bool
	Loc              *time.Location
}

// TargetKind is what a focusable row opens.
type TargetKind int

const (
	TargetTask    TargetKind = iota // a task's page
	TargetRun                       // a run's log
	TargetAllRuns                   // the Runs page
	TargetTab                       // a task-list filter tab
)

// Target is one focusable row (or tab) of the dashboard.
type Target struct {
	Kind   TargetKind
	Task   string
	RunID  string
	Filter Filter
	area   string // the panel it sits in
	y      int    // first content line
	rows   int    // lines it spans
	x0, x1 int    // column span [x0, x1)
}

func (t Target) key() string {
	return t.area + "|" + strconv.Itoa(int(t.Kind)) + "|" + t.Task + "|" + t.RunID + "|" + strconv.Itoa(int(t.Filter))
}

// Dashboard is the Home page: the Web UI overview's panels in terminal cells.
// It keeps the runs and samples the panels need; the task state comes from
// the model on every render (Data).
type Dashboard struct {
	recent, running []model.Run
	total           int64
	activity        *model.RunActivity
	stats           *model.SystemStats
	cpu, mem        []float64

	query     string
	searching bool
	filter    Filter
	sort      SortKey
	group     string

	focused   bool   // whether the dashboard holds keyboard focus
	cursor    string // focused target's key, "" when nothing is focused
	cursorIdx int    // its index, to land nearby when the target goes away
	hover     string
	scroll    int
	height    int

	// head is the strip drawn above the panels, scrolling with them.
	head []string

	// From the last render, for keys and the mouse.
	lines            []string
	targets          []Target
	groups           []string
	schedulingActive bool
}

// New returns an empty dashboard.
func New() *Dashboard { return &Dashboard{schedulingActive: true} }

// SetRuns folds a fetched snapshot of recent and running runs in.
func (d *Dashboard) SetRuns(recent, running []model.Run, total int64) {
	d.recent = MergeRuns(d.recent, recent, RecentLimit, nil)
	d.running = MergeRuns(d.running, running, RunningLimit, IsRunning)
	d.total = total
}

// ObserveRun applies a live run event; created counts it into the total.
func (d *Dashboard) ObserveRun(run model.Run, created bool) {
	d.recent = MergeRuns(d.recent, []model.Run{run}, RecentLimit, nil)
	d.running = MergeRuns(d.running, []model.Run{run}, RunningLimit, IsRunning)
	if created {
		d.total++
	}
}

// ResetRuns forgets the run lists after events were lost (a resync), so the
// refetch that follows replaces them instead of merging into stale entries.
func (d *Dashboard) ResetRuns() { d.recent, d.running = nil, nil }

// RemoveRun drops a deleted run.
func (d *Dashboard) RemoveRun(id string) {
	drop := func(r model.Run) bool { return r.ID == id }
	d.recent = slices.DeleteFunc(d.recent, drop)
	d.running = slices.DeleteFunc(d.running, drop)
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

// Move steps the focus by delta rows, clamped; false when it can't move
// (already at that end), so the caller can hand focus on.
func (d *Dashboard) Move(delta int) bool {
	i := d.index(d.cursor)
	if i < 0 {
		return d.FocusFirst()
	}
	j := min(max(i+delta, 0), len(d.targets)-1)
	if j == i {
		return false
	}
	d.focus(j)
	return true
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
		if y >= t.y && y < t.y+t.rows && x >= t.x0 && x < t.x1 {
			return t, true
		}
	}
	return Target{}, false
}

// SetHover highlights the target under (x, y); y < 0 clears it.
func (d *Dashboard) SetHover(x, y int) {
	d.hover = ""
	if t, ok := d.TargetAt(x, y); ok && y >= 0 {
		d.hover = t.key()
	}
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

// HandleSearchKey edits the task search: esc clears it, enter keeps it.
func (d *Dashboard) HandleSearchKey(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "esc":
		d.query, d.searching = "", false
	case "enter":
		d.searching = false
	case "backspace":
		if r := []rune(d.query); len(r) > 0 {
			d.query = string(r[:len(r)-1])
		}
	default:
		if msg.Text != "" {
			d.query += msg.Text
		}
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
		Tasks: data.Tasks, LastRuns: data.LastRuns, Running: d.running,
		NextRuns: data.NextRuns, Paused: data.Paused, Stopped: data.Stopped,
	})
	d.groups = Groups(ov)
	if !slices.Contains(d.groups, d.group) {
		d.group = ""
	}
	d.render(data, ov, w, now)
	// The focused row went away (a run finished, the list was filtered):
	// focus whatever took its place.
	if d.cursor != "" && d.index(d.cursor) < 0 {
		d.cursor = ""
		if len(d.targets) > 0 {
			d.cursorIdx = min(d.cursorIdx, len(d.targets)-1)
			d.cursor = d.targets[d.cursorIdx].key()
			d.render(data, ov, w, now)
		}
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

func (d *Dashboard) render(data Data, ov []TaskOverview, w int, now time.Time) {
	out := block{lines: slices.Clone(d.head)}
	triage := []panelFunc{d.attentionPanel(ov, now), d.runningPanel(data, now)}
	if data.SchedulingActive {
		triage = append(triage, d.upNextPanel(ov, now))
	}
	if w >= gridMinWidth {
		main := w - sideWidth - 1
		out.below(boxRow([]panelFunc{d.heroPanel(data, ov, now), d.systemPanel()}, []int{main, sideWidth}))
		widths := append(splitWidths(main, len(triage)), sideWidth)
		out.below(boxRow(append(triage, d.recentPanel(data, now)), widths))
	} else {
		out.below(boxRow([]panelFunc{d.heroPanel(data, ov, now)}, []int{w}))
		out.below(boxRow([]panelFunc{d.systemPanel()}, []int{w}))
		if w >= triageColsMinWidth {
			out.below(boxRow(triage, splitWidths(w, len(triage))))
		} else {
			for _, p := range triage {
				out.below(boxRow([]panelFunc{p}, []int{w}))
			}
		}
		out.below(boxRow([]panelFunc{d.recentPanel(data, now)}, []int{w}))
	}
	out.below(boxRow([]panelFunc{d.tasksPanel(data, ov, now)}, []int{w}))
	d.lines, d.targets = out.lines, out.targets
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

// block is rendered lines and the targets on them.
type block struct {
	lines   []string
	targets []Target
}

func (b *block) below(o block) {
	for _, t := range o.targets {
		t.y += len(b.lines)
		b.targets = append(b.targets, t)
	}
	b.lines = append(b.lines, o.lines...)
}

// panel is a boxed card: a title (and an aside on the right) in its top
// border, then body lines inner cells wide.
type panel struct {
	title, aside string
	asideColor   color.Color
	body         block
	// refill, when set, renders the panel again to fill rows body lines, for a
	// row whose other panels are taller.
	refill func(rows int) panel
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
	for i, p := range panels {
		if p.refill != nil && len(p.body.lines) < height {
			panels[i] = p.refill(height)
		}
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
		for _, t := range boxed.targets {
			t.x0 += x
			t.x1 += x
			out.targets = append(out.targets, t)
		}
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
	if ansi.StringWidth(title)+ansi.StringWidth(aside) > w-4 {
		aside = ""
	}
	title = ansi.Truncate(title, max(w-4, 0), "…")
	fill := max(w-4-ansi.StringWidth(title)-ansi.StringWidth(aside), 0)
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
		t.y++
		t.x0, t.x1 = t.x0+2, min(t.x1, inner)+2
		out.targets = append(out.targets, t)
	}
	return out
}

// seg is a run of text in one colour.
type seg struct {
	text string
	fg   color.Color
	bold bool
}

func muted(s string) seg { return seg{text: s, fg: uikit.ColorTextMuted} }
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
		if sw := ansi.StringWidth(text); lw+sw > room {
			text = ansi.Truncate(text, max(room-lw, 0), "…")
		}
		b.WriteString(uikit.OnBg(bg, s.fg).Bold(s.bold).Render(text))
		lw += ansi.StringWidth(text)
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
		w += ansi.StringWidth(s.text)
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

func (d *Dashboard) heroPanel(data Data, ov []TaskOverview, now time.Time) panelFunc {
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
		switch {
		case d.activity == nil:
			text(&body, inner, []seg{muted("Loading activity…")}, nil)
		case sum.Total() == 0:
			text(&body, inner, []seg{muted(fmt.Sprintf("No runs in the last %d hours", shown))}, nil)
		default:
			body.lines = append(body.lines, renderChart(hours, inner, barW, chartHeight, data.Loc)...)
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
		text(&body, inner, []seg{muted("CPU")}, []seg{{text: fmt.Sprintf("%.0f%%", s.CPUUsage), fg: uikit.ColorTextBright, bold: true}})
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

func (d *Dashboard) attentionPanel(ov []TaskOverview, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		all := Select(ov, "", FilterAttention, SortPriority)
		for _, o := range all[:min(len(all), attentionLimit)] {
			var right []seg
			if run := o.LastRun; run != nil {
				if run.ExitCode > 0 {
					right = append(right, muted(fmt.Sprintf("exit %d · ", run.ExitCode)))
				} else {
					status := run.DisplayStatus()
					right = append(right, seg{text: uikit.StatusLabel(status) + " · ", fg: uikit.StatusColor(status)})
				}
				right = append(right, muted(uikit.RelativeTime(startTime(*run), now)))
			}
			d.card(&body, Target{Kind: TargetTask, Task: o.Task.Name, area: "attention"}, inner,
				[]seg{{text: uikit.MarkFailed.Glyph + " ", fg: uikit.MarkFailed.Color}, plain(o.Task.Name)}, right)
		}
		if more := len(all) - attentionLimit; more > 0 {
			text(&body, inner, []seg{muted(fmt.Sprintf("+%d more", more))}, nil)
		}
		if len(all) == 0 {
			text(&body, inner, []seg{{text: "✓ ", fg: uikit.ColorSuccess}, muted("All clear")}, nil)
		}
		return panel{title: "Needs attention", aside: countAside(len(all)), asideColor: countColor(len(all), uikit.ColorError), body: body}
	}
}

func (d *Dashboard) runningPanel(data Data, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		runs := SortRunsByStartDesc(d.running)
		for _, run := range runs[:min(len(runs), runningLimit)] {
			duration := "starting"
			if run.StartedAt != nil {
				duration = uikit.FormatElapsed(now.Sub(*run.StartedAt))
			}
			d.card(&body, Target{Kind: TargetRun, Task: run.TaskName, RunID: run.ID, area: "running"}, inner,
				[]seg{{text: uikit.MarkRunning.Glyph + " ", fg: uikit.MarkRunning.Color}, plain(d.runLabel(data, run))},
				[]seg{muted(strings.TrimSuffix(duration+" · "+string(run.TriggeredBy), " · "))})
		}
		if len(runs) == 0 {
			text(&body, inner, []seg{muted("Nothing is running")}, nil)
		}
		return panel{title: "Running now", aside: countAside(len(runs)), asideColor: countColor(len(runs), uikit.ColorRunning), body: body}
	}
}

func (d *Dashboard) upNextPanel(ov []TaskOverview, now time.Time) panelFunc {
	return func(inner int) panel {
		var body block
		all := Select(ov, "", FilterScheduled, SortNextRun)
		for _, o := range all[:min(len(all), upNextLimit)] {
			d.card(&body, Target{Kind: TargetTask, Task: o.Task.Name, area: "upnext"}, inner,
				[]seg{plain(o.Task.Name)}, []seg{muted(untilLabel(*o.NextRun, now))})
		}
		if more := len(all) - upNextLimit; more > 0 {
			text(&body, inner, []seg{muted(fmt.Sprintf("+%d more", more))}, nil)
		}
		if len(all) == 0 {
			text(&body, inner, []seg{muted("Nothing scheduled")}, nil)
		}
		return panel{title: "Up next", aside: countAside(len(all)), asideColor: uikit.ColorTextMuted, body: body}
	}
}

// recentPanel lists the latest ended runs, recentActivityLimit of them or as
// many as fit when its row is taller, with "View all runs" on the last line.
func (d *Dashboard) recentPanel(data Data, now time.Time) panelFunc {
	return func(inner int) panel {
		ended := SortRunsByStartDesc(slices.DeleteFunc(slices.Clone(d.recent), func(r model.Run) bool {
			return r.Status != model.PhaseEnded
		}))
		build := func(rows int) panel { return d.recentBody(data, ended, inner, rows, now) }
		p := build(0)
		p.refill = build
		return p
	}
}

// recentBody renders Recent activity at its own height (rows 0) or filling
// rows body lines.
func (d *Dashboard) recentBody(data Data, ended []model.Run, inner, rows int, now time.Time) panel {
	var body block
	limit := recentActivityLimit
	if rows > 0 {
		limit = len(ended)
	}
	for _, run := range ended[:min(len(ended), limit)] {
		n, nt := len(body.lines), len(body.targets)
		when := startTime(run)
		if run.EndedAt != nil {
			when = *run.EndedAt
		}
		d.card(&body, Target{Kind: TargetRun, Task: run.TaskName, RunID: run.ID, area: "recent"}, inner,
			[]seg{{text: statusGlyph(run) + " ", fg: uikit.StatusColor(run.DisplayStatus())}, plain(d.runLabel(data, run))},
			[]seg{muted(uikit.RelativeTime(when, now))})
		if rows > 0 && len(body.lines) >= rows { // the last line is the link's
			body.lines, body.targets = body.lines[:n], body.targets[:nt]
			break
		}
	}
	if len(ended) == 0 {
		text(&body, inner, []seg{muted("No recent activity")}, nil)
	}
	for len(body.lines) < rows-1 {
		text(&body, inner, nil, nil)
	}
	d.row(&body, Target{Kind: TargetAllRuns, area: "recent"}, inner,
		[]seg{{text: "View all runs →", fg: uikit.ColorPrimary}}, []seg{muted(CompactCount(d.total) + " total")})
	return panel{title: "Recent activity", body: body}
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

		cols := taskColumns(inner)
		text(&body, inner, []seg{muted(cols.cells("  NAME", "SCHEDULE", "LAST RUN", "NEXT RUN"))}, nil)
		for _, o := range rows {
			d.taskRow(&body, o, cols, inner, data, now)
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

func taskColumns(inner int) taskCols {
	c := taskCols{last: 14, next: 13}
	switch {
	case inner >= 90: // room for "service · 1 instance"
		c.schedule = 22
	case inner >= 70:
		c.schedule = 18
	}
	c.name = max(inner-c.schedule-c.last-c.next, 8)
	return c
}

func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w-1, "…")
	return s + strings.Repeat(" ", w-ansi.StringWidth(s))
}

func (c taskCols) cells(name, schedule, last, next string) string {
	return fit(name, c.name) + fit(schedule, c.schedule) + fit(last, c.last) + next
}

func (d *Dashboard) taskRow(body *block, o TaskOverview, c taskCols, inner int, data Data, now time.Time) {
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
		muted(fit(uikit.ScheduleLabel(&o.Task), c.schedule)),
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

func statusGlyph(run model.Run) string {
	switch {
	case run.IsFailure:
		return "✗"
	case run.EndReason != nil && *run.EndReason == model.ReasonSuccess:
		return "✓"
	}
	return "■"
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
