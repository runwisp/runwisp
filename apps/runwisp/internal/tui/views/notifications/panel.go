// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package notifications renders the TUI's Notifications page.
package notifications

import (
	"fmt"
	"image/color"
	"slices"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

const (
	// InitialPageSize matches the web UI's PAGE_SIZE.
	InitialPageSize = 50

	boundaryFlashDuration = 150 * time.Millisecond
)

// Panel is the Notifications page. Items are tracked by ID, so live updates change
// them in place. Read state is per item.
type Panel struct {
	items   map[string]server.NotificationDTO
	ordered []string // ULIDs DESC

	cursor int // index into `ordered`

	// unread is the server's own count, replaced and never adjusted by a delta.
	// Marking single rows doesn't touch it; the next event with an unread_count does.
	unread int

	// flashCursorUntil highlights the cursor row until then, as feedback when a key
	// can't move the cursor.
	flashCursorUntil time.Time

	viewport viewport.Model
	// starts is each row's first line. Heights differ, as the selected row shows its
	// whole body.
	starts []int

	width int
}

func NewPanel() Panel {
	vp := viewport.New(viewport.WithWidth(0), viewport.WithHeight(1))
	// The viewport pads with unstyled spaces, which would show the terminal's default
	// background.
	vp.Style = lipgloss.NewStyle().Background(uikit.ColorBg)
	return Panel{
		items:    make(map[string]server.NotificationDTO),
		viewport: vp,
	}
}

// Upsert reports whether to repaint. It leaves the badge to SetUnread.
func (p *Panel) Upsert(n server.NotificationDTO) bool {
	if n.ID == "" {
		return false
	}
	prev, existed := p.items[n.ID]
	p.items[n.ID] = n
	changed := false
	if !existed {
		p.insertOrdered(n.ID)
		changed = true
	} else if n.Count != prev.Count ||
		!prev.LastOccurredAt.Equal(n.LastOccurredAt) ||
		isUnread(prev) != isUnread(n) {
		changed = true
	}
	if changed {
		p.rebuildContent()
		p.ensureCursorVisible()
	}
	return changed
}

// IsNewFailure tells a failure that just happened from a change to one already
// listed. Ask before Upsert.
func (p *Panel) IsNewFailure(n server.NotificationDTO) bool {
	return n.Severity == "error" && isUnread(n) && n.Count > p.items[n.ID].Count
}

// insertOrdered keeps the cursor on the same notification. Otherwise open or toggle
// read would hit the neighbour that slid under it.
func (p *Panel) insertOrdered(id string) {
	idx := sort.Search(len(p.ordered), func(i int) bool { return p.ordered[i] < id })
	p.ordered = slices.Insert(p.ordered, idx, id)
	// The first item lands under the cursor rather than pushing it past the end.
	if len(p.ordered) > 1 && idx <= p.cursor {
		p.cursor++
	}
}

func (p *Panel) CursorToTop() {
	p.cursor = 0
	p.rebuildContent()
	p.ensureCursorVisible()
}

func (p *Panel) MoveCursor(delta int) bool {
	if len(p.ordered) == 0 {
		return false
	}
	next := min(max(p.cursor+delta, 0), len(p.ordered)-1)
	if next == p.cursor {
		return false
	}
	p.cursor = next
	p.rebuildContent()
	p.ensureCursorVisible()
	return true
}

// BumpBoundaryFlash shows that a key was received though the cursor couldn't move.
// Callers schedule ScheduleFlashClear for the repaint.
func (p *Panel) BumpBoundaryFlash() {
	if len(p.ordered) == 0 {
		return
	}
	p.flashCursorUntil = time.Now().Add(boundaryFlashDuration)
	p.rebuildContent()
}

// ClearBoundaryFlash does nothing while a later keypress has extended the flash.
func (p *Panel) ClearBoundaryFlash() {
	if p.flashCursorUntil.IsZero() {
		return
	}
	if time.Now().Before(p.flashCursorUntil) {
		return
	}
	p.flashCursorUntil = time.Time{}
	p.rebuildContent()
}

func (p *Panel) flashActive() bool {
	return !p.flashCursorUntil.IsZero() && time.Now().Before(p.flashCursorUntil)
}

func ScheduleFlashClear() tea.Cmd {
	return tea.Tick(boundaryFlashDuration, func(time.Time) tea.Msg {
		return uikit.NotificationBoundaryFlashClearedMsg{}
	})
}

// SelectAt takes y relative to the page, title band included.
func (p *Panel) SelectAt(y int) bool {
	line := y - uikit.TitleBandHeight
	if line < 0 || len(p.ordered) == 0 {
		return false
	}
	i, found := slices.BinarySearch(p.starts, line+p.viewport.YOffset())
	if !found {
		i--
	}
	if i < 0 || i >= len(p.ordered) || line+p.viewport.YOffset() >= p.rowEnd(i) {
		return false
	}
	p.cursor = i
	p.rebuildContent()
	return true
}

func (p *Panel) Selected() *server.NotificationDTO {
	if p.cursor < 0 || p.cursor >= len(p.ordered) {
		return nil
	}
	n := p.items[p.ordered[p.cursor]]
	return &n
}

// SetUnread ignores negative values, the server's "query failed" sentinel, so the
// badge keeps the last good count.
func (p *Panel) SetUnread(n int) {
	if n < 0 {
		return
	}
	p.unread = n
	p.rebuildContent()
}

func (p *Panel) LoadHistorical(items []server.NotificationDTO) bool {
	changed := false
	for _, n := range items {
		if _, existed := p.items[n.ID]; existed || n.ID == "" {
			continue
		}
		p.items[n.ID] = n
		p.insertOrdered(n.ID)
		changed = true
	}
	if changed {
		p.rebuildContent()
		p.ensureCursorVisible()
	}
	return changed
}

// SyncHistorical refreshes the panel after a reconnect. Known rows are updated too,
// so read state and coalesced counts catch up.
func (p *Panel) SyncHistorical(items []server.NotificationDTO) bool {
	changed := false
	for _, n := range items {
		if p.Upsert(n) {
			changed = true
		}
	}
	return changed
}

// RefreshLabels keeps relative times ("5m ago") ticking without a live event.
func (p *Panel) RefreshLabels() { p.rebuildContent() }

// MarkReadLocal reports whether the row changed. The badge waits for the next
// event.
func (p *Panel) MarkReadLocal(id string, at time.Time) bool {
	n, ok := p.items[id]
	if !ok || n.ReadAt != nil {
		return false
	}
	stamp := at
	n.ReadAt = &stamp
	p.items[id] = n
	p.rebuildContent()
	return true
}

// MarkAllReadLocal also zeroes the badge; the next unread-count event corrects it.
func (p *Panel) MarkAllReadLocal(at time.Time) bool {
	changed := false
	for id, n := range p.items {
		if n.ReadAt != nil {
			continue
		}
		stamp := at
		n.ReadAt = &stamp
		p.items[id] = n
		changed = true
	}
	if p.unread != 0 {
		p.unread = 0
		changed = true
	}
	if changed {
		p.rebuildContent()
	}
	return changed
}

// MarkUnreadLocal reports whether the row changed. The badge waits for the next
// event.
func (p *Panel) MarkUnreadLocal(id string) bool {
	n, ok := p.items[id]
	if !ok || n.ReadAt == nil {
		return false
	}
	n.ReadAt = nil
	p.items[id] = n
	p.rebuildContent()
	return true
}

// UnreadIDsForRun is used to mark a run's notifications read when its exec view
// opens.
func (p *Panel) UnreadIDsForRun(runID string) []string {
	if runID == "" {
		return nil
	}
	var out []string
	for id, n := range p.items {
		if n.RunID == runID && n.ReadAt == nil {
			out = append(out, id)
		}
	}
	return out
}

func (p *Panel) SetSize(w, h int) {
	p.width = max(w, 0)
	p.viewport.SetWidth(max(p.width, 1))
	p.viewport.SetHeight(max(h-uikit.TitleBandHeight, 1))
	p.rebuildContent()
	p.ensureCursorVisible()
}

func (p *Panel) UnreadItems() []server.NotificationDTO {
	var out []server.NotificationDTO
	for _, id := range p.ordered {
		if n := p.items[id]; isUnread(n) {
			out = append(out, n)
		}
	}
	return out
}

// Badge is the unread count and the colour of the most severe unread notification,
// nil when none is unread.
func (p *Panel) Badge() (unread int, c color.Color) {
	if p.unread == 0 {
		return 0, nil
	}
	worst := ""
	for _, n := range p.items {
		if isUnread(n) && severityRank(n.Severity) > severityRank(worst) {
			worst = n.Severity
		}
	}
	return p.unread, uikit.SeverityColor(worst)
}

func severityRank(severity string) int {
	switch severity {
	case "error":
		return 3
	case "warn":
		return 2
	case "":
		return 0
	}
	return 1
}

func (p *Panel) View() string {
	return uikit.TitleBand(p.width, "Notifications", p.headerDetail()) + "\n" + p.viewport.View()
}

func (p *Panel) headerDetail() string {
	switch {
	case p.unread > 0:
		return fmt.Sprintf("%d unread", p.unread)
	case len(p.ordered) > 0:
		return "all read"
	}
	return ""
}

func (p *Panel) rebuildContent() {
	w := p.viewport.Width()
	lines := make([]string, 0, max(len(p.ordered)*2, p.viewport.Height()))
	if len(p.ordered) == 0 {
		hint := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).
			Render("  No notifications yet.")
		lines = append(lines, uikit.PadLine(hint, w, uikit.ColorBg))
	}
	p.starts = p.starts[:0]
	for i, id := range p.ordered {
		p.starts = append(p.starts, len(lines))
		lines = append(lines, p.renderRow(p.items[id], i == p.cursor)...)
	}
	p.starts = append(p.starts, len(lines)) // where the last row ends
	for len(lines) < p.viewport.Height() {
		lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	}
	p.viewport.SetContent(strings.Join(lines, "\n"))
}

