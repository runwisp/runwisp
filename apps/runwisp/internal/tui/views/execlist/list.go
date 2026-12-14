// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import (
	"cmp"
	"fmt"
	"image/color"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	// Lines above data rows: column header only.
	dataRowOffset = 1
	// Footer line showing the viewing range.
	footerLines = 1
	// Checkbox glyphs for the multi-select column. Each is one cell wide, so it
	// fits the row's existing 2-cell indent without shifting any column.
	checkboxChecked = "▣"
	checkboxEmpty   = "▢"
)

// ExecList displays a scrollable list of recent executions backed by an
// ExecWindow virtual data source.
type ExecList struct {
	window     *ExecWindow
	cursor     int // selected index in the virtual list (0 = newest)
	Scroll     int // first visible virtual row index
	width      int
	height     int
	focused    bool
	hoveredRow int // -1 = no hover
	// instanceCount resolves a task's currently configured instance count so
	// multi-instance services render a 1-based #N suffix. nil ⇒ no suffix.
	instanceCount func(taskName string) int
	// liveUsage and liveLines are each running run's live CPU and memory use
	// and the lines it has printed so far, by run ID, from the latest system
	// sample.
	liveUsage map[string]model.ResourceUsage
	liveLines map[string]int64
	// selected holds the run IDs explicitly toggled with space. selectAll
	// overrides it: when set, the selection is "every run matching the active
	// filter", rendered all-checked and acted on with a MatchAll selector. The
	// two are mutually exclusive — toggling a row drops selectAll.
	selected  map[string]struct{}
	selectAll bool
}

func NewExecList(w *ExecWindow) ExecList {
	return ExecList{window: w, hoveredRow: -1, selected: make(map[string]struct{})}
}

// SetInstanceCountLookup wires the task-instance-count resolver used to decide
// whether a row's task name gets a #N instance suffix.
func (e *ExecList) SetInstanceCountLookup(fn func(taskName string) int) {
	e.instanceCount = fn
}

// SetLive replaces the running runs' live CPU and memory use and printed
// line counts, keyed by run ID, shown in their CPU, RAM and OUTPUT cells.
func (e *ExecList) SetLive(usage map[string]model.ResourceUsage, lines map[string]int64) {
	e.liveUsage, e.liveLines = usage, lines
}

// SetSize updates the available dimensions.
func (e *ExecList) SetSize(w, h int) {
	e.width = w
	e.height = h
	e.ensureVisible()
}

// SetFocused marks whether this panel has keyboard focus.
func (e *ExecList) SetFocused(focused bool) {
	e.focused = focused
	if focused && e.cursor < 0 && e.TotalCount() > 0 {
		e.cursor = 0
	}
}

// SetFilter constrains the list to a specific task name via the window. The
// multi-select is dropped: switching task context changes the row population, so
// a carried-over selection would be meaningless (and confusingly invisible).
func (e *ExecList) SetFilter(taskName string) {
	e.window.SetFilter(taskName)
	e.cursor = 0
	e.Scroll = 0
	e.ClearSelection()
}

func (e *ExecList) Cursor() int {
	return e.cursor
}

func (e *ExecList) SelectedRun() *model.Run {
	item := e.window.Item(e.cursor)
	if item != nil {
		return &item.Run
	}
	return nil
}

// ToggleSelectCursor flips the multi-select state of the run under the cursor.
// It drops select-all first, so the selection becomes an explicit set seeded
// with this row. A no-op when the cursor row isn't loaded.
func (e *ExecList) ToggleSelectCursor() {
	run := e.SelectedRun()
	if run == nil {
		return
	}
	e.selectAll = false
	if _, ok := e.selected[run.ID]; ok {
		delete(e.selected, run.ID)
	} else {
		e.selected[run.ID] = struct{}{}
	}
}

// ExtendSelection is shift+↑/↓: it ticks the run under the cursor, moves the
// cursor by delta, and ticks the run it lands on. Add-only, so holding shift
// and walking the list marks every row passed. Like ToggleSelectCursor it drops
// select-all into an explicit set. A no-op when the cursor row isn't loaded.
func (e *ExecList) ExtendSelection(delta int) {
	run := e.SelectedRun()
	if run == nil {
		return
	}
	if e.selectAll {
		e.selectAll = false
		e.selected = make(map[string]struct{})
	}
	e.selected[run.ID] = struct{}{}
	e.cursor = min(max(e.cursor+delta, 0), e.TotalCount()-1)
	if run := e.SelectedRun(); run != nil {
		e.selected[run.ID] = struct{}{}
	}
	e.ensureVisible()
}

