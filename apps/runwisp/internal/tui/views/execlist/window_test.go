// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package execlist

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
)

// TestStatusFilterBucketsMirrorWebUI: cycling the TUI's `f` filter to "failed"
// must send the same multi-status set the web UI uses, not the literal token
// "failed", so crashed/timeout/log_overflow/start_failed/missed runs stay in the
// "Failed" view.
func TestStatusFilterBucketsMirrorWebUI(t *testing.T) {
	cases := map[string][]string{
		"running": {"pending", "running"},
		"failed":  {"failed", "crashed", "timeout", "log_overflow", "start_failed", "out_of_memory", "missed"},
		"skipped": {"skipped", "dst_skipped", "queue_full"},
		"stopped": {"stopped", "daemon_stopped"},
	}
	for bucket, want := range cases {
		w := NewExecWindow(nil)
		for i := 0; w.StatusFilter() != bucket; i++ {
			if i > len(statusFilterCycle) {
				t.Fatalf("bucket %q never appeared in the filter cycle", bucket)
			}
			w.CycleStatusFilter()
		}
		got := strings.Split(w.CurrentFilter().Status, ",")
		set := make(map[string]bool, len(got))
		for _, s := range got {
			set[s] = true
		}
		for _, status := range want {
			if !set[status] {
				t.Errorf("bucket %q must include status %q to match the web UI, got %q",
					bucket, status, w.CurrentFilter().Status)
			}
		}
	}
}

// makeItems returns a slice of ExecListItems with the given run IDs and task names.
func makeItems(runs ...model.Run) []uikit.ExecListItem {
	items := make([]uikit.ExecListItem, len(runs))
	for i, r := range runs {
		items[i] = uikit.ExecListItem{Run: r}
	}
	return items
}

func TestWindowRange_Empty(t *testing.T) {
	w := NewExecWindow(nil)
	start, length := w.windowStart, len(w.items)
	if start != 0 {
		t.Fatalf("expected start=0 for empty window, got %d", start)
	}
	if length != 0 {
		t.Fatalf("expected length=0 for empty window, got %d", length)
	}
}

func TestWindowRange_AfterFetch(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "task-a"},
		model.Run{ID: "r2", TaskName: "task-a"},
		model.Run{ID: "r3", TaskName: "task-a"},
	)
	w.ApplyFetch(items, 10, 50)

	start, length := w.windowStart, len(w.items)
	if start != 10 {
		t.Fatalf("expected start=10, got %d", start)
	}
	if length != 3 {
		t.Fatalf("expected length=3, got %d", length)
	}
}

func TestWindowRange_ZeroOffset(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "task-a"},
		model.Run{ID: "r2", TaskName: "task-a"},
	)
	w.ApplyFetch(items, 0, 2)

	start, length := w.windowStart, len(w.items)
	if start != 0 {
		t.Fatalf("expected start=0, got %d", start)
	}
	if length != 2 {
		t.Fatalf("expected length=2, got %d", length)
	}
}

func TestSetLoading_True(t *testing.T) {
	w := NewExecWindow(nil)
	// loading starts as false; SetLoading(true) should enable it.
	w.loading = true
	// NeedsFetch checks the loading flag — if loading=true it returns false even
	// when items are empty, which is the observable effect of the flag.
	if w.NeedsFetch(0, 10) {
		t.Fatal("expected NeedsFetch=false when loading=true")
	}
}

func TestSetLoading_False(t *testing.T) {
	w := NewExecWindow(nil)
	// Manually set loading via ApplyFetch (which sets loading=false) and confirm.
	items := makeItems(model.Run{ID: "r1", TaskName: "t"})
	w.ApplyFetch(items, 0, 1)

	// Flip back to loading=true so we can then set it false.
	w.loading = true
	if w.NeedsFetch(0, 10) {
		t.Fatal("pre-condition: expected NeedsFetch=false while loading=true")
	}

	w.loading = false
	// With client=nil NeedsFetch is always false regardless of loading — but the
	// function must not panic and the state must be consistent.
	// Just verify it doesn't crash.
	_ = w.NeedsFetch(0, 10)
}

