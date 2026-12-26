// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package execlist holds the run list and the view of a single run.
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
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	dataRowOffset = 1
	footerLines   = 1
	// One cell wide, so they fit the row's 2-cell indent without shifting a column.
	checkboxChecked = "▣"
	checkboxEmpty   = "▢"
)

type ExecList struct {
	window     *ExecWindow
	cursor     int // selected index in the virtual list (0 = newest)
	Scroll     int // first visible virtual row index
	width      int
	height     int
	focused    bool
	hoveredRow int // -1 = no hover
	// instances holds each service's configured instance count, see SetTasks.
	instances map[string]int
	// liveUsage and liveLines hold each running run's usage and printed lines, by run
	// ID.
	liveUsage map[string]model.ResourceUsage
	liveLines map[string]int64
	// selected holds the run IDs toggled with space. selectAll instead means every run
	// matching the active filter. The two exclude each other.
	selected  map[string]struct{}
	selectAll bool
}

func NewExecList(w *ExecWindow) ExecList {
	return ExecList{window: w, hoveredRow: -1, selected: make(map[string]struct{})}
}

// SetTasks must follow every reload: it decides the #N suffix, and which runs are
// a service's.
func (e *ExecList) SetTasks(tasks []model.Task) {
	e.instances = make(map[string]int)
	for i := range tasks {
		if tasks[i].Kind.IsService() {
			e.instances[tasks[i].Name] = max(tasks[i].Instances, 1)
		}
	}
}

// Instances is a service's configured instance count, 0 for a non-service.
func (e *ExecList) Instances(task string) int { return e.instances[task] }

func (e *ExecList) SetLive(usage map[string]model.ResourceUsage, lines map[string]int64) {
	e.liveUsage, e.liveLines = usage, lines
}

func (e *ExecList) SetSize(w, h int) {
	e.width = w
	e.height = h
	e.ensureVisible()
}

func (e *ExecList) SetFocused(focused bool) {
	e.focused = focused
	if focused && e.cursor < 0 && e.TotalCount() > 0 {
		e.cursor = 0
	}
}

// SetFilter also drops the selection, whose rows may no longer show.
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

// ToggleSelectCursor turns select-all into an explicit set holding this row. No-op
// when the cursor row isn't loaded.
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

// ExtendSelection is shift+↑/↓: it ticks the run under the cursor, moves by delta
// and ticks the run it lands on. It only adds, so walking the list marks every row
// passed.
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

func (e *ExecList) SelectAllMatching() {
	e.selectAll = true
	e.selected = make(map[string]struct{})
}

func (e *ExecList) ClearSelection() {
	e.selectAll = false
	e.selected = make(map[string]struct{})
}

func (e *ExecList) SelectionActive() bool {
	return e.selectAll || len(e.selected) > 0
}

func (e *ExecList) SelectionCount() int {
	if e.selectAll {
		return e.TotalCount()
	}
	return len(e.selected)
}

func (e *ExecList) isRowSelected(runID string) bool {
	if e.selectAll {
		return true
	}
	_, ok := e.selected[runID]
	return ok
}

// SelectionSelector reports false when nothing is selected. Select-all carries the
// list's active filter; explicit IDs are sorted for deterministic requests.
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

func (e *ExecList) Update(msg tea.Msg) {
	if !e.focused {
		return
	}
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return
	}
	// Before the row-count check, so the user can recover from a filter that matched
	// nothing.
	if keyMsg.String() == "f" {
		e.window.CycleStatusFilter()
		e.cursor, e.Scroll = 0, 0
		// Rows under the old filter may no longer show, and a bulk action must not hit
		// runs the operator can't see.
		e.ClearSelection()
		return
	}
	// Reordering keeps the same runs, so the selection stays.
	if keyMsg.String() == "o" {
		e.window.CycleSort()
		e.cursor, e.Scroll = 0, 0
		return
	}
	n := e.TotalCount()
	if n == 0 {
		return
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
		return
	}
	e.ensureVisible()
}

func (e *ExecList) SetHovered(row int) {
	e.hoveredRow = row
}

func (e *ExecList) SetHoveredFromLocalY(localY int) {
	e.hoveredRow = e.rowAt(localY)
}

func (e *ExecList) HandleClick(localY int) bool {
	row := e.rowAt(localY)
	if row < 0 {
		return false
	}
	e.cursor = row
	return true
}