// SelectAllMatching marks every run matching the active filter as selected. The
// explicit set is cleared since select-all subsumes it.
func (e *ExecList) SelectAllMatching() {
	e.selectAll = true
	e.selected = make(map[string]struct{})
}

// ClearSelection drops the entire selection (both modes).
func (e *ExecList) ClearSelection() {
	e.selectAll = false
	e.selected = make(map[string]struct{})
}

// SelectionActive reports whether anything is selected.
func (e *ExecList) SelectionActive() bool {
	return e.selectAll || len(e.selected) > 0
}

// SelectionCount returns how many runs are selected: the full matching total
// under select-all, otherwise the size of the explicit set.
func (e *ExecList) SelectionCount() int {
	if e.selectAll {
		return e.TotalCount()
	}
	return len(e.selected)
}

// isRowSelected reports whether the given run ID renders as checked.
func (e *ExecList) isRowSelected(runID string) bool {
	if e.selectAll {
		return true
	}
	_, ok := e.selected[runID]
	return ok
}

// SelectionSelector builds the RunSelector for the current selection and reports
// whether it targets anything. Select-all becomes a MatchAll selector carrying
// the list's active filter (so it respects an outcome filter); an explicit
// selection becomes a sorted IDs selector (sorted for deterministic requests).
func (e *ExecList) SelectionSelector() (model.RunSelector, bool) {
	if e.selectAll {
		return model.RunSelector{MatchAll: true, Filter: e.window.CurrentFilter()}, true
	}
	if len(e.selected) == 0 {
		return model.RunSelector{}, false
	}
	ids := slices.Sorted(maps.Keys(e.selected))
	return model.RunSelector{IDs: ids}, true
}