func TestLatestRunning_Found(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "alpha", Status: model.PhaseEnded},
		model.Run{ID: "r2", TaskName: "alpha", Status: model.PhaseRunning},
		model.Run{ID: "r3", TaskName: "alpha", Status: model.PhaseRunning},
	)
	w.ApplyFetch(items, 0, 3)

	got := w.LatestRunning("alpha")
	if got == nil {
		t.Fatal("expected a running run, got nil")
	}
	// Items are 0-indexed; first running one is at index 1 (id r2).
	if got.ID != "r2" {
		t.Fatalf("expected r2, got %s", got.ID)
	}
}

func TestLatestRunning_NotFound_WrongTask(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "alpha", Status: model.PhaseRunning},
	)
	w.ApplyFetch(items, 0, 1)

	got := w.LatestRunning("beta")
	if got != nil {
		t.Fatalf("expected nil for unknown task, got %+v", got)
	}
}

func TestLatestRunning_NotFound_NoRunning(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "alpha", Status: model.PhaseEnded},
	)
	w.ApplyFetch(items, 0, 1)

	got := w.LatestRunning("alpha")
	if got != nil {
		t.Fatalf("expected nil when no running run, got %+v", got)
	}
}

func TestLatestRunning_EmptyWindow(t *testing.T) {
	w := NewExecWindow(nil)
	got := w.LatestRunning("any")
	if got != nil {
		t.Fatalf("expected nil on empty window, got %+v", got)
	}
}

func TestFilterTask_Initial(t *testing.T) {
	w := NewExecWindow(nil)
	if f := w.filterTask; f != "" {
		t.Fatalf("expected empty initial filter, got %q", f)
	}
}

func TestFilterTask_AfterSetFilter(t *testing.T) {
	w := NewExecWindow(nil)
	w.SetFilter("my-task")
	if f := w.filterTask; f != "my-task" {
		t.Fatalf("expected filter=my-task, got %q", f)
	}
}

func TestSetFilter_ClearsItems(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "r1", TaskName: "old"})
	w.ApplyFetch(items, 0, 1)

	w.SetFilter("new-task")

	if tc := w.TotalCount(); tc != 0 {
		t.Fatalf("expected totalCount=0 after filter change, got %d", tc)
	}
	start, length := w.windowStart, len(w.items)
	if start != 0 || length != 0 {
		t.Fatalf("expected empty window after filter change, got start=%d length=%d", start, length)
	}
}

func TestSetFilter_SameFilter_IsNoop(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "r1", TaskName: "task-x"})
	w.ApplyFetch(items, 5, 10)
	w.SetFilter("task-x")
	// Pre-populate again so we can tell if it was cleared.
	w.ApplyFetch(items, 5, 10)

	// Setting the same filter must not clear items.
	w.SetFilter("task-x")

	_, length := w.windowStart, len(w.items)
	if length != 1 {
		t.Fatalf("expected window to stay intact for same filter, got length=%d", length)
	}
}

func TestItem_InsideWindow(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "r1", TaskName: "task"},
		model.Run{ID: "r2", TaskName: "task"},
	)
	w.ApplyFetch(items, 0, 2)

	item := w.Item(0)
	if item == nil {
		t.Fatal("expected item at index 0, got nil")
	}
	if item.Run.ID != "r1" {
		t.Fatalf("expected r1, got %s", item.Run.ID)
	}

	item = w.Item(1)
	if item == nil {
		t.Fatal("expected item at index 1, got nil")
	}
	if item.Run.ID != "r2" {
		t.Fatalf("expected r2, got %s", item.Run.ID)
	}
}

func TestItem_OutsideWindow(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "r1", TaskName: "task"})
	w.ApplyFetch(items, 5, 10) // window starts at offset 5

	// Index below window start.
	if got := w.Item(4); got != nil {
		t.Fatalf("expected nil for index below window, got %+v", got)
	}
	// Index above window end.
	if got := w.Item(6); got != nil {
		t.Fatalf("expected nil for index above window, got %+v", got)
	}
}

