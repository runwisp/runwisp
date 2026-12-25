// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package home

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

type sidebarItem struct {
	label    string
	page     uikit.Page
	taskName string
	kind     entryKind
}

type entryKind int

const (
	entryPage entryKind = iota
	entryTask
	entryGroupHeader
)

// Sidebar renders the brand header and navigation. items is the displayed list,
// allItems the unfiltered one. selected indexes allItems, so the main panel keeps
// its task while the list is filtered; cursor, scroll and hovered index items.
type Sidebar struct {
	name    string
	version string
	label   string
	// ReadOnly tags the brand row.
	ReadOnly bool
	allItems []sidebarItem
	items    []sidebarItem

	width     int
	height    int
	cursor    int
	scroll    int
	selected  int
	hovered   int
	focused   bool
	filtering bool
	filter    string

	// updateAvailable lights the update indicator on the version line. versionFocused
	// means keyboard focus is on that indicator instead of the list.
	updateAvailable bool
	latestVersion   string
	versionFocused  bool

	// marks is keyed by task name.
	marks map[string]uikit.TaskMark

	// notifColor is the severity colour of the most severe unread notification.
	notifUnread int
	notifColor  color.Color

	// debug keeps the Debug entry for the session once its key was pressed.
	debug bool
}

// versionRow is the version line's screen row. The brand block never scrolls, so
// hit-testing against a constant is exact.
const versionRow = 2

func NewSidebar(name, version, label string, tasks []model.Task) Sidebar {
	all := buildItems(tasks, false)
	return Sidebar{
		name:     name,
		version:  version,
		label:    label,
		allItems: all,
		items:    all,
		hovered:  -1,
		focused:  true,
	}
}

// Rebuild replaces the list after a reload. It keeps the active selection when it
// still exists, and leaves the filter.
func (s *Sidebar) Rebuild(tasks []model.Task) {
	prevPage := s.ActivePage()
	prevTask := s.ActiveTask()
	s.allItems = buildItems(tasks, s.debug)
	s.items = s.allItems
	s.filtering = false
	s.filter = ""
	s.hovered = -1
	s.selected = 0
	for i := range s.allItems {
		if s.allItems[i].page == prevPage && s.allItems[i].taskName == prevTask {
			s.selected = i
			break
		}
	}
	s.cursor = s.selected
	s.skipGroupHeaders(1)
	s.ensureVisible()
}

func (s *Sidebar) ShowDebug() {
	if s.debug {
		return
	}
	s.debug = true
	if s.filtering {
		s.StopFilter()
	}
	s.allItems = append(s.allItems, debugItem)
	s.items = s.allItems
}

var debugItem = sidebarItem{label: "Debug", page: uikit.PageDebug, kind: entryPage}

func buildItems(tasks []model.Task, debug bool) []sidebarItem {
	items := []sidebarItem{
		{label: "Dashboard", page: uikit.PageHome, kind: entryPage},
		{label: "Runs", page: uikit.PageRuns, kind: entryPage},
		{label: "Notifications", page: uikit.PageNotifications, kind: entryPage},
	}

	var groups []string
	for _, task := range tasks {
		if !slices.Contains(groups, task.Group) {
			groups = append(groups, task.Group)
		}
	}
	// Tasks arrive sorted by name, so first-seen order would sort the groups by their
	// alphabetically first task.
	slices.SortStableFunc(groups, func(a, b string) int {
		return strings.Compare(strings.ToLower(a), strings.ToLower(b))
	})
	items = append(items, buildGroupItems(tasks, groups)...)

	items = append(items,
		sidebarItem{label: "Info", page: uikit.PageInfo, kind: entryPage},
		sidebarItem{label: "Settings", page: uikit.PageSettings, kind: entryPage},
	)
	if debug {
		items = append(items, debugItem)
	}
	return items
}

func buildGroupItems(tasks []model.Task, groups []string) []sidebarItem {
	var items []sidebarItem
	for _, group := range groups {
		if len(groups) > 1 {
			items = append(items, sidebarItem{label: group, kind: entryGroupHeader})
		}
		for _, task := range tasks {
			if task.Group == group {
				items = append(items, sidebarItem{label: task.Name, page: uikit.PageHome, taskName: task.Name, kind: entryTask})
			}
		}
	}
	return items
}

func (s *Sidebar) SetSize(w, h int) {
	s.width = w
	s.height = h
	s.ensureVisible()
}