func (e *ExecList) Update(msg tea.Msg) tea.Cmd {
	if !e.focused {
		return nil
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	// The filter key works regardless of the current row count so the user can
	// recover from a filter that matched nothing. Cycling it clears the window;
	// the caller refetches via NeedsFetch.
	if keyMsg.String() == "f" {
		e.window.CycleStatusFilter()
		e.cursor, e.Scroll = 0, 0
		// Rows under the old filter may no longer be visible; a bulk action on a
		// carried-over selection would hit runs the operator can't see.
		e.ClearSelection()
		return nil
	}
	// Reordering keeps the same runs, so the selection stays.
	if keyMsg.String() == "o" {
		e.window.CycleSort()
		e.cursor, e.Scroll = 0, 0
		return nil
	}
	n := e.TotalCount()
	if n == 0 {
		return nil
	}
	switch keyMsg.String() {
	case "up", "k":
		if e.cursor > 0 {
			e.cursor--
		}
	case "down", "j":
		if e.cursor < n-1 {
			e.cursor++
		}
	case "pgup":
		e.cursor -= e.ViewportHeight()
		e.cursor = max(e.cursor, 0)
	case "pgdown":
		e.cursor += e.ViewportHeight()
		if e.cursor >= n {
			e.cursor = n - 1
		}
	case "home":
		e.cursor = 0
	case "end":
		e.cursor = n - 1
	default:
		return nil
	}
	e.ensureVisible()
	return nil
}

func (e *ExecList) SetHovered(row int) {
	e.hoveredRow = row
}

// SetHoveredFromLocalY computes hover from a Y position relative to the exec list top.
func (e *ExecList) SetHoveredFromLocalY(localY int) {
	n := e.TotalCount()
	if n == 0 {
		e.hoveredRow = -1
		return
	}
	visIdx := localY - e.headerOffset()
	vpH := e.ViewportHeight()
	if visIdx < 0 || visIdx >= vpH {
		e.hoveredRow = -1
		return
	}
	rowIdx := e.Scroll + visIdx
	if rowIdx < 0 || rowIdx >= n {
		e.hoveredRow = -1
		return
	}
	e.hoveredRow = rowIdx
}

// HandleClick selects a row based on localY (relative to the ExecList top).
func (e *ExecList) HandleClick(localY int) bool {
	n := e.TotalCount()
	if n == 0 {
		return false
	}
	visIdx := localY - e.headerOffset()
	vpH := e.ViewportHeight()
	if visIdx < 0 || visIdx >= vpH {
		return false
	}
	rowIdx := e.Scroll + visIdx
	if rowIdx < 0 || rowIdx >= n {
		return false
	}
	e.cursor = rowIdx
	return true
}

type scrollbarState struct {
	show                 bool
	thumbStart, thumbEnd int
}

// scrollbarRender bundles the scrollbar's computed state with the pre-styled
// glyphs used to draw it. The three values are always consumed together by the
// row renderer, so they ride as one parameter.
type scrollbarRender struct {
	state scrollbarState
	track string
	thumb string
}

func (e *ExecList) computeScrollbar(vpH, n int) scrollbarState {
	if n <= vpH || vpH <= 0 {
		return scrollbarState{}
	}
	maxScroll := max(n-vpH+1, 1)
	thumbSize := max(vpH*vpH/n, 1)
	thumbStart := max(e.Scroll*(vpH-thumbSize)/maxScroll, 0)
	thumbEnd := min(thumbStart+thumbSize, vpH)
	return scrollbarState{show: true, thumbStart: thumbStart, thumbEnd: thumbEnd}
}

// rowPrefix returns the 2-cell leading indent for a data row. With no selection
// it is the plain indent; while selecting it carries the checkbox glyph plus a
// space — still exactly 2 cells, so no column shifts when selection turns on.
func (e *ExecList) rowPrefix(runID string) string {
	if !e.SelectionActive() {
		return "  "
	}
	if e.isRowSelected(runID) {
		return checkboxChecked + " "
	}
	return checkboxEmpty + " "
}

// rowBaselines are what the list judges a run's vitals against: its task's
// usual duration, CPU and RAM, and its usual output band. nil when unknown.
type rowBaselines struct {
	duration *time.Duration
	usage    *uikit.RunUsage
	output   *uikit.OutputBand
}

func (e *ExecList) buildRowText(item *uikit.ExecListItem, rowIdx int, cw colWidths, baselines map[string]rowBaselines) string {
	bg, fg, bold := uikit.ColorBg, uikit.ColorText, false
	isCursor := e.focused && rowIdx == e.cursor
	isHovered := rowIdx == e.hoveredRow && !isCursor
	if isCursor {
		bg = uikit.ColorPrimaryDim
		fg = uikit.ColorTextBright
		bold = true
	} else if isHovered {
		bg = uikit.ColorBgRaised
	}
	rowStyle := uikit.OnBg(bg, fg).Bold(bold)
	if item == nil {
		return rowStyle.Render("  " + padCell("loading…", cw.rowWidth()-2))
	}
	usual := baselines[item.Run.TaskName]
	cpu, mem := usageCells(&item.Run, e.liveUsage, usual.usage, isCursor)
	started := e.stamp(item.Run, rowIdx, isCursor)
	var first string
	if cw.scoped {
		first = started.render(cw.first, rowStyle)
	} else {
		first = rowStyle.Render(padCell(e.taskCell(item.Run), cw.first))
	}
	trigger := cell{text: string(item.Run.TriggeredBy)}
	if item.Run.TriggeredBy == model.TriggeredByCron && !isCursor {
		trigger.fg = uikit.ColorTextDim
	}
	return rowStyle.Render(e.rowPrefix(item.Run.ID)) + first + rowStyle.Render(cw.sep()) +
		statusCell(item.Run.DisplayStatus(), cw.status, rowStyle, isCursor) +
		trailingCells(cw, rowStyle, cell{stamp: &started}, durationCell(item, usual.duration, isCursor),
			cpu, mem, outputCell(&item.Run, e.liveLines, usual.output, isCursor), trigger)
}

// sameDayAsAbove reports whether the run on row i started the same day as the
// one above it, so the list shows each date once. The top visible row always
// shows its date.
func (e *ExecList) sameDayAsAbove(i int) bool {
	if i <= e.Scroll {
		return false
	}
	above, cur := e.window.Item(i-1), e.window.Item(i)
	if above == nil || cur == nil {
		return false
	}
	loc := cmp.Or(e.window.Location(), time.Local)
	y1, m1, d1 := above.Run.CreatedAt.In(loc).Date()
	y2, m2, d2 := cur.Run.CreatedAt.In(loc).Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

// durationCell is a run's DURATION cell, colored like CPU and RAM by how it
// compares with the task's usual run so a slow one stands out and a usual one
// recedes. Live runs stay
// uncolored. The cursor row keeps its own highlight colour.
func durationCell(item *uikit.ExecListItem, usual *time.Duration, isCursor bool) cell {
	c := cell{text: item.Duration}
	if d, ok := item.Run.Duration(); ok && item.Run.Status == model.PhaseEnded && usual != nil && !isCursor {
		c.fg = uikit.UsageColor(int64(d), int64(*usual), int64(uikit.UsageFloorDuration), uikit.ColorTextDim)
	}
	return c
}

// outputCell is a run's OUTPUT cell, its line count, in the warning colour
// when the run printed far more or far less than the task usually does. The
// cursor row keeps its own highlight colour, and a usual count is dimmed. A
// running run shows the lines it
// has printed so far, uncolored like its DURATION.
func outputCell(run *model.Run, live map[string]int64, band *uikit.OutputBand, isCursor bool) cell {
	lines, ok := run.OutputLines()
	if l, isLive := live[run.ID]; isLive && run.Status == model.PhaseRunning {
		lines, ok, band = l, true, nil
	}
	var c cell
	switch {
	case !ok:
		c = cell{text: "–", fg: uikit.ColorTextMuted}
	case lines == 0:
		c = cell{text: "none", fg: uikit.ColorTextMuted}
	default:
		c = cell{text: uikit.FormatLines(lines)}
	}
	switch {
	case ok && band != nil && band.Unusual(lines):
		c.fg = uikit.ColorWarning
	case ok && band != nil && c.fg == nil:
		c.fg = uikit.ColorTextDim
	}
	if isCursor {
		c.fg = nil
	}
	return c
}

// usageCells are a run's CPU and RAM cells, colored by how they compare with
// the task's usual run so a heavy one stands out and a usual one recedes, like
// the web UI's usage bars.
// A running run shows its live CPU percent and resident memory instead,
// uncolored like its DURATION. The cursor row keeps its own highlight colour.
func usageCells(run *model.Run, live map[string]model.ResourceUsage, usual *uikit.RunUsage, isCursor bool) (cpu, mem cell) {
	if l, ok := live[run.ID]; ok && run.Status == model.PhaseRunning {
		return cell{text: fmt.Sprintf("%.0f%%", l.CPUPercent)}, cell{text: config.FormatByteSize(l.MemoryBytes)}
	}
	u, ok := uikit.MeasuredUsage(run)
	if !ok {
		if isCursor {
			return cell{text: "–"}, cell{text: "–"}
		}
		return cell{text: "–", fg: uikit.ColorTextMuted}, cell{text: "–", fg: uikit.ColorTextMuted}
	}
	cpu = cell{text: uikit.FormatCPUTime(u.CPUMs)}
	mem = cell{text: config.FormatByteSize(u.MemBytes)}
	if usual != nil && !isCursor {
		cpu.fg = uikit.UsageColor(u.CPUMs, usual.CPUMs, uikit.UsageFloorCPUMs, uikit.ColorTextDim)
		mem.fg = uikit.UsageColor(u.MemBytes, usual.MemBytes, uikit.UsageFloorMemBytes, uikit.ColorTextDim)
	}
	return cpu, mem
}

// statusCell is a run's STATUS: a glyph and label filling the column, at the
// same place for every status. A success is quiet green text; anything else
// fills the column with its colour, so the runs that need a look stand out.
func statusCell(status string, width int, rowStyle lipgloss.Style, isCursor bool) string {
	text := padCell(" "+statusGlyph(status)+" "+uikit.StatusLabel(status), width)
	if status != string(model.ReasonSuccess) {
		return lipgloss.NewStyle().Bold(true).Background(uikit.StatusColor(status)).Foreground(uikit.ColorBg).Render(text)
	}
	if !isCursor {
		rowStyle = rowStyle.Foreground(uikit.ColorSuccess)
	}
	return rowStyle.Render(text)
}

// statusGlyph is the one-cell mark before a status label, chosen by the
// status's colour so every failure reason shares one.
func statusGlyph(status string) string {
	switch uikit.StatusColor(status) {
	case uikit.ColorSuccess:
		return "✓"
	case uikit.ColorError:
		return uikit.MarkFailed.Glyph
	case uikit.ColorRunning:
		return uikit.MarkRunning.Glyph
	case uikit.ColorWarning:
		return "!"
	case uikit.ColorPending:
		return "○"
	default:
		return "–"
	}
}

// taskCell is the TASK column value.
func (e *ExecList) taskCell(run model.Run) string {
	return model.InstanceLabel(run.TaskName, run.InstanceIndex, e.instances(run.TaskName))
}

func (e *ExecList) instances(task string) int {
	if e.instanceCount == nil {
		return 1
	}
	return e.instanceCount(task)
}

// stamp is row i's start time, with its date on the first row of each day
// ("Today" for today's). A list scoped to one task leads with it, so it
// carries the instance number there when the task has several.
func (e *ExecList) stamp(run model.Run, i int, isCursor bool) stamp {
	loc := cmp.Or(e.window.Location(), time.Local)
	var s stamp
	s.date, s.clock, s.age = uikit.StampParts(run.CreatedAt, time.Now(), loc)
	switch {
	case e.sameDayAsAbove(i):
		s.date = ""
	case s.date == "":
		s.date = "Today"
	}
	if task := e.window.CurrentFilter().TaskName; task != "" && e.instances(task) > 1 {
		s.suffix = fmt.Sprintf(" %-3s", fmt.Sprintf("#%d", run.InstanceIndex+1))
	}
	s.dateFg, s.ageFg = color.Color(uikit.ColorTextDim), color.Color(uikit.ColorTextMuted)
	if isCursor {
		s.dateFg, s.ageFg = uikit.ColorText, uikit.ColorText
	}
	return s
}

// timeColWidth is the start-time column's width in a list scoped to one task,
// room for the instance number included when the task has several, or 0 on
// Home where the first column is TASK.
func (e *ExecList) timeColWidth() int {
	task := e.window.CurrentFilter().TaskName
	if task == "" {
		return 0
	}
	if e.instanceCount != nil && e.instanceCount(task) > 1 {
		return timeColW + instanceSuffixW
	}
	return timeColW
}

// cell is one trailing column's value; a nil fg keeps the row's colour. The
// STARTED column sets stamp instead of text.
type cell struct {
	text  string
	fg    color.Color
	stamp *stamp
}

// stamp is when a run started, split by uikit.StampParts, with an optional
// instance number after the clock.
type stamp struct {
	date, clock, suffix, age string
	dateFg, ageFg            color.Color
}

// stampDateW is the width of the date column, "Jan _2" and a space.
const stampDateW = len("Jan _2 ")

// render lays the stamp out width cells wide: the date right-aligned (blank
// under a row of the same day), so every clock lines up, then
// the age, muted, lined up too. A column too narrow for the age drops it,
// then the date.
func (s stamp) render(width int, st lipgloss.Style) string {
	date := fmt.Sprintf("%*s ", stampDateW-1, s.date)
	head := s.clock + s.suffix
	switch {
	case width >= stampDateW+len(head)+2+len(s.age):
		return st.Foreground(s.dateFg).Render(date) + st.Render(head+"  ") +
			st.Foreground(s.ageFg).Render(padCell(s.age, width-stampDateW-len(head)-2))
	case width >= stampDateW+len(head):
		return st.Foreground(s.dateFg).Render(date) + st.Render(padCell(head, width-stampDateW))
	}
	return st.Render(padCell(head, width))
}

// trailingCells renders the STARTED, DURATION, CPU, RAM, OUTPUT and TRIGGER cells in
// style, each led by its separating space; hidden (zero-width) columns are
// skipped. The measures (DURATION through OUTPUT) are right-aligned so their
// units line up.
func trailingCells(cw colWidths, style lipgloss.Style, cells ...cell) string {
	var s string
	for i, width := range cw.trailing() {
		if width == 0 {
			continue
		}
		st := style
		if cells[i].fg != nil {
			st = st.Foreground(cells[i].fg)
		}
		if cells[i].stamp != nil {
			s += st.Render(cw.sep()) + cells[i].stamp.render(width, st)
			continue
		}
		text := cells[i].text
		switch {
		case i >= 1 && i <= 4:
			s += st.Render(cw.sep() + padCellRight(text, width))
			continue
		case i == 5 && cw.gap == 0:
			// TRIGGER follows the right-aligned OUTPUT; keep them apart.
			text = strings.Repeat(" ", min(2, max(width-triggerColMin, 0))) + text
		}
		s += st.Render(cw.sep() + padCell(text, width))
	}
	return s
}

func (e *ExecList) renderDataSection(b *strings.Builder, vpH, n, contentW int, cw colWidths, sb scrollbarRender) {
	end := min(e.Scroll+vpH, n)
	usual := e.window.Baselines()
	// contentW is w when no scrollbar shows and w-1 when it does; the scrollbar
	// glyph is exactly one cell. So a row padded to contentW plus the scrollbar
	// is already exactly w cells — no second PadLine pass needed. Skipping it
	// avoids re-walking a row whose leading scrollbar glyph would otherwise
	// force VisibleWidth onto its slow grapheme path every frame.
	visIdx := 0
	for i := e.Scroll; i < end; i++ {
		text := e.buildRowText(e.window.Item(i), i, cw, usual)
		row := uikit.PadLine(text, contentW, uikit.ColorBg)
		if sb.state.show {
			if visIdx >= sb.state.thumbStart && visIdx < sb.state.thumbEnd {
				row += sb.thumb
			} else {
				row += sb.track
			}
		}
		b.WriteString(row)
		b.WriteString("\n")
		visIdx++
	}
	for visIdx < vpH {
		row := uikit.PadLine("", contentW, uikit.ColorBg)
		if sb.state.show {
			row += sb.track
		}
		b.WriteString(row)
		b.WriteString("\n")
		visIdx++
	}
}

// renderFilterBanner draws the active status filter and order under the column
// header. A filter is tinted with its own status colour so it ties visually to
// the row status badges and can't be missed.
func (e *ExecList) renderFilterBanner(w int) string {
	var parts []string
	if status := e.window.StatusFilter(); status != "" {
		accent := uikit.StatusStyle(status).GetBackground()
		parts = append(parts, uikit.OnBg(uikit.ColorBgLight, accent).
			Bold(true).
			Render("▌ FILTER: "+strings.ToUpper(uikit.StatusLabel(status)))+
			uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).Render("  ·  press f to change"))
	}
	if order := e.window.SortLabel(); order != "" {
		parts = append(parts, uikit.OnBg(uikit.ColorBgLight, uikit.ColorPrimary).
			Bold(true).
			Render("▌ SORT: "+strings.ToUpper(order))+
			uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted).Render("  ·  press o to change"))
	}
	return uikit.PadLine(strings.Join(parts, "   "), w, uikit.ColorBgLight)
}

