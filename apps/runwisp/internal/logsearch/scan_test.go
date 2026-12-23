// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logsearch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeLog creates path with the given lines, newline-terminated.
func writeLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanRun_FindsMatchesInOrder(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "a.log")
	writeLog(t, logPath,
		"hello world",
		"connection refused",
		"goodbye",
		"another connection refused",
	)
	m, _ := NewMatcher("connection refused", false, false)
	hits, _, err := ScanRun(context.Background(), RunRef{
		ID:        "01HRUNAAAAAAAAAAAAAAAAAAAA",
		LogPath:   logPath,
		CreatedAt: time.Unix(1700000000, 0),
	}, m, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d", len(hits))
	}
	if hits[0].N != 1 || hits[1].N != 3 {
		t.Fatalf("expected line numbers [1, 3], got [%d, %d]", hits[0].N, hits[1].N)
	}
	if hits[0].TS != time.Unix(1700000000, 0).UnixMilli() {
		t.Fatal("ts should match run.CreatedAt")
	}
}

func TestScanRun_RespectsMaxHits(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "a.log")
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = "foo line"
	}
	writeLog(t, logPath, lines...)
	m, _ := NewMatcher("foo", false, false)
	hits, more, err := ScanRun(context.Background(), RunRef{LogPath: logPath}, m, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 5 {
		t.Fatalf("want 5 hits, got %d", len(hits))
	}
	if !more {
		t.Fatal("expected more=true when hit cap was reached")
	}
}

func TestScanRun_FirstN(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "a.log")
	writeLog(t, logPath, "foo", "foo", "foo")
	m, _ := NewMatcher("foo", false, false)
	hits, _, err := ScanRun(context.Background(), RunRef{LogPath: logPath}, m, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("want 1 hit, got %d", len(hits))
	}
	if hits[0].N != 2 {
		t.Fatalf("want N=2, got %d", hits[0].N)
	}
}

func TestScanTask_NewestFirstAndCursor(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	b := filepath.Join(dir, "b.log")
	writeLog(t, a, "foo line 1", "foo line 2")
	writeLog(t, b, "foo line 3")

	runs := []RunRef{
		// newer first
		{ID: "01HRUNAAAAAAAAAAAAAAAAAAAB", LogPath: b, CreatedAt: time.Unix(2, 0)},
		{ID: "01HRUNAAAAAAAAAAAAAAAAAAAA", LogPath: a, CreatedAt: time.Unix(1, 0)},
	}

	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}
	hits, cur, scanned, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if scanned != 2 {
		t.Fatalf("want scanned=2, got %d", scanned)
	}
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d", len(hits))
	}
	// Sorted newest-first by run TS, ascending line within run.
	if hits[0].RunID != "01HRUNAAAAAAAAAAAAAAAAAAAB" {
		t.Fatalf("want newest run first, got %s", hits[0].RunID)
	}
	if cur == nil {
		t.Fatal("expected cursor since maxHits cut into run A")
	}
	if cur.RunID != "01HRUNAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("cursor should point at run A, got %s", cur.RunID)
	}
}

func TestScanTask_CursorRunGoneScansFromStart(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	writeLog(t, a, "foo", "foo", "foo")
	runs := []RunRef{{ID: "R2", LogPath: a, CreatedAt: time.Unix(2, 0)}}
	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}
	// The cursor names R1 at line 2, but retention deleted R1 before page 2.
	// Its offset must not be applied to R2.
	hits, _, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 10}, "R1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || hits[0].N != 0 {
		t.Fatalf("want all 3 hits of R2 from line 0, got %+v", hits)
	}
}