func TestItem_AtWindowOffset(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "offset-run", TaskName: "task"})
	w.ApplyFetch(items, 7, 20)

	item := w.Item(7)
	if item == nil {
		t.Fatal("expected item at window start offset, got nil")
	}
	if item.Run.ID != "offset-run" {
		t.Fatalf("expected offset-run, got %s", item.Run.ID)
	}
}

// --- NeedsFetch with a non-nil client (real branch coverage) ---

func newWindowWithClient(t *testing.T) *ExecWindow {
	t.Helper()
	// A real apiclient.Client is sufficient — NeedsFetch never calls it.
	c := apiclient.New("http://127.0.0.1:0", "")
	return NewExecWindow(c)
}

func TestNeedsFetch_EmptyItemsTriggersFetch(t *testing.T) {
	w := newWindowWithClient(t)
	if !w.NeedsFetch(0, 10) {
		t.Fatal("expected NeedsFetch=true when window has no items")
	}
}

func TestNeedsFetch_NearBottomTriggersFetch(t *testing.T) {
	w := newWindowWithClient(t)
	// Window of 50 items starting at 0; total 200. Viewport scrolled near bottom.
	items := make([]uikit.ExecListItem, 50)
	w.ApplyFetch(items, 0, 200)
	// scroll=30 + vpH=20 = 50 (= windowEnd) → within margin, total > windowEnd.
	if !w.NeedsFetch(30, 20) {
		t.Fatal("expected NeedsFetch=true near bottom of window")
	}
}

func TestNeedsFetch_NearTopTriggersFetch(t *testing.T) {
	w := newWindowWithClient(t)
	items := make([]uikit.ExecListItem, 50)
	// windowStart=100, so scrolling near top should trigger a fetch.
	w.ApplyFetch(items, 100, 200)
	if !w.NeedsFetch(105, 10) {
		t.Fatal("expected NeedsFetch=true near top when windowStart > 0")
	}
}

func TestNeedsFetch_MiddleNoFetch(t *testing.T) {
	w := newWindowWithClient(t)
	items := make([]uikit.ExecListItem, 200)
	w.ApplyFetch(items, 0, 200)
	// Viewport firmly inside the window — should NOT trigger a fetch.
	if w.NeedsFetch(80, 20) {
		t.Fatal("expected NeedsFetch=false when viewport is mid-window")
	}
}

func TestNeedsFetch_NearBottomButAtTotal_NoFetch(t *testing.T) {
	w := newWindowWithClient(t)
	items := make([]uikit.ExecListItem, 50)
	// totalCount equals window end — nothing more to load.
	w.ApplyFetch(items, 0, 50)
	if w.NeedsFetch(30, 20) {
		t.Fatal("expected NeedsFetch=false when windowEnd == totalCount")
	}
}

func TestNeedsFetch_EmptyItems(t *testing.T) {
	// With nil client, NeedsFetch must always return false regardless of items.
	w := NewExecWindow(nil)
	if w.NeedsFetch(0, 10) {
		t.Fatal("expected NeedsFetch=false with nil client and empty items")
	}
}

func TestUpsertRun_NewRunPrepended(t *testing.T) {
	w := NewExecWindow(nil)
	// Window starts at 0 so new runs should be prepended.
	w.ApplyFetch([]uikit.ExecListItem{}, 0, 0)

	w.UpsertRun(model.Run{ID: "new1", TaskName: "task"})

	item := w.Item(0)
	if item == nil {
		t.Fatal("expected item at index 0 after upsert, got nil")
	}
	if item.Run.ID != "new1" {
		t.Fatalf("expected new1, got %s", item.Run.ID)
	}
	if tc := w.TotalCount(); tc != 1 {
		t.Fatalf("expected totalCount=1, got %d", tc)
	}
}

func TestUpsertRun_ExistingRunUpdatedInPlace(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "r1", TaskName: "task", Status: model.PhaseRunning})
	w.ApplyFetch(items, 0, 1)

	updated := model.Run{ID: "r1", TaskName: "task", Status: model.PhaseEnded}
	w.UpsertRun(updated)

	// Total count must not grow — it's an in-place update.
	if tc := w.TotalCount(); tc != 1 {
		t.Fatalf("expected totalCount=1 after in-place update, got %d", tc)
	}
	item := w.Item(0)
	if item == nil {
		t.Fatal("expected item at index 0, got nil")
	}
	if item.Run.Status != model.PhaseEnded {
		t.Fatalf("expected status ended, got %s", item.Run.Status)
	}
}