// renderRow cuts the body to one line, except on the selected row, which shows it
// whole.
func (p *Panel) renderRow(n server.NotificationDTO, selected bool) []string {
	w := p.viewport.Width()
	bg := uikit.ColorBg
	if selected {
		bg = uikit.ColorBgLight
		if p.flashActive() {
			bg = uikit.ColorCursorRow
		}
	}
	indicator := "    "
	if selected {
		indicator = "  ▸ "
	}
	dot := uikit.OnBg(bg, bg).Render(" ")
	if isUnread(n) {
		dot = uikit.OnBg(bg, uikit.SeverityColor(n.Severity)).Bold(true).Render("●")
	}

	title := uikit.NotificationTitle(n)
	when := uikit.RelativeTime(n.LastOccurredAt, time.Now()) + "  "
	body := n.Body
	if strings.TrimSpace(body) == "" {
		body = n.TaskName
	}

	muted := uikit.OnBg(bg, uikit.ColorTextMuted)
	const textX = 6 // indicator, dot and a space: where title and body start
	titleW := max(w-textX-lipgloss.Width(when)-2, 0)
	left := muted.Render(indicator) + dot + uikit.OnBg(bg, uikit.ColorText).Bold(selected).
		Render(" "+uikit.TruncateToWidth(title, titleW))
	gap := max(w-lipgloss.Width(left)-lipgloss.Width(when), 0)
	first := left + uikit.FillBg(gap, bg) + muted.Render(when)

	textW := max(w-textX-2, 0)
	bodyLines := []string{uikit.TruncateToWidth(strings.Join(strings.Fields(body), " "), textW)}
	if selected {
		bodyLines = wrapBody(body, textW)
	}
	out := []string{uikit.PadLine(first, w, bg)}
	for _, ln := range bodyLines {
		out = append(out, uikit.PadLine(muted.Render(strings.Repeat(" ", textX)+ln), w, bg))
	}
	return out
}

// wrapBody keeps the body's line breaks but drops blank lines.
func wrapBody(body string, w int) []string {
	var out []string
	for _, para := range strings.Split(body, "\n") {
		if para = strings.Join(strings.Fields(para), " "); para != "" {
			out = append(out, strings.Split(ansi.Wrap(para, max(w, 1), ""), "\n")...)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

func (p *Panel) rowEnd(i int) int { return p.starts[i+1] }

// ensureCursorVisible shows the top of a selected row that is taller than the list.
func (p *Panel) ensureCursorVisible() {
	if p.cursor >= len(p.ordered) || len(p.starts) <= p.cursor+1 {
		return
	}
	top := p.viewport.YOffset()
	first, last := p.starts[p.cursor], p.rowEnd(p.cursor)-1
	if bottom := top + p.viewport.Height() - 1; last > bottom {
		p.viewport.SetYOffset(last - p.viewport.Height() + 1)
	}
	if first < p.viewport.YOffset() {
		p.viewport.SetYOffset(first)
	}
}

func isUnread(n server.NotificationDTO) bool { return n.ReadAt == nil }