// renderEmptySection fills the whole viewport when no rows are present: the
// message on the first line, blank background rows beneath. Filling to vpH keeps
// the footer pinned to the bottom, matching a populated list.
func (e *ExecList) renderEmptySection(b *strings.Builder, vpH, w int) {
	msg := "No executions yet. Waiting for tasks to run..."
	if e.window.HasStatusFilter() {
		msg = "No runs match this filter."
	}
	emptyMsg := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).
		PaddingLeft(2).
		Render(msg)
	b.WriteString(uikit.PadLine(emptyMsg, w, uikit.ColorBg))
	b.WriteString("\n")
	for i := 1; i < vpH; i++ {
		b.WriteString(uikit.PadLine("", w, uikit.ColorBg))
		b.WriteString("\n")
	}
}

func (e *ExecList) View() string {
	var b strings.Builder
	w := e.width
	n := e.TotalCount()
	vpH := e.ViewportHeight()

	sbState := e.computeScrollbar(vpH, n)
	contentW := w
	if sbState.show {
		contentW = w - 1
	}
	// Size columns as if the scrollbar always shows, so the header doesn't
	// shift by a cell between short and long lists (or an empty filter).
	cw := computeColWidths(w-1, e.timeColWidth())

	sb := scrollbarRender{
		state: sbState,
		track: lipgloss.NewStyle().Background(uikit.ColorBg).Foreground(uikit.ColorButtonRaisedHover).Render("│"),
		thumb: uikit.OnBg(uikit.ColorBg, uikit.ColorText).Render("┃"),
	}

	first := "TASK"
	if cw.scoped {
		first = "TIME"
	}
	// STATUS sits over the badge text, past the badge's padding.
	header := uikit.TableHeaderStyle.Render("  "+padCell(first, cw.first)+cw.sep()+padCell(" STATUS", cw.status)) +
		trailingCells(cw, uikit.TableHeaderStyle,
			cell{text: "STARTED"}, cell{text: "DURATION"}, cell{text: "CPU"}, cell{text: "RAM"}, cell{text: "OUTPUT"}, cell{text: "TRIGGER"})
	b.WriteString(uikit.PadLine(header, w, uikit.ColorBgLight))
	b.WriteString("\n")

	if e.bannerLines() > 0 {
		b.WriteString(e.renderFilterBanner(w))
		b.WriteString("\n")
	}

	if n == 0 {
		e.renderEmptySection(&b, vpH, w)
	} else {
		e.renderDataSection(&b, vpH, n, contentW, cw, sb)
	}

	var footerText string
	switch {
	case e.SelectionActive():
		footerText = fmt.Sprintf("  %d selected", e.SelectionCount())
	case n > 0:
		from := e.Scroll + 1
		to := min(e.Scroll+vpH, n)
		footerText = fmt.Sprintf("  viewing %d–%d of %d", from, to, n)
	}
	b.WriteString(uikit.PadLine(uikit.TableFooterStyle.Render(footerText), w, uikit.ColorBgLight))
	b.WriteString("\n")

	rendered := strings.Count(b.String(), "\n")
	for rendered < e.height {
		b.WriteString(uikit.PadLine("", w, uikit.ColorBg))
		b.WriteString("\n")
		rendered++
	}

	return b.String()
}