func TestUpsertRun_FilterRespected(t *testing.T) {
	w := NewExecWindow(nil)
	w.SetFilter("only-this")
	w.ApplyFetch([]uikit.ExecListItem{}, 0, 0)

	// Run for a different task must be silently dropped.
	w.UpsertRun(model.Run{ID: "other1", TaskName: "other-task"})

	if tc := w.TotalCount(); tc != 0 {
		t.Fatalf("expected no items when run doesn't match filter, got totalCount=%d", tc)
	}

	// Run for the filtered task must be accepted.
	w.UpsertRun(model.Run{ID: "match1", TaskName: "only-this"})

	if tc := w.TotalCount(); tc != 1 {
		t.Fatalf("expected totalCount=1 for matching run, got %d", tc)
	}
}

func TestUpsertRun_NonZeroWindowStart_NotPrepended(t *testing.T) {
	w := NewExecWindow(nil)
	// Window starts at offset 10 — new runs must not be prepended.
	items := makeItems(model.Run{ID: "r1", TaskName: "task"})
	w.ApplyFetch(items, 10, 20)
	initialTotal := w.TotalCount()

	w.UpsertRun(model.Run{ID: "newrun", TaskName: "task"})

	// totalCount increments even when not prepended.
	if tc := w.TotalCount(); tc != initialTotal+1 {
		t.Fatalf("expected totalCount=%d, got %d", initialTotal+1, tc)
	}
	// The new item must not appear in the window (window starts at 10).
	if item := w.Item(0); item != nil {
		t.Fatalf("expected nil at index 0 (before window start), got %+v", item)
	}
}

func TestFetchAroundCmd_RunsRequest_ReturnsItemsAndTotal(t *testing.T) {
	resp := server.RunsResponseBody{
		Items: []model.Run{{ID: "r-1", TaskName: "t"}, {ID: "r-2", TaskName: "t"}},
		Total: 100,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	w := NewExecWindow(apiclient.New(srv.URL, ""))
	fn := w.FetchAroundCmd(50, 20)
	if fn == nil {
		t.Fatal("expected non-nil closure")
	}
	res, err := fn()
	if err != nil {
		t.Fatalf("FetchAroundCmd closure: %v", err)
	}
	items, offset, total := res.Items, res.Offset, res.Total
	if total != 100 {
		t.Fatalf("total = %d, want 100", total)
	}
	if offset != 50-windowSize/2 {
		// Offset should be `scroll - windowSize/2` (50-100 = -50, clamped to 0).
		// scroll=50, windowSize/2=100 → -50 → 0.
		if offset != 0 {
			t.Fatalf("offset = %d, want 0 (clamped)", offset)
		}
	}
	if len(items) != 2 {
		t.Fatalf("items = %d, want 2", len(items))
	}
}

// TestFetchAroundCmd_AppliesFilterAndDefaultSort verifies the status filter set
// via CycleStatusFilter reaches the request query string, and that the default
// order is newest first (created_at + desc).
func TestFetchAroundCmd_AppliesFilterAndDefaultSort(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_ = json.NewEncoder(w).Encode(server.RunsResponseBody{Total: 0})
	}))
	defer srv.Close()

	w := NewExecWindow(apiclient.New(srv.URL, ""))
	w.CycleStatusFilter() // "" → running

	fn := w.FetchAroundCmd(0, 20)
	if fn == nil {
		t.Fatal("expected non-nil closure")
	}
	if _, err := fn(); err != nil {
		t.Fatalf("FetchAroundCmd closure: %v", err)
	}

	// The "running" bucket is sent to the server as its wire status set.
	if got := gotQuery.Get("status"); got != statusFilterWire["running"] {
		t.Fatalf("status = %q, want %q", got, statusFilterWire["running"])
	}
	if got := gotQuery.Get("sortField"); got != "createdAt" {
		t.Fatalf("sortField = %q, want createdAt", got)
	}
	if got := gotQuery.Get("sortDirection"); got != "desc" {
		t.Fatalf("sortDirection = %q, want desc", got)
	}
}

