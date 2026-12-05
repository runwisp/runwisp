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

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/keys"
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

// Panel is the Notifications page: a header line over a scrollable list.
// Items are tracked by ID so SSE updates mutate in place; the cursor
// highlights one row at a time inside a bubble's viewport. Read state is
// per-item (carried on server.NotificationDTO.ReadAt). The sidebar entry
// shows Badge.
type Panel struct {
	// ReadOnly drops the mark-read hints: the session can't change read state.
	ReadOnly bool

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

// SelectAt moves the cursor to the row on line y of the page (0 is the
// header); false when no notification is there.
func (p *Panel) SelectAt(y int) bool {
	i := y - 1 + p.viewport.YOffset()
	if y < 1 || i >= len(p.ordered) {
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

// SetSize gives the panel its area: the header line plus h-1 rows of list.
func (p *Panel) SetSize(w, h int) {
	p.width = max(w, 0)
	p.viewport.SetWidth(max(p.width, 1))
	p.viewport.SetHeight(max(h-1, 1))
	p.rebuildContent()
	p.ensureCursorVisible()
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
	return p.unread, severityColor(worst)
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

// View renders the header line and the list.
func (p *Panel) View() string {
	return p.renderHeader() + "\n" + p.viewport.View()
}

// countLabel renders the header label. With unread > 0 it includes the count
// in parentheses; with zero unread the parens drop entirely so pressing "r"
// produces visible feedback.
func (p *Panel) countLabel() string {
	if p.unread == 0 {
		return "Notifications"
	}
	return fmt.Sprintf("Notifications (%d)", p.unread)
}

func (p *Panel) renderHeader() string {
	headerL := panelPrefixStyle.Render("  " + p.countLabel())
	// Same notification keybindings as the help bar and overlay (keys package),
	// joined with the panel's own separator so the three never drift.
	hints := []string{keys.Move.Bar}
	if !p.ReadOnly {
		hints = append(hints, keys.NotifRead.Bar, keys.NotifReadAll.Bar)
	}
	hint := strings.Join(append(hints, keys.NotifOpen.Bar), " · ") + "  "
	return joinHeaderLine(headerL, panelHintStyle.Render(hint), p.width)
}

func joinHeaderLine(left, right string, width int) string {
	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	gap := max(width-lw-rw, 1)
	pad := lipgloss.NewStyle().Background(uikit.ColorBgLight).Render(strings.Repeat(" ", gap))
	line := left + pad + right
	if width > 0 {
		line = uikit.PadLine(line, width, uikit.ColorBgLight)
	}
	return line
}

func (p *Panel) rebuildContent() {
	w := p.viewport.Width()
	lines := make([]string, 0, max(len(p.ordered), p.viewport.Height()))
	if len(p.ordered) == 0 {
		hint := uikit.OnBg(uikit.ColorBg, uikit.ColorTextMuted).
			Render("  No notifications yet.")
		lines = append(lines, uikit.PadLine(hint, w, uikit.ColorBg))
	}
	for i, id := range p.ordered {
		n := p.items[id]
		lines = append(lines, p.renderRow(n, i == p.cursor))
	}
	for len(lines) < p.viewport.Height() {
		lines = append(lines, uikit.PadLine("", w, uikit.ColorBg))
	}
	p.viewport.SetContent(strings.Join(lines, "\n"))
}

func (p *Panel) renderRow(n server.NotificationDTO, selected bool) string {
	bg := uikit.ColorBg
	if selected {
		bg = uikit.ColorBgLight
		if p.flashActive() {
			bg = uikit.ColorPrimaryDim
		}
	}
	indicator := "  "
	if selected {
		indicator = "▸ "
	}
	sev := lipgloss.NewStyle().Background(bg).Render(" ")
	if isUnread(n) {
		sev = severityStyle(n.Severity).Background(bg).Render("●")
	}

	title := n.Title
	if title == "" {
		title = n.Kind
	}
	if n.Count > 1 {
		title = fmt.Sprintf("%s ×%d", title, n.Count)
	}
	when := uikit.RelativeTime(n.LastOccurredAt, time.Now())

	indentStyle := uikit.OnBg(bg, uikit.ColorTextMuted)
	titleStyle := uikit.OnBg(bg, uikit.ColorText).Bold(selected)
	whenStyle := uikit.OnBg(bg, uikit.ColorTextMuted)

	line := indentStyle.Render(indicator) + sev + titleStyle.Render(" "+title) + whenStyle.Render("  "+when)
	return uikit.PadLine(line, p.viewport.Width(), bg)
}

func (p *Panel) ensureCursorVisible() {
	top := p.viewport.YOffset()
	bottom := top + p.viewport.Height() - 1
	if p.cursor < top {
		p.viewport.SetYOffset(p.cursor)
	} else if p.cursor > bottom {
		p.viewport.SetYOffset(p.cursor - p.viewport.Height() + 1)
	}
}

func isUnread(n server.NotificationDTO) bool { return n.ReadAt == nil }

var (
	panelPrefixStyle = uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextBright).
				Bold(true)

	panelHintStyle = uikit.OnBg(uikit.ColorBgLight, uikit.ColorTextMuted)
)

func severityStyle(severity string) lipgloss.Style {
	return lipgloss.NewStyle().Background(uikit.ColorBg).Bold(true).Foreground(severityColor(severity))
}

func severityColor(severity string) color.Color {
	switch severity {
	case "error":
		return uikit.ColorError
	case "warn":
		return uikit.ColorWarning
	default:
		return uikit.ColorSuccess
	}
}