// TotalCount returns the total number of executions known to the window.
func (e *ExecList) TotalCount() int { return e.window.TotalCount() }

// bannerLines is the number of rows the banner occupies: one while a status
// filter or a non-default order is active, zero otherwise.
func (e *ExecList) bannerLines() int {
	if e.window.HasStatusFilter() || e.window.SortLabel() != "" {
		return 1
	}
	return 0
}

// headerOffset is the number of rows above the first data row: the column header
// plus the filter banner when it is shown.
func (e *ExecList) headerOffset() int {
	return dataRowOffset + e.bannerLines()
}

func (e *ExecList) ViewportHeight() int {
	h := e.height - e.headerOffset() - footerLines
	if h < 1 {
		return 1
	}
	return h
}

func (e *ExecList) ensureVisible() {
	vpH := e.ViewportHeight()
	if vpH <= 0 {
		return
	}
	n := e.TotalCount()
	if e.cursor < e.Scroll {
		e.Scroll = e.cursor
	} else if e.cursor >= e.Scroll+vpH {
		e.Scroll = e.cursor - vpH + 1
	}
	// When at last item, scroll one extra to reveal end-of-list indicator.
	if n > vpH && e.cursor == n-1 {
		e.Scroll = n - vpH + 1
	}
	maxScroll := max(n-vpH+1, 0)
	e.Scroll = max(min(e.Scroll, maxScroll), 0)
}

