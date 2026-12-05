// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package notifications

import (
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

func unreadNotification(id, sev string, occurredAt time.Time, title string) server.NotificationDTO {
	return server.NotificationDTO{
		ID:             id,
		Severity:       sev,
		Count:          1,
		LastOccurredAt: occurredAt,
		Title:          title,
	}
}

func readNotification(id, sev string, occurredAt time.Time, title string) server.NotificationDTO {
	stamp := occurredAt
	n := unreadNotification(id, sev, occurredAt, title)
	n.ReadAt = &stamp
	return n
}

func TestNotificationsPanel_UpsertNew(t *testing.T) {
	p := NewPanel()

	changed := p.Upsert(unreadNotification("01HX", "error", time.Now(), "backup-db failed"))
	if !changed {
		t.Fatal("expected first upsert to mark the panel changed")
	}
	if len(p.items) != 1 {
		t.Fatalf("Total: want 1, got %d", len(p.items))
	}
	// The badge is server-driven (SetUnread); Upsert alone never touches it.
	if p.unread != 0 {
		t.Fatalf("Upsert must not mutate the badge; got %d", p.unread)
	}
}

func TestNotificationsPanel_UpsertSameTimestampNoOp(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	n := unreadNotification("x", "info", now, "t")
	if !p.Upsert(n) {
		t.Fatal("first upsert should change panel")
	}
	if p.Upsert(n) {
		t.Fatal("identical re-upsert should be a no-op")
	}
}

// TestNotificationsPanel_CursorTracksInsert guards M4: when a notification
// streams in above the cursor, the cursor must
// follow the item it was pointing at so open/toggle-read act on the right row.
func TestNotificationsPanel_CursorTracksInsert(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	p.Upsert(unreadNotification("01A", "info", now, "a"))
	p.Upsert(unreadNotification("01B", "info", now, "b"))
	p.Upsert(unreadNotification("01C", "info", now, "c"))

	p.CursorToTop() // expand; cursor 0 → highest ULID "01C"
	if !p.MoveCursor(1) {
		t.Fatal("expected cursor to move to the second row")
	}
	if sel := p.Selected(); sel == nil || sel.ID != "01B" {
		t.Fatalf("precondition: cursor should highlight 01B, got %v", sel)
	}

	// A newer notification (highest ULID) inserts at index 0, above the cursor.
	p.Upsert(unreadNotification("01Z", "warn", now, "z"))
	if sel := p.Selected(); sel == nil || sel.ID != "01B" {
		t.Fatalf("cursor should still track 01B after insert above it, got %v", sel)
	}
}

func TestNotificationsPanel_OrderedDescending(t *testing.T) {
	p := NewPanel()
	now := time.Now()

	p.Upsert(unreadNotification("01AAAA", "info", now.Add(-time.Hour), "old"))
	p.Upsert(unreadNotification("01ZZZZ", "warn", now, "new"))

	p.CursorToTop()
	if got := p.Selected(); got == nil || got.ID != "01ZZZZ" {
		t.Fatalf("Selected on first toggle should be the higher ULID; got %v", got)
	}
}

func TestNotificationsPanel_EmptySaysSo(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	if got := p.View(); !strings.Contains(got, "No notifications yet.") {
		t.Fatalf("expected the empty-state line, got %q", got)
	}
}

func TestNotificationsPanel_UpsertCoalesceRepaints(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	p.Upsert(unreadNotification("x", "warn", now, "t"))
	updated := unreadNotification("x", "warn", now.Add(time.Minute), "t")
	updated.Count = 4
	if !p.Upsert(updated) {
		t.Fatal("upserting an updated count should mark the panel changed")
	}
	if len(p.items) != 1 {
		t.Fatalf("coalesced upsert must not duplicate the row; Total = %d", len(p.items))
	}
}

func TestNotificationsPanel_ViewFillsHeight(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 12)
	p.Upsert(unreadNotification("01H1", "error", time.Now(), "boom"))

	view := p.View()
	if !strings.Contains(view, "boom") {
		t.Errorf("view should include item title; got %q", view)
	}
	if got := strings.Count(view, "\n") + 1; got != 12 {
		t.Errorf("view should be 12 lines, got %d", got)
	}
}

func TestNotificationsPanel_Badge(t *testing.T) {
	p := NewPanel()
	if n, c := p.Badge(); n != 0 || c != nil {
		t.Fatalf("no unread: want (0, nil), got (%d, %v)", n, c)
	}
	now := time.Now()
	p.Upsert(unreadNotification("01A", "info", now, "a"))
	p.Upsert(unreadNotification("01B", "warn", now, "b"))
	p.Upsert(readNotification("01C", "error", now, "c"))
	p.SetUnread(2)
	// The read error doesn't count: the dot takes the worst unread severity.
	if n, c := p.Badge(); n != 2 || c != uikit.ColorWarning {
		t.Fatalf("want (2, warning), got (%d, %v)", n, c)
	}
}