func (e *ExecList) rowAt(localY int) int {
	visIdx := localY - e.headerOffset()
	if row := e.Scroll + visIdx; visIdx >= 0 && visIdx < e.ViewportHeight() && row < e.TotalCount() {
		return row
	}
	return -1
}

type scrollbarState struct {
	show                 bool
	thumbStart, thumbEnd int
}

type scrollbarRender struct {
	state scrollbarState
	track string
	thumb string
}

func (e *ExecList) computeScrollbar(vpH, n int) scrollbarState {
	if n <= vpH || vpH <= 0 {
		return scrollbarState{}
	}
	maxScroll := e.maxScroll()
	thumbSize := max(vpH*vpH/n, 1)
	thumbStart := max(e.Scroll*(vpH-thumbSize)/maxScroll, 0)
	thumbEnd := min(thumbStart+thumbSize, vpH)
	return scrollbarState{show: true, thumbStart: thumbStart, thumbEnd: thumbEnd}
}

// rowPrefix is always 2 cells, indent or checkbox, so no column shifts when
// selecting starts.
func (e *ExecList) rowPrefix(runID string) string {
	if !e.SelectionActive() {
		return "  "
	}
	if e.isRowSelected(runID) {
		return checkboxChecked + " "
	}
	return checkboxEmpty + " "
}

// rowBaselines are the task's usual vitals a run is judged against, nil when
// unknown.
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
		bg = uikit.ColorCursorRow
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
	if e.instances[item.Run.TaskName] > 0 {
		usual.duration = nil // a service staying up longer is no warning
	}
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

// sameDayAsAbove lets the list show each date once. The top visible row always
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

// durationCell is coloured by how the run compares with the task's usual one. Live
// runs stay uncoloured, and the cursor row keeps its own colour.
func durationCell(item *uikit.ExecListItem, usual *time.Duration, isCursor bool) cell {
	c := cell{text: item.Duration}
	if d, ok := item.Run.Duration(); ok && item.Run.Status == model.PhaseEnded && usual != nil && !isCursor {
		c.fg = uikit.UsageColor(int64(d), int64(*usual), int64(uikit.UsageFloorDuration), uikit.ColorTextDim)
	}
	return c
}

// outputCell warns when the run printed far more or far less than usual. A running
// run shows its lines so far, uncoloured.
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

