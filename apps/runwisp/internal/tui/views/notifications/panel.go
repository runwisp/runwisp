// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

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
	// InitialPageSize matches the web UI's PAGE_SIZE so both
	// surfaces hydrate from the same initial slice.
	InitialPageSize = 50

	// boundaryFlashDuration is how long the cursor row pulses with
	// an accent background when a navigation keypress can't move the cursor.
	boundaryFlashDuration = 150 * time.Millisecond
)

// Panel is the Notifications page: a title band over a scrollable list.
// Items are tracked by ID so SSE updates mutate in place; the cursor
// highlights one row at a time inside a bubble's viewport. Read state is
// per-item (carried on server.NotificationDTO.ReadAt). The sidebar entry
// shows Badge.
type Panel struct {
	items   map[string]server.NotificationDTO
	ordered []string // ULIDs DESC

	cursor int // index into `ordered`

	// unread is the server-authoritative count of rows with read_at IS NULL.
	// It is *replaced* (never delta'd) — seeded once at startup from
	// /api/notifications/unread-count and overwritten on every SSE event that
	// carries an unread_count. Local mark-read/unread does NOT touch it; the
	// next SSE event corrects the badge within ~1 round-trip.
	unread int

	// flashCursorUntil paints the cursor row with an accent background until
	// this moment, then reverts. Used as boundary feedback when j/k/arrows
	// can't advance.
	flashCursorUntil time.Time

	viewport viewport.Model
	// starts is each row's first line in the list, from the last rebuild:
	// the selected row is taller, showing its whole body.
	starts []int

	width int
}

func NewPanel() Panel {
	vp := viewport.New(viewport.WithWidth(0), viewport.WithHeight(1))
	// Bubbles' viewport pads visible lines to its Width with unstyled spaces;
	// without a styled background the trailing pad and any blank rows below
	// the content render with the terminal's default colour. Apply uikit.ColorBg so
	// the entire viewport rectangle stays in theme.
	vp.Style = lipgloss.NewStyle().Background(uikit.ColorBg)
	return Panel{
		items:    make(map[string]server.NotificationDTO),
		viewport: vp,
	}
}