func (s *Sidebar) SetFocused(focused bool) {
	s.focused = focused
	if focused {
		s.ensureVisible()
	}
}

func (s *Sidebar) SetHovered(idx int) {
	s.hovered = idx
}

func (s *Sidebar) SetLabel(label string) {
	s.label = label
}

// SetUpdate also drops focus off the indicator when it goes away, so focus can't
// get stranded on it.
func (s *Sidebar) SetUpdate(available bool, latest string) {
	s.updateAvailable = available
	s.latestVersion = latest
	if !available {
		s.versionFocused = false
	}
}

func (s *Sidebar) VersionFocused() bool {
	return s.updateAvailable && s.versionFocused
}

func (s *Sidebar) LatestVersion() string {
	return s.latestVersion
}

func (s *Sidebar) FocusVersion() {
	if s.updateAvailable {
		s.versionFocused = true
	}
}

func (s *Sidebar) VersionRowAt(y int) bool {
	return s.updateAvailable && y == versionRow
}

func (s *Sidebar) ActivePage() uikit.Page {
	if s.selected >= 0 && s.selected < len(s.allItems) {
		return s.allItems[s.selected].page
	}
	return uikit.PageHome
}

func (s *Sidebar) ActiveTask() string {
	if s.selected >= 0 && s.selected < len(s.allItems) {
		return s.allItems[s.selected].taskName
	}
	return ""
}

func (s *Sidebar) CursorTaskName() string {
	if s.cursor >= 0 && s.cursor < len(s.items) {
		return s.items[s.cursor].taskName
	}
	return ""
}

func (s *Sidebar) Update(msg tea.Msg) tea.Cmd {
	if !s.focused || len(s.items) == 0 {
		return nil
	}

	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}

	switch keyMsg.String() {
	case "up", "k":
		if s.versionFocused {
			return nil // already at the very top
		}
		if s.updateAvailable && s.cursor == 0 {
			s.versionFocused = true
			return nil
		}
		s.MoveCursor(-1)
	case "down", "j":
		if s.versionFocused {
			s.versionFocused = false // back down into the item list
			return nil
		}
		s.MoveCursor(1)
	case "pgup":
		s.versionFocused = false
		s.PageCursor(-1)
	case "pgdown":
		s.versionFocused = false
		s.PageCursor(1)
	case "home", "g":
		s.versionFocused = false
		s.CursorToEdge(-1)
	case "end", "G":
		s.versionFocused = false
		s.CursorToEdge(1)
	case "enter", "space":
		if s.versionFocused {
			return nil // Enter is handled by the model (it owns the dialog)
		}
		s.selectCursor()
	default:
		return nil
	}
	return nil
}

func (s *Sidebar) MoveCursor(dir int) {
	last := len(s.items) - 1
	if dir < 0 && s.cursor > 0 {
		s.cursor--
	} else if dir > 0 && s.cursor < last {
		s.cursor++
	}
	s.skipGroupHeaders(dir)
	s.ensureVisible()
}

func (s *Sidebar) PageCursor(dir int) {
	last := len(s.items) - 1
	s.cursor += dir * s.visibleHeight()
	s.cursor = min(max(s.cursor, 0), last)
	// Off a header, page down skips forward and page up skips back.
	if dir < 0 {
		s.skipGroupHeaders(1)
	} else {
		s.skipGroupHeaders(-1)
	}
	s.ensureVisible()
}

func (s *Sidebar) CursorToEdge(dir int) {
	if dir < 0 {
		s.cursor = 0
		s.skipGroupHeaders(1)
	} else {
		s.cursor = len(s.items) - 1
		s.skipGroupHeaders(-1)
	}
	s.ensureVisible()
}

// selectCursor resolves selected against the unfiltered list, so it stays valid
// while filtering.
func (s *Sidebar) selectCursor() {
	if s.cursor < 0 || s.cursor >= len(s.items) {
		return
	}
	if idx := slices.Index(s.allItems, s.items[s.cursor]); idx >= 0 {
		s.selected = idx
	}
}

// Select returns false when there is no entry for page, or for task when set.
func (s *Sidebar) Select(page uikit.Page, task string) bool {
	if s.filtering {
		s.StopFilter()
	}
	for i, it := range s.allItems {
		if it.kind != entryGroupHeader && it.page == page && it.taskName == task {
			s.selected, s.cursor = i, i
			s.ensureVisible()
			return true
		}
	}
	return false
}