// usageCells are coloured against the task's usual run. A running run shows its
// live CPU percent and resident memory instead, uncoloured.
func usageCells(run *model.Run, live map[string]model.ResourceUsage, usual *uikit.RunUsage, isCursor bool) (cpu, mem cell) {
	if l, ok := live[run.ID]; ok && run.Status == model.PhaseRunning {
		return cell{text: uikit.FormatCPU(l.CPUPercent)}, cell{text: config.FormatByteSize(l.MemoryBytes)}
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

// statusCell keeps a success as quiet green text and fills the column with colour
// for anything else, so the runs that need a look stand out.
func statusCell(status string, width int, rowStyle uikit.Ink, isCursor bool) string {
	text := padCell(" "+statusGlyph(status)+" "+uikit.StatusLabel(status), width)
	if status != string(model.ReasonSuccess) {
		return uikit.OnBg(uikit.StatusColor(status), uikit.ColorBg).Bold(true).Render(text)
	}
	if !isCursor {
		rowStyle = rowStyle.Foreground(uikit.ColorSuccess)
	}
	return rowStyle.Render(text)
}

// statusGlyph goes by the status's colour, so every failure reason shares one.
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

func (e *ExecList) taskCell(run model.Run) string {
	return model.InstanceLabel(run.TaskName, run.InstanceIndex, e.instances[run.TaskName])
}

// stamp is row i's start time, dated on the first row of each day. In a scoped
// list it also carries the instance number.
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
	if task := e.window.CurrentFilter().TaskName; task != "" && e.instances[task] > 1 {
		s.suffix = fmt.Sprintf(" %-3s", fmt.Sprintf("#%d", run.InstanceIndex+1))
	}
	s.dateFg, s.ageFg = uikit.ColorTextDim, uikit.ColorTextMuted
	if isCursor {
		s.dateFg, s.ageFg = uikit.ColorText, uikit.ColorText
	}
	return s
}

// timeColWidth is 0 on Home, where the first column is TASK.
func (e *ExecList) timeColWidth() int {
	task := e.window.CurrentFilter().TaskName
	if task == "" {
		return 0
	}
	if e.instances[task] > 1 {
		return timeColW + instanceSuffixW
	}
	return timeColW
}

// cell is one trailing column's value. A nil fg keeps the row's colour; STARTED
// sets stamp instead of text.
type cell struct {
	text  string
	fg    color.Color
	stamp *stamp
}

type stamp struct {
	date, clock, suffix, age string
	dateFg, ageFg            color.Color
}

const stampDateW = len("Jan _2 ")

// render lines up every clock and age. A column too narrow for the age drops it,
// then the date.
func (s stamp) render(width int, st uikit.Ink) string {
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

// trailingCells skips hidden (zero-width) columns and right-aligns the measures,
// DURATION through OUTPUT, so their units line up.
func trailingCells(cw colWidths, style uikit.Ink, cells ...cell) string {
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
	usual := e.window.Baselines()
	// A row padded to contentW plus the one-cell scrollbar is already w cells. A
	// second PadLine would push VisibleWidth onto its slow path every frame.
	for visIdx := range vpH {
		i := e.Scroll + visIdx
		text, glyph := "", sb.track
		if i < n {
			text = e.buildRowText(e.window.Item(i), i, cw, usual)
			if visIdx >= sb.state.thumbStart && visIdx < sb.state.thumbEnd {
				glyph = sb.thumb
			}
		}
		b.WriteString(uikit.PadLine(text, contentW, uikit.ColorBg))
		if sb.state.show {
			b.WriteString(glyph)
		}
		b.WriteString("\n")
	}
}

// renderFilterBanner tints a filter with its own status colour, so it can't be
// missed.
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

// renderEmptySection fills the viewport, which keeps the footer at the bottom.
func (e *ExecList) renderEmptySection(b *strings.Builder, vpH, w int) {
	msg := "No executions yet. Waiting for tasks to run..."
	if e.window.HasStatusFilter() {
		msg = "No runs match this filter."
	}
	emptyMsg := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).Render("  " + msg)
	uikit.WriteLine(b, emptyMsg, w, uikit.ColorBg)
	for i := 1; i < vpH; i++ {
		uikit.WriteLine(b, "", w, uikit.ColorBg)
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
	// Size columns as if the scrollbar always shows, so the header doesn't shift
	// between short and long lists.
	cw := computeColWidths(w-1, e.timeColWidth())

	sb := scrollbarRender{
		state: sbState,
		track: uikit.OnBg(uikit.ColorBg, uikit.ColorButtonRaisedHover).Render("│"),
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
	uikit.WriteLine(&b, header, w, uikit.ColorBgLight)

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
	uikit.WriteLine(&b, uikit.TableFooterStyle.Render(footerText), w, uikit.ColorBgLight)

	rendered := strings.Count(b.String(), "\n")
	for rendered < e.height {
		uikit.WriteLine(&b, "", w, uikit.ColorBg)
		rendered++
	}

	return b.String()
}

func (e *ExecList) TotalCount() int { return e.window.TotalCount() }

// bannerLines is 1 while a status filter or a non-default order is active, else 0.
func (e *ExecList) bannerLines() int {
	if e.window.HasStatusFilter() || e.window.SortLabel() != "" {
		return 1
	}
	return 0
}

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
	n := e.TotalCount()
	if e.cursor < e.Scroll {
		e.Scroll = e.cursor
	} else if e.cursor >= e.Scroll+vpH {
		e.Scroll = e.cursor - vpH + 1
	}
	if n > vpH && e.cursor == n-1 {
		e.Scroll = n - vpH + 1
	}
	e.Scroll = max(min(e.Scroll, e.maxScroll()), 0)
}

// maxScroll leaves one blank row under the last run to mark the list's end.
func (e *ExecList) maxScroll() int {
	return max(e.TotalCount()-e.ViewportHeight()+1, 0)
}

// ScrollBy moves the cursor into the visible area if needed.
func (e *ExecList) ScrollBy(delta int) {
	if e.TotalCount() == 0 {
		return
	}
	vpH := e.ViewportHeight()
	e.Scroll = min(max(e.Scroll+delta, 0), e.maxScroll())
	if e.cursor < e.Scroll {
		e.cursor = e.Scroll
	} else if e.cursor >= e.Scroll+vpH {
		e.cursor = e.Scroll + vpH - 1
	}
}

func (e *ExecList) NeedsFetch() bool {
	return e.window.NeedsFetch(e.Scroll, e.ViewportHeight())
}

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