func TestScanTask_CursorResumes(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	writeLog(t, a, "foo", "foo", "foo", "foo")

	runs := []RunRef{{ID: "R1", LogPath: a, CreatedAt: time.Unix(1, 0)}}
	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}
	hits, cur, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if cur == nil || cur.NextN != hits[1].N+1 {
		t.Fatalf("expected cursor after last consumed line, got %+v", cur)
	}
	// Resume.
	hits2, _, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, cur.RunID, cur.NextN)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits2) != 2 {
		t.Fatalf("resume should produce 2 more hits, got %d", len(hits2))
	}
	// One more resume should yield no hits — the cursor from page 2 may
	// be a false positive when the run ended exactly at maxHits, and the
	// client tolerates the empty page.
	hits3, _, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, "R1", hits2[1].N+1)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits3) != 0 {
		t.Fatalf("expected zero hits after run exhausted, got %d", len(hits3))
	}
}

// TestScanTask_ExactFillAtRunBoundaryEmitsCursor guards the regression where
// the budget filled exactly at a run boundary: earlier code broke out of the
// flatten loop with no cursor, silently dropping the remaining (already
// scanned) runs in the window. The scan must emit a cursor pointing at the
// next run so the client can fetch the dropped hits.
func TestScanTask_ExactFillAtRunBoundaryEmitsCursor(t *testing.T) {
	dir := t.TempDir()
	b := filepath.Join(dir, "b.log")
	a := filepath.Join(dir, "a.log")
	c := filepath.Join(dir, "c.log")
	// B and A each contribute exactly one hit, filling maxHits=2 at A's
	// boundary (both more=false). C is still pending in the window and holds
	// matches. Old code broke out with no cursor, silently dropping C.
	writeLog(t, b, "foo b1", "skip")
	writeLog(t, a, "foo a1", "skip")
	writeLog(t, c, "foo c1", "foo c2")

	runs := []RunRef{
		{ID: "01HRUNAAAAAAAAAAAAAAAAAAAC", LogPath: b, CreatedAt: time.Unix(3, 0)},
		{ID: "01HRUNAAAAAAAAAAAAAAAAAAAB", LogPath: a, CreatedAt: time.Unix(2, 0)},
		{ID: "01HRUNAAAAAAAAAAAAAAAAAAAA", LogPath: c, CreatedAt: time.Unix(1, 0)},
	}
	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}

	hits, cur, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d", len(hits))
	}
	if cur == nil {
		t.Fatal("expected a cursor: run C was scanned but not emitted")
	}
	if cur.RunID != "01HRUNAAAAAAAAAAAAAAAAAAAA" || cur.NextN != 0 {
		t.Fatalf("cursor should resume run C from line 0, got %+v", cur)
	}

	// Resuming from that cursor must yield run C's hits.
	hits2, _, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 2}, cur.RunID, cur.NextN)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits2) != 2 || hits2[0].RunID != "01HRUNAAAAAAAAAAAAAAAAAAAA" {
		t.Fatalf("resume should return run C's 2 hits, got %d", len(hits2))
	}
}

// TestScanPending_SharedBudgetSkipsLaterRuns guards the fix for the
// "scan everything then discard" bug: scanPending used to hand every pending
// run the full per-request maxHits independently, so a task with many
// match-heavy runs scanned up to (numRuns * maxHits) hits only for
// flattenResults to throw most of them away. Runs now share a decrementing
// budget, so a run that can only start once an earlier one has already
// satisfied maxHits is skipped instead of re-scanning a full budget's worth.
func TestScanPending_SharedBudgetSkipsLaterRuns(t *testing.T) {
	dir := t.TempDir()
	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}

	// Every run has far more than maxHits matching lines, so whichever run
	// completes first satisfies the whole budget on its own.
	const numRuns = 6
	const maxHits = 5
	pending := make([]RunRef, numRuns)
	for i := range pending {
		lines := make([]string, 30)
		for j := range lines {
			lines[j] = "foo line"
		}
		path := filepath.Join(dir, fmt.Sprintf("run%d.log", i))
		writeLog(t, path, lines...)
		pending[i] = RunRef{ID: fmt.Sprintf("R%d", i), LogPath: path, CreatedAt: time.Unix(int64(i), 0)}
	}

	results, _, err := scanPending(context.Background(), pending, factory, maxHits, false, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Runs beyond ScanWorkers cannot start until an earlier run has released
	// a worker slot by completing — and completing means it already found
	// hits against the shared budget (given every file matches far more than
	// maxHits lines). So they must be skipped outright, not independently
	// re-scanned up to the full maxHits.
	for i := ScanWorkers; i < numRuns; i++ {
		if len(results[i].hits) != 0 || results[i].more {
			t.Fatalf("run %d: expected to be skipped once the shared budget was exhausted, got %+v", i, results[i])
		}
	}

	// The shared budget bounds total scanning effort: at most ScanWorkers
	// goroutines can start before any of them has recorded its hits, so the
	// sum of hits actually found can never exceed ScanWorkers*maxHits. The
	// pre-fix code (full maxHits handed to every one of the 6 runs
	// independently) would total up to numRuns*maxHits = 30.
	var total int
	for _, r := range results {
		total += len(r.hits)
	}
	if total > ScanWorkers*maxHits {
		t.Fatalf("want total hits <= %d (shared budget), got %d", ScanWorkers*maxHits, total)
	}
}