func (s *Sidebar) HandleClick(y int) {
	index := s.RowIndexAt(y)
	if index < 0 || s.items[index].kind == entryGroupHeader {
		return
	}
	s.versionFocused = false
	s.cursor = index
	s.selectCursor()
	if s.filtering {
		s.StopFilter()
	}
	s.focused = true
	s.ensureVisible()
}

func (s *Sidebar) Filtering() bool { return s.filtering }

func (s *Sidebar) StartFilter() {
	s.filtering = true
	s.filter = ""
	s.cursor = 0
	s.applyFilter()
}

// StopFilter returns the cursor to the active selection.
func (s *Sidebar) StopFilter() {
	s.filtering = false
	s.filter = ""
	s.items = s.allItems
	s.cursor = s.selected
	s.skipGroupHeaders(1)
	s.ensureVisible()
}

// FilterKey leaves the filter on backspace in an empty query.
func (s *Sidebar) FilterKey(msg tea.KeyPressMsg) {
	if s.filter == "" && uikit.IsBackspace(msg) {
		s.StopFilter()
		return
	}
	if q, ok := uikit.EditQuery(s.filter, msg); ok {
		s.filter = q
		s.applyFilter()
	}
}

func (s *Sidebar) SelectFilterCursor() {
	s.selectCursor()
	s.StopFilter()
}

// applyFilter keeps tasks whose name contains the query, case insensitive.
func (s *Sidebar) applyFilter() {
	if s.filter == "" {
		s.items = s.allItems
	} else {
		q := strings.ToLower(s.filter)
		filtered := make([]sidebarItem, 0, len(s.allItems))
		for _, it := range s.allItems {
			if it.kind == entryTask && strings.Contains(strings.ToLower(it.taskName), q) {
				filtered = append(filtered, it)
			}
		}
		s.items = filtered
	}
	s.cursor = 0
	s.scroll = 0
	s.skipGroupHeaders(1)
	s.ensureVisible()
}

// skipGroupHeaders moves the cursor in dir (+1 or -1) until it is off a header.
func (s *Sidebar) skipGroupHeaders(dir int) {
	for s.cursor >= 0 && s.cursor < len(s.items) && s.items[s.cursor].kind == entryGroupHeader {
		s.cursor += dir
	}
	s.cursor = min(max(s.cursor, 0), len(s.items)-1)
}

func (s *Sidebar) renderVersionLine() string {
	base := uikit.SidebarVersionStyle.Render("   v" + s.version)
	if !s.updateAvailable {
		return base
	}
	if s.focused && s.versionFocused {
		sep := uikit.SidebarVersionStyle.Render(" ")
		marker := uikit.OnBg(uikit.ColorWarning, uikit.ColorBgRaised).
			Bold(true).
			Render(" ⚠ " + s.latestVersion + " ")
		return base + sep + marker
	}
	marker := uikit.OnBg(uikit.ColorBgRaised, uikit.ColorWarning).
		Render(" ⚠")
	return base + marker
}

// SetNotifications draws no dot when c is nil.
func (s *Sidebar) SetNotifications(unread int, c color.Color) {
	s.notifUnread, s.notifColor = unread, c
}

func (s *Sidebar) SetTaskMarks(marks map[string]uikit.TaskMark) {
	s.marks = marks
}

func (s *Sidebar) brandHeight() int {
	if s.label != "" {
		return 5
	}
	return 4
}

func (s *Sidebar) View() string {
	w := s.width
	brand := uikit.SidebarMarkStyle.Render(" ⟡ ") + uikit.SidebarBrandStyle.Render(s.name)
	if s.ReadOnly {
		brand += uikit.SidebarVersionStyle.Render(" · read-only")
	}
	lines := []string{"", brand, s.renderVersionLine()}
	if s.label != "" {
		label := truncateToWidth(oneLine(s.label), max(0, w-3))
		lines = append(lines, uikit.SidebarFingerprintStyle.Render("   "+label))
	}
	lines = append(lines, "")
	if s.filtering {
		lines = append(lines, s.renderFilterLine(w))
		if len(s.items) == 0 {
			lines = append(lines, uikit.OnBg(uikit.ColorBgRaised, uikit.ColorTextMuted).Render("   no matching tasks"))
		}
	}
	for i := s.scroll; i < min(s.scroll+s.visibleHeight(), len(s.items)); i++ {
		lines = append(lines, s.renderItem(i))
	}
	for len(lines) < s.height {
		lines = append(lines, "")
	}

	var b strings.Builder
	for _, line := range lines {
		// Clip before padding, so no row can spill into the main panel.
		uikit.WriteLine(&b, truncateToWidth(line, w), w, uikit.ColorBgRaised)
	}
	return b.String()
}