// ScrollBy adjusts the scroll offset by delta lines, clamping to valid bounds.
// The cursor is moved into the visible area if needed.
func (e *ExecList) ScrollBy(delta int) {
	n := e.TotalCount()
	vpH := e.ViewportHeight()
	if vpH <= 0 || n == 0 {
		return
	}
	maxScroll := max(n-vpH+1, 0)
	e.Scroll += delta
	e.Scroll = min(max(e.Scroll, 0), maxScroll)
	if e.cursor < e.Scroll {
		e.cursor = e.Scroll
	} else if e.cursor >= e.Scroll+vpH {
		e.cursor = e.Scroll + vpH - 1
	}
}

// NeedsFetch returns true if the viewport requires more data from the API.
func (e *ExecList) NeedsFetch() bool {
	return e.window.NeedsFetch(e.Scroll, e.ViewportHeight())
}

// padCell truncates or pads a string to exactly the given visible width.
// padCellRight is padCell aligned to the right edge.
func padCellRight(s string, w int) string {
	s = uikit.TruncateToWidth(s, w)
	return strings.Repeat(" ", max(w-uikit.VisibleWidth(s), 0)) + s
}

func padCell(s string, w int) string {
	s = uikit.TruncateToWidth(s, w)
	if vis := uikit.VisibleWidth(s); vis < w {
		return s + strings.Repeat(" ", w-vis)
	}
	return s
}