func TestNotificationsPanel_SelectAt(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	now := time.Now()
	p.Upsert(unreadNotification("01A", "info", now, "a"))
	p.Upsert(unreadNotification("01B", "info", now, "b"))
	p.CursorToTop()
	if p.SelectAt(0) {
		t.Fatal("the header line holds no notification")
	}
	if !p.SelectAt(2) || p.Selected().ID != "01A" {
		t.Fatalf("line 2 is the second row, 01A; got %v", p.Selected())
	}
	if p.SelectAt(3) {
		t.Fatal("below the last row holds no notification")
	}
}

func TestNotificationsPanel_MoveCursorBounded(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	now := time.Now()
	p.Upsert(unreadNotification("01A", "info", now.Add(-2*time.Hour), "first"))
	p.Upsert(unreadNotification("01B", "warn", now.Add(-time.Hour), "second"))
	p.Upsert(unreadNotification("01C", "error", now, "third"))

	p.CursorToTop()
	if got := p.Selected(); got == nil || got.ID != "01C" {
		t.Fatalf("initial selection should be the newest item; got %v", got)
	}
	if !p.MoveCursor(1) {
		t.Fatal("MoveCursor down should advance")
	}
	if got := p.Selected(); got == nil || got.ID != "01B" {
		t.Fatalf("after one down: want 01B, got %v", got)
	}
	// Move past the bottom — capped at the last item.
	p.MoveCursor(99)
	if got := p.Selected(); got == nil || got.ID != "01A" {
		t.Fatalf("MoveCursor should clamp to the last item; got %v", got)
	}
	// Move past the top — capped at the first item.
	p.MoveCursor(-99)
	if got := p.Selected(); got == nil || got.ID != "01C" {
		t.Fatalf("MoveCursor should clamp to the first item; got %v", got)
	}
}

func TestNotificationsPanel_MarkReadLocalFlipsReadAt(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	p.Upsert(unreadNotification("x", "warn", now, "t"))
	p.SetUnread(3) // server-driven badge unaffected by local action
	if !p.MarkReadLocal("x", now) {
		t.Fatal("MarkReadLocal on a known unread row must succeed")
	}
	p.CursorToTop()
	if got := p.Selected(); got == nil || got.ReadAt == nil {
		t.Fatalf("MarkReadLocal must stamp ReadAt on the row; got %+v", got)
	}
	if p.unread != 3 {
		t.Fatalf("MarkReadLocal must not touch the badge; want 3, got %d", p.unread)
	}
	// Idempotent: re-marking is a no-op.
	if p.MarkReadLocal("x", now) {
		t.Fatal("MarkReadLocal on an already-read row must be a no-op")
	}
}

func TestNotificationsPanel_MarkUnreadLocalClearsReadAt(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	p.Upsert(readNotification("x", "warn", now, "t"))
	p.SetUnread(0)
	if !p.MarkUnreadLocal("x") {
		t.Fatal("MarkUnreadLocal on a read row must succeed")
	}
	p.CursorToTop()
	if got := p.Selected(); got == nil || got.ReadAt != nil {
		t.Fatalf("MarkUnreadLocal must clear ReadAt on the row; got %+v", got)
	}
	if p.unread != 0 {
		t.Fatalf("MarkUnreadLocal must not touch the badge; want 0, got %d", p.unread)
	}
}

func TestNotificationsPanel_MarkAllReadLocal(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	p.Upsert(unreadNotification("a", "warn", now, "a"))
	p.Upsert(unreadNotification("b", "error", now, "b"))
	p.Upsert(readNotification("c", "info", now, "c"))
	p.SetUnread(2)

	if !p.MarkAllReadLocal(now) {
		t.Fatal("MarkAllReadLocal must report a change when unread rows exist")
	}
	// Every row now carries a ReadAt and the badge is zeroed optimistically.
	if p.unread != 0 {
		t.Fatalf("MarkAllReadLocal must zero the badge; got %d", p.unread)
	}

	// Idempotent: a second sweep with everything already read changes nothing.
	if p.MarkAllReadLocal(now) {
		t.Fatal("MarkAllReadLocal on an all-read panel must be a no-op")
	}
}

func TestNotificationsPanel_SetUnread(t *testing.T) {
	p := NewPanel()
	p.SetUnread(7)
	if p.unread != 7 {
		t.Fatalf("SetUnread: want 7, got %d", p.unread)
	}
	// Negative values are the "server query failed" sentinel; the badge must
	// keep its last known good value rather than drift to a wrong number.
	p.SetUnread(-1)
	if p.unread != 7 {
		t.Fatalf("negative SetUnread must be ignored; got %d", p.unread)
	}
}