func (s *Sidebar) renderItem(index int) string {
	item := s.items[index]

	if item.kind == entryGroupHeader {
		text := " " + truncateToWidth(oneLine(item.label), max(1, s.width-1))
		if width := uikit.VisibleWidth(text); width < s.width {
			text += strings.Repeat(" ", s.width-width)
		}
		return uikit.SidebarGroupHeaderStyle.Render(text)
	}

	label := item.label
	mark := s.marks[item.taskName]
	switch {
	case item.kind == entryTask:
		label = "  " + label
	case item.page == uikit.PageNotifications && s.notifUnread > 0:
		label = fmt.Sprintf("%s (%d)", label, s.notifUnread)
		if s.notifColor != nil {
			mark = uikit.TaskMark{Glyph: "●", Color: s.notifColor}
		}
	}

	selected := item == s.allItems[s.selected]
	indicator := "  "
	if selected {
		indicator = "▸ "
	}

	// Only marked rows give up 2 cells, so an unmarked long name isn't truncated for a
	// mark it doesn't have.
	markW := 0
	if mark.Glyph != "" {
		markW = 2
	}
	text := " " + indicator + truncateToWidth(label, max(1, s.width-4-markW))
	if width := uikit.VisibleWidth(text); width < s.width-markW {
		text += strings.Repeat(" ", s.width-markW-width)
	}

	cursorHere := index == s.cursor && !s.versionFocused

	style := uikit.SidebarItemNoneStyle
	switch {
	case s.focused && cursorHere && selected:
		style = uikit.SidebarItemFocusedCursorSelectedStyle
	case s.focused && cursorHere:
		style = uikit.SidebarItemFocusedCursorStyle
	case s.focused && selected:
		style = uikit.SidebarItemFocusedSelectedStyle
	case selected:
		style = uikit.SidebarItemSelectedStyle
	case index == s.hovered:
		style = uikit.SidebarItemHoveredStyle
	case s.focused:
		style = uikit.SidebarItemFocusedStyle
	}

	if markW == 0 {
		return style.Render(text)
	}
	return style.Render(text) + style.Foreground(mark.Color).Bold(true).Render(mark.Glyph+" ")
}

func (s *Sidebar) filterHeaderHeight() int {
	if s.filtering {
		return 1
	}
	return 0
}

func (s *Sidebar) renderFilterLine(w int) string {
	text := truncateToWidth(" / "+s.filter+"▏", w)
	return uikit.OnBg(uikit.ColorBgRaised, uikit.ColorPrimary).
		Render(text)
}

func (s *Sidebar) visibleHeight() int {
	return max(s.height-s.brandHeight()-s.filterHeaderHeight(), 1)
}

func (s *Sidebar) RowIndexAt(y int) int {
	localY := y - s.brandHeight() - s.filterHeaderHeight()
	if localY < 0 || localY >= s.visibleHeight() {
		return -1
	}
	index := s.scroll + localY
	if index < 0 || index >= len(s.items) {
		return -1
	}
	return index
}

func (s *Sidebar) ensureVisible() {
	if len(s.items) == 0 {
		s.cursor = 0
		s.scroll = 0
		return
	}

	s.cursor = min(max(s.cursor, 0), len(s.items)-1)

	visibleHeight := s.visibleHeight()
	if s.cursor < s.scroll {
		s.scroll = s.cursor
	} else if s.cursor >= s.scroll+visibleHeight {
		s.scroll = s.cursor - visibleHeight + 1
	}

	maxScroll := max(len(s.items)-visibleHeight, 0)
	s.scroll = max(min(s.scroll, maxScroll), 0)
}

// truncateToWidth doesn't clip when maxWidth <= 0.
func truncateToWidth(value string, maxWidth int) string {
	if maxWidth <= 0 {
		return value
	}
	return uikit.TruncateToWidth(value, maxWidth)
}

// oneLine drops control characters from free-text TOML values, so a newline or tab
// can't break the one-row-per-entry layout.
func oneLine(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
}