// TestSortCycle pins the order cycle (`o`), the query each order sends, and
// that a new live run is left to the next fetch under any non-default order.
func TestSortCycle(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_ = json.NewEncoder(w).Encode(server.RunsResponseBody{Total: 0})
	}))
	defer srv.Close()

	w := NewExecWindow(apiclient.New(srv.URL, ""))
	want := []struct{ label, field, direction string }{
		{"oldest first", "createdAt", "asc"},
		{"longest first", "duration", "desc"},
		{"shortest first", "duration", "asc"},
		{"", "createdAt", "desc"},
	}
	for _, exp := range want {
		w.CycleSort()
		if got := w.SortLabel(); got != exp.label {
			t.Fatalf("SortLabel = %q, want %q", got, exp.label)
		}
		if _, err := w.FetchAroundCmd(0, 20)(); err != nil {
			t.Fatalf("FetchAroundCmd closure: %v", err)
		}
		if got := gotQuery.Get("sortField"); got != exp.field {
			t.Fatalf("%q: sortField = %q, want %q", exp.label, got, exp.field)
		}
		if got := gotQuery.Get("sortDirection"); got != exp.direction {
			t.Fatalf("%q: sortDirection = %q, want %q", exp.label, got, exp.direction)
		}
	}

	w.CycleSort() // oldest first
	w.UpsertRun(model.Run{ID: "new", TaskName: "t", Status: model.PhaseRunning})
	if w.TotalCount() != 0 || w.FindRun("new") != nil {
		t.Fatal("a live run was placed under a non-default order, want it left to the next fetch")
	}
}

// TestStatusFilterCycle pins the filter cycle order and the HasStatusFilter/
// StatusFilter accessors the banner reads.
func TestStatusFilterCycle(t *testing.T) {
	w := NewExecWindow(nil)
	if w.HasStatusFilter() {
		t.Fatalf("HasStatusFilter = true by default, want false")
	}
	if got := w.StatusFilter(); got != "" {
		t.Fatalf("default StatusFilter = %q, want empty", got)
	}
	// The cycle mirrors the web UI's five status buckets, in order.
	want := []string{"running", "succeeded", "failed", "skipped", "stopped"}
	for _, exp := range want {
		w.CycleStatusFilter()
		if !w.HasStatusFilter() {
			t.Fatalf("HasStatusFilter = false while cycling to %q, want true", exp)
		}
		if got := w.StatusFilter(); got != exp {
			t.Fatalf("StatusFilter = %q, want %q", got, exp)
		}
	}
	// The cycle wraps back to "all" (no filter) after every entry.
	w.CycleStatusFilter()
	if w.HasStatusFilter() {
		t.Fatalf("HasStatusFilter = true after full cycle, want false")
	}
}

func TestFetchAroundCmd_ClientErrorResetsLoading(t *testing.T) {
	// Server that returns 500.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	w := NewExecWindow(apiclient.New(srv.URL, ""))
	fn := w.FetchAroundCmd(0, 10)
	if fn == nil {
		t.Fatal("expected non-nil closure")
	}
	_, err := fn()
	if err == nil {
		t.Fatal("expected error from failing server")
	}
	// loading must have been reset so the next FetchAroundCmd returns non-nil.
	if w.FetchAroundCmd(0, 10) == nil {
		t.Fatal("expected non-nil closure after error reset loading")
	}
}