// TestNotificationsPanel_BadgeIsServerAuthoritative locks in the regression
// fix: a stream of SSE upserts (created/updated) plus local mark-read/unread
// must never make the badge drift away from the server's last-shipped count.
func TestNotificationsPanel_BadgeIsServerAuthoritative(t *testing.T) {
	p := NewPanel()
	now := time.Now()

	p.SetUnread(5)
	p.Upsert(unreadNotification("01A", "warn", now, "a"))
	p.Upsert(unreadNotification("01B", "warn", now, "b"))
	p.MarkReadLocal("01A", now)
	p.MarkUnreadLocal("01A")
	if p.unread != 5 {
		t.Fatalf("upsert + mark-read/unread must not move the badge; want 5, got %d", p.unread)
	}

	// Server sends the post-mutation count → badge updates exactly once.
	p.SetUnread(4)
	if p.unread != 4 {
		t.Fatalf("SetUnread must replace the badge; want 4, got %d", p.unread)
	}
}

func TestNotificationsPanel_LoadHistoricalDoesNotTouchUnread(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	items := []server.NotificationDTO{
		readNotification("01A", "info", now.Add(-time.Hour), "old-read"),
		unreadNotification("01B", "warn", now, "new-unread"),
	}
	if !p.LoadHistorical(items) {
		t.Fatal("LoadHistorical with new items should mark the panel changed")
	}
	if len(p.items) != 2 {
		t.Fatalf("Total after LoadHistorical: want 2, got %d", len(p.items))
	}
	// Badge is server-authoritative via SetUnread; LoadHistorical only
	// hydrates the items map.
	if p.unread != 0 {
		t.Fatalf("LoadHistorical must not touch unread; got %d", p.unread)
	}

	// Re-loading the same items is a no-op.
	if p.LoadHistorical(items) {
		t.Fatal("LoadHistorical with already-known items should be a no-op")
	}

	// Ordered DESC by ID: newest selected first.
	p.CursorToTop()
	if got := p.Selected(); got == nil || got.ID != "01B" {
		t.Fatalf("Selected should be highest ULID; got %v", got)
	}
}

func TestNotificationsPanel_UnreadIDsForRun(t *testing.T) {
	p := NewPanel()
	now := time.Now()
	a := unreadNotification("01A", "error", now, "fail-1")
	a.RunID = "run-1"
	b := unreadNotification("01B", "error", now, "fail-1-again")
	b.RunID = "run-1"
	c := readNotification("01C", "error", now, "old-fail")
	c.RunID = "run-1"
	d := unreadNotification("01D", "error", now, "other-run")
	d.RunID = "run-2"
	p.Upsert(a)
	p.Upsert(b)
	p.Upsert(c)
	p.Upsert(d)

	got := p.UnreadIDsForRun("run-1")
	wantSet := map[string]struct{}{"01A": {}, "01B": {}}
	if len(got) != len(wantSet) {
		t.Fatalf("UnreadIDsForRun(run-1): want %d ids, got %d (%v)", len(wantSet), len(got), got)
	}
	for _, id := range got {
		if _, ok := wantSet[id]; !ok {
			t.Errorf("unexpected id in result: %s", id)
		}
	}
	if len(p.UnreadIDsForRun("")) != 0 {
		t.Error("empty runID should yield no ids")
	}
	if len(p.UnreadIDsForRun("run-3")) != 0 {
		t.Error("unknown runID should yield no ids")
	}
}

func TestNotificationsPanel_MoveCursorBoundaryDoesNotMove(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	p.Upsert(unreadNotification("01H1", "error", time.Now(), "only"))
	p.CursorToTop()
	if p.MoveCursor(1) {
		t.Fatal("MoveCursor on a single-item list should be a no-op (no boundary movement)")
	}
	if p.MoveCursor(-1) {
		t.Fatal("MoveCursor up at the top should be a no-op")
	}
}

func TestNotificationsPanel_BumpBoundaryFlashSetsTimestamp(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	p.Upsert(unreadNotification("01H1", "error", time.Now(), "only"))
	p.CursorToTop()

	if p.flashActive() {
		t.Fatal("flash should be inactive before any bump")
	}
	p.BumpBoundaryFlash()
	if !p.flashActive() {
		t.Fatal("flashActive should be true immediately after BumpBoundaryFlash")
	}
	// Wait past the flash window and verify it has elapsed.
	time.Sleep(boundaryFlashDuration + 50*time.Millisecond)
	if p.flashActive() {
		t.Fatal("flashActive should be false after the duration elapses")
	}
	// ClearBoundaryFlash zeroes the timestamp once the window is in the past.
	p.ClearBoundaryFlash()
	if !p.flashCursorUntil.IsZero() {
		t.Fatal("ClearBoundaryFlash should zero flashCursorUntil after the window elapsed")
	}
}