func TestScanTask_CancelMidScan(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	lines := make([]string, 10000)
	for i := range lines {
		lines[i] = "foo"
	}
	writeLog(t, a, lines...)
	runs := []RunRef{{ID: "R1", LogPath: a, CreatedAt: time.Unix(1, 0)}}
	factory := func() Matcher {
		m, _ := NewMatcher("foo", false, false)
		return m
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, err := ScanTask(ctx, runs, factory, ScanOpts{MaxHits: 1000}, "", 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// A page ending on a line-0 hit must advance: the cursor names the next line to
// scan, so it can never collide with "start from line 0".
func TestScanTask_CursorAdvancesPastLineZeroHit(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.log")
	writeLog(t, a, "hit0", "hit1", "hit2")

	runs := []RunRef{{ID: "R1", LogPath: a, CreatedAt: time.Unix(1, 0)}}
	factory := func() Matcher {
		m, _ := NewMatcher("hit", false, false)
		return m
	}
	var got []string
	runID, nextN := "", int64(0)
	for page := 0; page < 5; page++ {
		hits, cur, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 1}, runID, nextN)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			got = append(got, h.Text)
		}
		if cur == nil {
			break
		}
		runID, nextN = cur.RunID, cur.NextN
	}
	if want := []string{"hit0", "hit1", "hit2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paging with MaxHits=1: want %v, got %v", want, got)
	}
}

func TestScanRun_MatchesTextSplitByColourCodes(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "a.log")
	writeLog(t, logPath, "plain", "\x1b[31merror\x1b[0m: boom")
	m, _ := NewMatcher("error: boom", false, false)
	hits, _, err := ScanRun(context.Background(), RunRef{ID: "r", LogPath: logPath}, m, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].N != 1 {
		t.Fatalf("want one hit on line 1, got %+v", hits)
	}
	if hits[0].Text != "\x1b[31merror\x1b[0m: boom" {
		t.Fatalf("hit text should keep its colour codes, got %q", hits[0].Text)
	}
}

// One chatty run used to fill a whole page, hiding the older runs that matched.
func TestScanTask_FirstPerRun(t *testing.T) {
	dir := t.TempDir()
	runs := make([]RunRef, 6)
	for i := range runs {
		runs[i] = RunRef{ID: fmt.Sprintf("run-%d", i), LogPath: filepath.Join(dir, fmt.Sprintf("%d.log", i))}
		writeLog(t, runs[i].LogPath, "quiet", "foo", "foo", "foo")
	}
	factory := func() Matcher { m, _ := NewMatcher("foo", false, false); return m }

	var got []string
	after := ""
	for range runs {
		hits, cursor, _, err := ScanTask(context.Background(), runs, factory, ScanOpts{MaxHits: 4, FirstPerRun: true}, after, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			if h.N != 1 {
				t.Errorf("%s: want its first match (line 1), got %d", h.RunID, h.N)
			}
			got = append(got, h.RunID)
		}
		if cursor == nil {
			break
		}
		after = cursor.RunID
	}
	if want := []string{"run-0", "run-1", "run-2", "run-3", "run-4", "run-5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("want each run once %v, got %v", want, got)
	}
}