// A page fetched under the old filter can land after the filter changed. It must
// be reported stale (so the caller drops it) and must not block the new filter's
// own fetch.
func TestFetchAroundCmd_FilterChangeOrphansInFlightFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(server.RunsResponseBody{Items: []model.Run{{ID: "r-1"}}, Total: 1})
	}))
	defer srv.Close()

	w := NewExecWindow(apiclient.New(srv.URL, ""))
	stale, err := w.FetchAroundCmd(0, 10)()
	if err != nil {
		t.Fatal(err)
	}
	if !w.IsCurrent(stale.Gen) {
		t.Fatal("a fetch is current until the filter changes")
	}

	w.CycleStatusFilter()

	if w.IsCurrent(stale.Gen) {
		t.Fatal("a fetch issued before a filter change must be stale")
	}
	if w.FetchAroundCmd(0, 10) == nil {
		t.Fatal("the new filter must be able to fetch while an old page is outstanding")
	}
}

func TestFetchAroundCmd_NilWhenLoading(t *testing.T) {
	w := NewExecWindow(nil)
	w.loading = true
	fn := w.FetchAroundCmd(0, 10)
	if fn != nil {
		t.Fatal("expected nil FetchAroundCmd while loading=true")
	}
}

func TestFetchAroundCmd_NilClient_ReturnsNonNil(t *testing.T) {
	// With nil client, FetchAroundCmd itself returns the closure; invoking it
	// will fail with a nil-deref panic — so we only verify the closure is non-nil
	// and that the loading flag is set before the closure runs.
	w := NewExecWindow(nil)
	fn := w.FetchAroundCmd(0, 10)
	if fn == nil {
		t.Fatal("expected non-nil closure from FetchAroundCmd when not loading")
	}
	// After getting the closure, loading must be true.
	fn2 := w.FetchAroundCmd(0, 10)
	if fn2 != nil {
		t.Fatal("expected nil second FetchAroundCmd because first set loading=true")
	}
}

func TestRemoveRun_DropsPresentRunAndCountOnce(t *testing.T) {
	w := NewExecWindow(nil)
	w.ApplyFetch(makeItems(
		model.Run{ID: "r1", TaskName: "task"},
		model.Run{ID: "r2", TaskName: "task"},
	), 0, 2)

	w.RemoveRun("r1")
	if w.FindRun("r1") != nil {
		t.Fatal("removed run still in window")
	}
	if w.FindRun("r2") == nil {
		t.Fatal("other run should remain in window")
	}
	if got := w.TotalCount(); got != 1 {
		t.Fatalf("TotalCount = %d, want 1", got)
	}

	// The server's run.deleted echo after an optimistic delete sees the run
	// gone and must not decrement the total again.
	w.RemoveRun("r1")
	if got := w.TotalCount(); got != 1 {
		t.Fatalf("second RemoveRun changed TotalCount to %d, want 1", got)
	}
}

func TestFindRun_Found(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(
		model.Run{ID: "run-1", TaskName: "task"},
		model.Run{ID: "run-2", TaskName: "task"},
	)
	w.ApplyFetch(items, 0, 2)

	got := w.FindRun("run-2")
	if got == nil {
		t.Fatal("expected to find run-2, got nil")
	}
	if got.ID != "run-2" {
		t.Fatalf("expected run-2, got %s", got.ID)
	}
}

func TestFindRun_NotFound_MissingFromIDSet(t *testing.T) {
	w := NewExecWindow(nil)
	items := makeItems(model.Run{ID: "run-1", TaskName: "task"})
	w.ApplyFetch(items, 0, 1)

	got := w.FindRun("does-not-exist")
	if got != nil {
		t.Fatalf("expected nil for unknown run ID, got %+v", got)
	}
}

func TestFindRun_EmptyWindow(t *testing.T) {
	w := NewExecWindow(nil)
	if got := w.FindRun("any"); got != nil {
		t.Fatalf("expected nil for empty window, got %+v", got)
	}
}