func TestNotificationsPanel_ClearBoundaryFlashIdempotent(t *testing.T) {
	p := NewPanel()
	// Never bumped — clearing must be a safe no-op.
	p.ClearBoundaryFlash()
	if !p.flashCursorUntil.IsZero() {
		t.Fatal("ClearBoundaryFlash without a prior bump must leave the field zeroed")
	}

	p.SetSize(80, 10)
	p.Upsert(unreadNotification("01H1", "error", time.Now(), "only"))
	p.CursorToTop()
	p.BumpBoundaryFlash()
	// Calling Clear while the flash is still in-window must NOT zero the field;
	// rapid repeat keypresses extend it forward and the early Clear-tick is
	// expected to be a no-op so the most recent flash survives.
	p.ClearBoundaryFlash()
	if p.flashCursorUntil.IsZero() {
		t.Fatal("ClearBoundaryFlash inside the flash window must not zero flashCursorUntil")
	}
}

func TestNotificationsPanel_BumpBoundaryFlashNoOpWhenEmpty(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	p.BumpBoundaryFlash()
	if p.flashActive() {
		t.Fatal("BumpBoundaryFlash on an empty panel should not start a flash")
	}
}

func TestNotificationsPanel_CountLabelShowsUnreadCountOnly(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	now := time.Now()
	p.LoadHistorical([]server.NotificationDTO{
		readNotification("01A", "info", now, "first"),
		unreadNotification("01B", "info", now, "second"),
	})
	p.SetUnread(1)
	view := p.View()
	if !strings.Contains(view, "Notifications (1)") {
		t.Errorf("view should show single-number badge; got %q", view)
	}
	if strings.Contains(view, "unread") {
		t.Errorf("view should not contain the word 'unread'; got %q", view)
	}
	// Server emits the post-mutation count via SSE → SetUnread(0) drops the
	// parens entirely so pressing "r" produces visible feedback.
	p.SetUnread(0)
	view = p.View()
	if !strings.Contains(view, "Notifications") {
		t.Errorf("with no unread, the view should still show 'Notifications'; got %q", view)
	}
	if strings.Contains(view, "Notifications (") {
		t.Errorf("with no unread, the view must not show a count badge; got %q", view)
	}
}

func TestNotificationsPanel_ReadItemHidesSeverityDot(t *testing.T) {
	p := NewPanel()
	p.SetSize(80, 10)
	t0 := time.Now()
	p.Upsert(readNotification("01A", "error", t0.Add(-time.Hour), "old"))
	p.Upsert(unreadNotification("01B", "error", t0.Add(time.Hour), "fresh"))
	p.CursorToTop()

	view := p.View()
	if !strings.Contains(view, "fresh") || !strings.Contains(view, "old") {
		t.Fatalf("expected both rows in the view; got %q", view)
	}
	// One ● for the unread row, none for the read row.
	if got := strings.Count(view, "●"); got != 1 {
		t.Errorf("expected exactly one severity dot for the unread row; got %d in %q", got, view)
	}
}

// ─── ScheduleFlashClear ──────────────────────────────────────────────────────

// TestScheduleFlashClear_ReturnsNonNilCmd verifies that ScheduleFlashClear
// returns a non-nil tea.Cmd (the timer that triggers the repaint message).
func TestScheduleFlashClear_ReturnsNonNilCmd(t *testing.T) {
	cmd := ScheduleFlashClear()
	if cmd == nil {
		t.Fatal("ScheduleFlashClear must return a non-nil tea.Cmd")
	}
}

// TestScheduleFlashClear_TickBodyProducesClearMsg drives the tea.Tick callback
// so the closure that emits NotificationBoundaryFlashClearedMsg is executed.
func TestScheduleFlashClear_TickBodyProducesClearMsg(t *testing.T) {
	cmd := ScheduleFlashClear()
	if cmd == nil {
		t.Fatal("ScheduleFlashClear must return a non-nil tea.Cmd")
	}
	msg := cmd()
	if msg == nil {
		t.Fatal("tick body must emit a NotificationBoundaryFlashClearedMsg")
	}
}

// TestNotificationsPanel_SetSizeClampsNegativeToZero exercises the w<0 guard
// inside SetSize so the clamping branch is covered.
func TestNotificationsPanel_SetSizeClampsNegativeToZero(t *testing.T) {
	p := NewPanel()
	p.SetSize(-5, 10)
	if p.width != 0 {
		t.Fatalf("width = %d, want 0", p.width)
	}
}

func TestNotificationsPanel_SelectedNilWhenEmpty(t *testing.T) {
	p := NewPanel()
	if got := p.Selected(); got != nil {
		t.Fatalf("Selected on an empty panel must be nil; got %v", got)
	}
}