// Upsert applies a created/updated SSE event. Returns true when the panel
// changed in a way that warrants a repaint. The unread badge is owned by
// SetUnread (server-driven), not Upsert.
func (p *Panel) Upsert(n server.NotificationDTO) bool {
	if n.ID == "" {
		return false
	}
	prev, existed := p.items[n.ID]
	p.items[n.ID] = n
	changed := false
	if !existed {
		idx := sort.Search(len(p.ordered), func(i int) bool {
			return p.ordered[i] < n.ID
		})
		p.insertOrdered(idx, n.ID)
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

// insertOrdered splices id into p.ordered at idx and keeps the cursor pinned to
// the same notification: an insert at or above the cursor shifts every tracked
// row down by one, so the cursor must move with it or actions (open, toggle
// read) would land on the neighbour that slid under the highlight.
func (p *Panel) insertOrdered(idx int, id string) {
	p.ordered = slices.Insert(p.ordered, idx, id)
	// The first item lands under the cursor rather than pushing it past the end.
	if len(p.ordered) > 1 && idx <= p.cursor {
		p.cursor++
	}
}

// CursorToTop moves the cursor to the newest notification.
func (p *Panel) CursorToTop() {
	p.cursor = 0
	p.rebuildContent()
	p.ensureCursorVisible()
}

// MoveCursor advances the cursor; no-op when empty.
func (p *Panel) MoveCursor(delta int) bool {
	if len(p.ordered) == 0 {
		return false
	}
	next := p.cursor + delta
	if next < 0 {
		next = 0
	} else if next >= len(p.ordered) {
		next = len(p.ordered) - 1
	}
	if next == p.cursor {
		return false
	}
	p.cursor = next
	p.rebuildContent()
	p.ensureCursorVisible()
	return true
}

// BumpBoundaryFlash starts a brief visual pulse on the cursor row to confirm
// that a navigation keypress was received but the cursor was already at a
// boundary (or the list has only one item). Callers schedule a clear-tick so
// the panel repaints once the duration elapses.
func (p *Panel) BumpBoundaryFlash() {
	if len(p.ordered) == 0 {
		return
	}
	p.flashCursorUntil = time.Now().Add(boundaryFlashDuration)
	p.rebuildContent()
}

// ClearBoundaryFlash repaints if the flash window has fully elapsed. Rapid
// repeat keypresses extend flashCursorUntil into the future; the guard keeps
// the most recent flash alive instead of cutting it short.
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

// flashActive reports whether the boundary flash should currently render.
func (p *Panel) flashActive() bool {
	return !p.flashCursorUntil.IsZero() && time.Now().Before(p.flashCursorUntil)
}

// ScheduleFlashClear returns a tea.Cmd that nudges the panel to
// repaint after the flash window elapses.
func ScheduleFlashClear() tea.Cmd {
	return tea.Tick(boundaryFlashDuration, func(time.Time) tea.Msg {
		return uikit.NotificationBoundaryFlashClearedMsg{}
	})
}

// SelectAt moves the cursor to the notification on line y of the page (the
// title band comes first); false when none is there.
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

// Selected returns the currently-highlighted notification or nil.
func (p *Panel) Selected() *server.NotificationDTO {
	if p.cursor < 0 || p.cursor >= len(p.ordered) {
		return nil
	}
	n := p.items[p.ordered[p.cursor]]
	return &n
}

// SetUnread overwrites the badge with the server's authoritative count.
// Called from the startup snapshot and from every SSE event that carries an
// unread_count. Negative values (the server's "query failed" sentinel) are
// ignored so the badge keeps the last known good value.
func (p *Panel) SetUnread(n int) {
	if n < 0 {
		return
	}
	p.unread = n
	p.rebuildContent()
}

// LoadHistorical seeds the panel with the initial page fetched from the REST
// list endpoint at startup.
func (p *Panel) LoadHistorical(items []server.NotificationDTO) bool {
	changed := false
	for _, n := range items {
		if n.ID == "" {
			continue
		}
		if _, existed := p.items[n.ID]; existed {
			continue
		}
		p.items[n.ID] = n
		idx := sort.Search(len(p.ordered), func(i int) bool {
			return p.ordered[i] < n.ID
		})
		p.insertOrdered(idx, n.ID)
		changed = true
	}
	if changed {
		p.rebuildContent()
		p.ensureCursorVisible()
	}
	return changed
}

// SyncHistorical refreshes the panel from a server page after a reconnect:
// unseen rows are inserted and known rows are updated in place, so read state
// and coalesced counts missed while the stream was down catch up.
func (p *Panel) SyncHistorical(items []server.NotificationDTO) bool {
	changed := false
	for _, n := range items {
		if n.ID == "" {
			continue
		}
		if p.Upsert(n) {
			changed = true
		}
	}
	return changed
}

// RefreshLabels rebuilds the cached viewport content so relative time labels
// ("5m ago") tick forward without waiting for an SSE event. Cheap: a
// string-builder pass over the in-memory ordered list.
func (p *Panel) RefreshLabels() { p.rebuildContent() }

// MarkReadLocal stamps a single notification's ReadAt. No-op if the id is
// unknown or the row was already read. The badge does not change here — the
// authoritative count arrives on the next SSE event.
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

// MarkAllReadLocal stamps every still-unread notification's ReadAt and zeroes
// the badge optimistically. Returns true when anything changed. The
// authoritative count is corrected by the next SSE unread-count event.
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

// MarkUnreadLocal clears a single notification's ReadAt. No-op if the id is
// unknown or the row was already unread. The badge does not change here —
// the authoritative count arrives on the next SSE event.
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

// UnreadIDsForRun returns the IDs of all locally-known notifications attached
// to the given run that are still unread. Used to mark them read when the
// operator opens the run's exec view.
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

// SetSize gives the panel its area: the title band, then the list.
func (p *Panel) SetSize(w, h int) {
	p.width = max(w, 0)
	p.viewport.SetWidth(max(p.width, 1))
	p.viewport.SetHeight(max(h-uikit.TitleBandHeight, 1))
	p.rebuildContent()
	p.ensureCursorVisible()
}

// UnreadItems are the loaded notifications not read yet, newest first.
func (p *Panel) UnreadItems() []server.NotificationDTO {
	var out []server.NotificationDTO
	for _, id := range p.ordered {
		if n := p.items[id]; isUnread(n) {
			out = append(out, n)
		}
	}
	return out
}

// Badge is what the sidebar entry shows: the unread count, and the colour of
// the most severe unread notification (nil when none is unread).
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

// View renders the title band and the list.
func (p *Panel) View() string {
	return uikit.TitleBand(p.width, "Notifications", p.headerDetail()) + "\n" + p.viewport.View()
}

// headerDetail is the title band's detail: the unread count, or "all read" so
// marking everything read shows.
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

// renderRow renders a notification: the severity dot (unread only), title and
// age, then the body on one line, cut to fit; the selected row shows the whole
// body, wrapped.
func (p *Panel) renderRow(n server.NotificationDTO, selected bool) []string {
	w := p.viewport.Width()
	bg := uikit.ColorBg
	if selected {
		bg = uikit.ColorBgLight
		if p.flashActive() {
			bg = uikit.ColorPrimaryDim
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

// wrapBody word-wraps a body to w cells, keeping its line breaks and dropping
// blank lines.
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

// rowEnd is the line after row i.
func (p *Panel) rowEnd(i int) int { return p.starts[i+1] }

// ensureCursorVisible scrolls the selected row into view, its top first when
// it is taller than the list.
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