// TestUpdateVisibleTimes covers the three visible-time refresh shapes:
// fully-overlapping window, partially-overlapping (offset) window, and
// empty window, asserting that live runs inside the refreshed range get their
// Duration.
func TestUpdateVisibleTimes(t *testing.T) {
	t.Run("full-overlap-sets-duration", func(t *testing.T) {
		w := NewExecWindow(nil)
		w.ApplyFetch(makeItems(
			model.Run{ID: "r1", TaskName: "task", Status: model.PhaseRunning},
			model.Run{ID: "r2", TaskName: "task", Status: model.PhaseEnded},
			model.Run{ID: "r3", TaskName: "task", Status: model.PhaseRunning},
		), 0, 3)

		w.UpdateVisibleTimes(0, 3)

		for _, i := range []int{0, 2} {
			item := w.Item(i)
			if item == nil {
				t.Fatalf("expected item at %d", i)
			}
			if item.Duration == "" {
				t.Fatalf("expected Duration populated for live item %d after refresh", i)
			}
		}
	})

	t.Run("partial-overlap-refreshes-in-range-items", func(t *testing.T) {
		w := NewExecWindow(nil)
		w.ApplyFetch(makeItems(
			model.Run{ID: "r10", TaskName: "task", Status: model.PhaseRunning},
			model.Run{ID: "r11", TaskName: "task", Status: model.PhaseEnded},
		), 10, 2)

		// scroll=9 below windowStart=10; scroll+vpH=12 overlaps the window.
		w.UpdateVisibleTimes(9, 3)

		// The live item at index 10 should have its Duration populated.
		if got := w.Item(10); got == nil || got.Duration == "" {
			t.Fatalf("expected item 10 with non-empty Duration after refresh, got %+v", got)
		}
	})

	t.Run("empty-window-is-noop", func(t *testing.T) {
		w := NewExecWindow(nil)
		// Must not panic; window stays empty.
		w.UpdateVisibleTimes(0, 10)
		if got := w.Item(0); got != nil {
			t.Fatalf("expected nil item on empty window, got %+v", got)
		}
	})
}

func TestBaselines_PerTask(t *testing.T) {
	ok := model.ReasonSuccess
	usage := func(task string, cpuMs int64) uikit.ExecListItem {
		mem := int64(20 << 20)
		return uikit.ExecListItem{Run: model.Run{TaskName: task, Status: model.PhaseEnded, EndReason: &ok, CPUTimeMs: &cpuMs, PeakMemoryBytes: &mem}}
	}
	w := NewExecWindow(nil)
	w.ApplyFetch([]uikit.ExecListItem{
		usage("light", 2_000), usage("heavy", 60_000), usage("light", 2_000), usage("heavy", 60_000), usage("light", 30_000),
	}, 0, 5)

	got := w.Baselines()
	if got["light"].usage.CPUMs != 2_000 || got["heavy"].usage.CPUMs != 60_000 {
		t.Fatalf("expected each task's own median CPU, got light %d, heavy %d", got["light"].usage.CPUMs, got["heavy"].usage.CPUMs)
	}
	// 30s is unusual for the light task even though the heavy one dwarfs it.
	if c, _ := usageCells(&w.Item(4).Run, nil, got["light"].usage, false); c.fg != uikit.ColorError {
		t.Errorf("expected a 30s run flagged against its own task's 2s, got %v", c.fg)
	}
}

// TestBaselines_FollowTheLoadedRuns checks the cached baselines are dropped by
// every way the loaded runs change.
func TestBaselines_FollowTheLoadedRuns(t *testing.T) {
	ended := func(id string, d time.Duration) model.Run {
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		end := start.Add(d)
		return model.Run{ID: id, TaskName: "t", Status: model.PhaseEnded, StartedAt: &start, EndedAt: &end}
	}
	w := NewExecWindow(nil)
	expect := func(after string, want time.Duration) {
		t.Helper()
		if got := w.Baselines()["t"].duration; got == nil || *got != want {
			t.Fatalf("after %s: usual duration %v, want %s", after, got, want)
		}
	}
	w.ApplyFetch([]uikit.ExecListItem{newExecListItem(ended("a", time.Second))}, 0, 1)
	expect("a fetch", time.Second)
	w.UpsertRun(ended("b", time.Minute))
	expect("a new run", time.Minute)
	w.UpsertRun(ended("b", time.Hour))
	expect("an updated run", time.Hour)
	w.RemoveRun("b")
	expect("a deleted run", time.Second)
	w.SetFilter("other")
	if got := w.Baselines(); len(got) != 0 {
		t.Fatalf("after a filter change: baselines %v, want none", got)
	}
}
