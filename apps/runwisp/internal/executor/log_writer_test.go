// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestOpts(dir string) LogWriterOpts {
	return LogWriterOpts{
		LogPath: filepath.Join(dir, "test.log"),
	}
}

func TestLogWriter_BasicWrite(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	_, err = w.WriteLineEvent("hello", logutil.StreamStdout)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	data, err := os.ReadFile(opts.LogPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), "hello")
	assert.False(t, w.truncated)
	assert.Greater(t, w.totalProduced, int64(0))
}

// TestLogWriter_Close_ReportsSyncFailure is the bug-first regression for
// Close() discarding file.Sync()/metaFile.Sync() errors instead of joining
// them into its return value like every other error in the method. Closing
// w.file out from under the writer makes both its Sync and its own Close
// fail with the same os.ErrClosed — deterministic and portable, unlike
// forcing a genuine fsync failure — so the joined error must report both,
// not just the one from w.file.Close() that was already wired up.
func TestLogWriter_Close_ReportsSyncFailure(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	_, err = w.WriteLineEvent("hello", logutil.StreamStdout)
	require.NoError(t, err)

	require.NoError(t, w.file.Close())

	err = w.Close()
	require.Error(t, err)
	joined, ok := err.(interface{ Unwrap() []error })
	require.True(t, ok, "expected a joined error, got %T: %v", err, err)
	assert.GreaterOrEqual(t, len(joined.Unwrap()), 2,
		"both the Sync and the Close failure on the same file must be reported, not just one")
}

// A full disk during rotation loses the rotation counts readers number lines
// by, so it must be reported. /dev/full opens fine and fails every write.
func TestLogWriter_RotationReportsSidecarWriteFailure(t *testing.T) {
	const full = "/dev/full"
	if _, err := os.Stat(full); err != nil {
		t.Skip("needs /dev/full")
	}
	w, err := NewLogWriter(newTestOpts(t.TempDir()))
	require.NoError(t, err)
	w.metaPath = full

	assert.ErrorIs(t, w.rewriteContainerForRotation(), syscall.ENOSPC)
}

func TestLogWriter_DropNewOverflow(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 100
	opts.Overflow = "drop_new"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	chunk := strings.Repeat("x", 50)
	w.WriteLineEvent(chunk, logutil.StreamStdout)
	w.WriteLineEvent(chunk, logutil.StreamStdout) // should trigger truncation
	w.WriteLineEvent("this should be silently dropped", logutil.StreamStdout)
	require.NoError(t, w.Close())

	assert.True(t, w.truncated)

	data, err := os.ReadFile(opts.LogPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "silently dropped")
	assert.Contains(t, string(data), "SYSTEM")
}

func TestLogWriter_KillOverflow(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 100
	opts.Overflow = "kill"
	killed := false
	opts.Kill = func() { killed = true }
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	chunk := strings.Repeat("x", 110)
	w.WriteLineEvent(chunk, logutil.StreamStdout)
	require.NoError(t, w.Close())

	assert.True(t, killed, "kill overflow must kill the run so it is recorded as log_overflow, not stopped")
	assert.True(t, w.truncated)
}

func TestLogWriter_DropNewDoesNotKill(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 100
	opts.Overflow = "drop_new"
	killed := false
	opts.Kill = func() { killed = true }
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	w.WriteLineEvent(strings.Repeat("x", 110), logutil.StreamStdout)
	require.NoError(t, w.Close())

	assert.False(t, killed, "drop_new keeps the process alive — only kill may kill the run")
}

// TestLogWriter_DiskPressure_DropNew_FiresCallback verifies the disk-pressure
// path on a non-kill policy: log writes silently stop, the task keeps
// running (Kill is NOT called), and OnDiskPressure fires exactly once.
func TestLogWriter_DiskPressure_DropNew_FiresCallback(t *testing.T) {
	dir := t.TempDir()
	opts := newTestOpts(dir)
	opts.LogDir = dir
	opts.Overflow = "drop_new"
	opts.MinFreeDisk = math.MaxInt64 // any free space < this trips the threshold
	killed := false
	opts.Kill = func() { killed = true }
	hits := 0
	var seenFree, seenMin int64
	var seenKilled bool
	opts.OnDiskPressure = func(free, minFree int64, killedTask bool) {
		hits++
		seenFree = free
		seenMin = minFree
		seenKilled = killedTask
	}

	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	w.diskCheckInterval = 1 // probe on every write past the first

	// First write does not trip (currentOffset==0, gap not > interval).
	_, err = w.WriteLineEvent("first line", logutil.StreamStdout)
	require.NoError(t, err)
	// Second write must probe and trip.
	_, err = w.WriteLineEvent("second line — should be dropped", logutil.StreamStdout)
	require.NoError(t, err)
	// Third write also drops, must NOT re-fire callback.
	_, err = w.WriteLineEvent("third line", logutil.StreamStdout)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	assert.False(t, killed, "drop_new policy must not kill the task on disk pressure")
	assert.True(t, w.truncated, "writer must mark the run truncated")
	assert.Equal(t, 1, hits, "OnDiskPressure must fire exactly once per writer")
	assert.False(t, seenKilled, "killedTask=false for drop_new")
	assert.Equal(t, int64(math.MaxInt64), seenMin)
	assert.GreaterOrEqual(t, seenFree, int64(0))

	data, err := os.ReadFile(opts.LogPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "should be dropped")
}

// TestLogWriter_DiskPressure_Kill_KillsRun verifies that disk
// pressure on a kill task actually kills the task (calls Kill),
// reports killedTask=true to OnDiskPressure, and stops further writes.
func TestLogWriter_DiskPressure_Kill_KillsRun(t *testing.T) {
	dir := t.TempDir()
	opts := newTestOpts(dir)
	opts.LogDir = dir
	opts.Overflow = "kill"
	opts.MinFreeDisk = math.MaxInt64
	killed := false
	opts.Kill = func() { killed = true }
	var seenKilled bool
	opts.OnDiskPressure = func(free, minFree int64, killedTask bool) {
		seenKilled = killedTask
	}

	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	w.diskCheckInterval = 1

	_, err = w.WriteLineEvent("first", logutil.StreamStdout)
	require.NoError(t, err)
	_, err = w.WriteLineEvent("trigger", logutil.StreamStdout)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	assert.True(t, killed, "disk-pressure kill must kill the run, same as log_max_size kill, so it "+
		"is recorded as a policy-initiated kill (ReasonLogOverflow) instead of a plain stop")
	assert.True(t, seenKilled, "OnDiskPressure must report killedTask=true")
	assert.True(t, w.truncated)
}

// TestLogWriter_DiskPressure_SurvivesRotation guards the regression where the
// disk-pressure throttle (currentOffset - lastDiskCheck) went permanently
// negative after the first drop_old rotation reset currentOffset without
// resetting lastDiskCheck — silently disabling disk-full protection for the
// rest of the run. Disk space is reported plentiful until the first rotation,
// then critically low; the writer must still detect the low reading afterwards.
func TestLogWriter_DiskPressure_SurvivesRotation(t *testing.T) {
	dir := t.TempDir()
	opts := newTestOpts(dir)
	opts.LogDir = dir
	opts.MaxSize = 1000
	opts.Overflow = "drop_old"
	opts.MinFreeDisk = 1000
	hits := 0
	opts.OnDiskPressure = func(free, minFree int64, killedTask bool) { hits++ }

	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	// A coarse interval (relative to maxSize) is what exposes the bug: the last
	// pre-rotation probe leaves lastDiskCheck near maxSize, so after rotation
	// resets currentOffset the throttle stays un-crossed for the whole next
	// segment unless lastDiskCheck is also reset.
	w.diskCheckInterval = 250
	w.freeDisk = func(string) int64 {
		if w.rotatedLines > 0 {
			return 1 // critically low once we've rotated at least once
		}
		return math.MaxInt64 // plenty of room before the first rotation
	}

	line := strings.Repeat("x", 100) // 101 bytes once formatted
	for i := 0; i < 20; i++ {
		_, err := w.WriteLineEvent(line, logutil.StreamStdout)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())

	assert.Equal(t, 1, hits,
		"disk pressure must still be detected after a rotation reset currentOffset")
}

func TestLogWriter_DropOldRotation(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 200
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	first := strings.Repeat("a", 100)
	w.WriteLineEvent(first, logutil.StreamStdout)

	second := strings.Repeat("b", 100)
	w.WriteLineEvent(second, logutil.StreamStdout)

	third := "latest output"
	w.WriteLineEvent(third, logutil.StreamStdout)
	require.NoError(t, w.Close())

	assert.True(t, w.truncated)

	data, err := os.ReadFile(opts.LogPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), "latest output")
	assert.Contains(t, string(data), "Total process output: 216 B (limit: 200 B).", "a cut log must say so")
	// The rotated-away segment must survive Close(): retention (or a station
	// run's archive upload) deletes it, not the writer.
	_, err = os.Stat(logutil.PrevPath(opts.LogPath))
	assert.NoError(t, err, ".log.prev must survive Close() so it stays viewable/downloadable until retention purges the run")
	// The container should record rotation info.
	meta := logutil.ReadLogMeta(opts.LogPath)
	assert.True(t, meta.Finalized)
	assert.Greater(t, meta.RotatedLines, int64(0))
	assert.Greater(t, meta.RotatedBytes, int64(0))
	assert.Greater(t, meta.FinalLines, int64(0))
}

func TestLogWriter_UnlimitedSize(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 0
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	bigChunk := strings.Repeat("x", 10000)
	for i := 0; i < 10; i++ {
		w.WriteLineEvent(bigChunk, logutil.StreamStdout)
	}
	require.NoError(t, w.Close())

	assert.False(t, w.truncated)
	info, err := os.Stat(opts.LogPath)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(90000))
}

func TestLogWriter_MultipleRotationsMeta(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 300
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	// Write enough to trigger multiple rotations
	line := strings.Repeat("x", 140) // 141 bytes per line once formatted
	for i := 0; i < 20; i++ {
		w.WriteLineEvent(line, logutil.StreamStdout)
	}
	wantPrevStart := w.prevSegmentStart
	require.NoError(t, w.Close())

	assert.True(t, w.truncated)

	meta := logutil.ReadLogMeta(opts.LogPath)
	assert.True(t, meta.Finalized)
	assert.Greater(t, meta.RotatedLines, int64(0), "should have rotated away some lines")
	assert.Greater(t, meta.RotatedBytes, int64(0), "should have rotated away some bytes")
	assert.Greater(t, meta.FinalLines, int64(0), "current file should have lines")

	// Regression: Close()'s finalized meta record must carry PrevStart forward
	// from the last rotation. Sidecar records are last-write-wins, so omitting
	// it there zeroes out the .prev segment's real start line the instant the
	// run ends, corrupting every reader's line numbering for that segment.
	require.Greater(t, wantPrevStart, int64(0), "test must exercise 2+ rotations for PrevStart to be meaningful")
	assert.Equal(t, wantPrevStart, meta.PrevStart, "Close() must preserve PrevStart from the last rotation")

	// Total lines should account for all written lines
	totalLines := meta.RotatedLines + meta.FinalLines
	assert.Greater(t, totalLines, int64(0))

	// The container should exist on disk (hidden).
	_, err = os.Stat(logutil.MetaPath(opts.LogPath))
	assert.NoError(t, err)
}

func TestLogWriter_NoRotationMeta(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	w.WriteLineEvent("line1", logutil.StreamStdout)
	w.WriteLineEvent("line2", logutil.StreamStdout)
	require.NoError(t, w.Close())

	meta := logutil.ReadLogMeta(opts.LogPath)
	assert.True(t, meta.Finalized)
	assert.Equal(t, int64(0), meta.RotatedLines)
	assert.Equal(t, int64(0), meta.RotatedBytes)
	assert.Equal(t, int64(2), meta.FinalLines)
}

func TestReadLogMeta_MissingFile(t *testing.T) {
	meta := logutil.ReadLogMeta("/nonexistent/path.log")
	assert.Equal(t, int64(0), meta.RotatedLines)
	assert.Equal(t, int64(0), meta.RotatedBytes)
	assert.False(t, meta.Finalized)
}

// TestLogWriter_OnlyLogVisibleInListing is the regression guard for the whole
// sidecar-consolidation change: a run that produces an index AND frame history
// must leave exactly one visible file (the `.log`) plus one hidden container in
// the log directory — never the old `.idx`/`.tidx`/`.fhist`/`.meta` clutter.
func TestLogWriter_OnlyLogVisibleInListing(t *testing.T) {
	dir := t.TempDir()
	opts := newTestOpts(dir)
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	require.NoError(t, w.WriteFrameHistory(0, [][]string{{"0%"}, {"100%"}}))
	for i := 0; i < 1100; i++ { // cross the index threshold
		w.WriteLineEvent("line", logutil.StreamStdout)
	}
	require.NoError(t, w.Close())

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var visible, hidden int
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			hidden++
			continue
		}
		visible++
		assert.True(t, strings.HasSuffix(e.Name(), ".log"), "only .log files should be visible, got %s", e.Name())
	}
	assert.Equal(t, 1, visible, "exactly one visible file (the .log)")
	assert.Equal(t, 1, hidden, "exactly one hidden file (the consolidated container)")
}

// TestLogWriter_FramesSurviveRotation pins the run-scoped nature of frame
// history: a frame group recorded before a rotation must still be readable
// after, even though the segment-scoped index resets.
func TestLogWriter_FramesSurviveRotation(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 200
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	require.NoError(t, w.WriteFrameHistory(0, [][]string{{"0%"}, {"50%"}}))

	line := strings.Repeat("x", 100)
	for i := 0; i < 6; i++ { // force at least one rotation
		w.WriteLineEvent(line, logutil.StreamStdout)
	}
	require.NoError(t, w.Close())

	meta := logutil.ReadLogMeta(opts.LogPath)
	require.Greater(t, meta.RotatedLines, int64(0), "test must trigger rotation")

	frames, ok := logutil.ReadFrameHistory(opts.LogPath, 0)
	require.True(t, ok, "frame history must survive rotation")
	assert.Equal(t, [][]string{{"0%"}, {"50%"}}, frames)
}

// --- Timestamp Index Tests ---

// TestLogWriter_ShortRunRecordsNoIndex pins the lazy policy: a run that produces
// fewer than LogIndexInterval lines records no line index in the container (it
// holds only the final metadata record).
func TestLogWriter_ShortRunRecordsNoIndex(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	for i := 0; i < 100; i++ {
		w.WriteLineEvent("line", logutil.StreamStdout)
	}
	require.NoError(t, w.Close())

	sc := logutil.ReadSidecar(opts.LogPath)
	assert.Empty(t, sc.Index, "short run must record no line index")
	assert.True(t, sc.Meta.Finalized, "container still holds the final metadata record")
}

// TestLogWriter_IndexAppearsAtThreshold pins the inverse: once the segment
// crosses LogIndexInterval lines the index records appear with their chunk-0
// backfill entry.
func TestLogWriter_IndexAppearsAtThreshold(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	for i := 0; i < 1100; i++ {
		w.WriteLineEvent("line", logutil.StreamStdout)
	}
	require.NoError(t, w.Close())

	sc := logutil.ReadSidecar(opts.LogPath)
	require.NotEmpty(t, sc.Index, "index must exist once the segment crosses the threshold")
	assert.Equal(t, int64(0), sc.Index[0], "chunk-0 backfill must be at offset 0")
}

// TestLogWriter_WriteLineEvent_MonotonicAcrossRotations is the invariant for
// the line-coordinate world: line N of the output has number N, however often
// the log rotated. A rotation used to take a number of its own, so the numbers
// drifted. A regression here corrupts every downstream cursor (TUI, web UI,
// station replay).
func TestLogWriter_WriteLineEvent_MonotonicAcrossRotations(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 200
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	const total = 30
	assigned := make([]int64, 0, total)
	line := strings.Repeat("x", 50) // ~51 bytes once formatted; forces rotations
	for i := 0; i < total; i++ {
		n, err := w.WriteLineEvent(line, "stdout")
		require.NoError(t, err)
		// drop_old should never silently drop lines (rotation makes room).
		require.GreaterOrEqual(t, n, int64(0), "line %d unexpectedly dropped", i)
		assigned = append(assigned, n)
	}
	require.NoError(t, w.Close())

	for i, n := range assigned {
		assert.Equal(t, int64(i), n, "rotation must not shift line numbers")
	}

	// At least one rotation must have happened given the maxSize and total
	// payload — that's the test's whole point.
	meta := logutil.ReadLogMeta(opts.LogPath)
	require.Greater(t, meta.RotatedLines, int64(0), "test must trigger rotation")

	// The next line number that would be issued must not exceed the total
	// recorded lines.
	assert.LessOrEqual(t, assigned[len(assigned)-1]+1, meta.RotatedLines+meta.FinalLines)
}

// TestLogWriter_WriteLineEvent_DropReturnsNegative covers the contract that
// silently-dropped writes (drop_new mode at limit) report n=-1 so the
// StreamManager skips publishing an event for a line that doesn't exist on
// disk.
func TestLogWriter_WriteLineEvent_DropReturnsNegative(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 80
	opts.Overflow = "drop_new"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	first, err := w.WriteLineEvent(strings.Repeat("x", 50), "stdout")
	require.NoError(t, err)
	assert.Equal(t, int64(0), first)

	// Second write pushes past the limit → drop_new path → -1.
	second, err := w.WriteLineEvent(strings.Repeat("y", 50), "stdout")
	require.NoError(t, err)
	assert.Equal(t, int64(-1), second)

	require.NoError(t, w.Close())
}

func TestLogWriter_OutputLines_CountsDroppedLinesButNotSystemLines(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 80
	opts.Overflow = "drop_new"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	_, _ = w.WriteLineEvent("ok", logutil.StreamStdout)
	_, _ = w.WriteLineEvent("warn", logutil.StreamStderr)
	_, _ = w.WriteLineEvent("note", logutil.StreamSystem)
	n, _ := w.WriteLineEvent(strings.Repeat("y", 100), logutil.StreamStdout)
	require.Equal(t, int64(-1), n, "the line past the cap is dropped")

	stdout, stderr := w.OutputLines()
	assert.Equal(t, int64(2), stdout, "a dropped line still counts")
	assert.Equal(t, int64(1), stderr)
	require.NoError(t, w.Close())
}

// TestLogWriter_InjectedClockStampsSystemLine pins the determinism guarantee of
// the LogWriter clock injection: the SYSTEM line written on truncation must
// format its timestamp from the injected Now, not an inline time.Now(). A
// regression here would re-introduce a hidden wall-clock read inside the log
// path.
func TestLogWriter_InjectedClockStampsSystemLine(t *testing.T) {
	fixed := time.Date(2026, 5, 14, 9, 30, 0, 0, time.UTC)
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 100
	opts.Overflow = "drop_new"
	opts.Now = func() time.Time { return fixed }

	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	w.WriteLineEvent(strings.Repeat("x", 110), logutil.StreamStdout)
	require.NoError(t, w.Close())

	data, err := os.ReadFile(opts.LogPath)
	require.NoError(t, err)
	want := fixed.Format("2006-01-02 15:04:05")
	assert.Contains(t, string(data), want,
		"SYSTEM line must use the injected clock's formatted timestamp")
}

// TestLogWriter_WriteSystemLine_LeavesCountersOnWriteFailure guards against a
// desync bug: writeSystemLine used to bump lineCount/currentOffset even when
// the underlying write failed, unlike writeOneLine which correctly leaves
// counters untouched on error. A miscounted lineCount throws off every later
// LineNum handed out on the event bus and recorded in the sidecar index.
func TestLogWriter_WriteSystemLine_LeavesCountersOnWriteFailure(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	require.NoError(t, w.file.Close()) // force the next write against it to fail

	w.writeSystemLine("disk critically low")

	assert.Equal(t, int64(0), w.lineCount,
		"a failed system-line write must not be counted as a written line")
	assert.Equal(t, int64(0), w.currentOffset,
		"a failed system-line write must not advance the offset")
}

// TestLogWriter_RotateRenameFailure_PreservesExistingPrev guards against a
// data-loss bug: rotateTail used to unconditionally os.Remove the .prev slot
// before attempting the rename that repopulates it. os.Rename already
// atomically replaces an existing destination, so that remove bought nothing
// on the happy path — but if the rename then failed, the previously rotated
// segment was gone with nothing to replace it.
func TestLogWriter_RotateRenameFailure_PreservesExistingPrev(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 200
	opts.Overflow = "drop_old"
	w, err := NewLogWriter(opts)
	require.NoError(t, err)

	w.WriteLineEvent(strings.Repeat("a", 100), logutil.StreamStdout)
	w.WriteLineEvent(strings.Repeat("b", 100), logutil.StreamStdout) // triggers the first rotation

	prevPath := logutil.PrevPath(opts.LogPath)
	firstRotation, err := os.ReadFile(prevPath)
	require.NoError(t, err)
	require.NotEmpty(t, firstRotation, "first rotation must have populated .prev")

	w.renameFile = func(oldpath, newpath string) error {
		return errors.New("simulated rename failure")
	}

	w.WriteLineEvent(strings.Repeat("c", 100), logutil.StreamStdout) // attempts a second rotation, which fails to rename
	require.NoError(t, w.Close())

	afterFailedRotation, err := os.ReadFile(prevPath)
	require.NoError(t, err)
	assert.Equal(t, firstRotation, afterFailedRotation,
		".prev must survive a rotation whose rename fails, not just one whose remove would have failed too")
}

// TestLogWriter_WriteError_StopsWriterInsteadOfRetryingForever guards against a
// prime-directive violation: a genuine OS-level write error (disk failure,
// revoked permissions, closed fd) used to fall through writeOneLine as a
// one-off error with the writer left believing it was still healthy. Every
// subsequent line for the rest of the run would then repeat the same failing
// syscall and vanish with nothing durable in the run's own log — unlike the
// disk-pressure and size-overflow paths, which stop the writer and leave a
// SYSTEM line marking exactly where output was lost.
func TestLogWriter_WriteError_StopsWriterInsteadOfRetryingForever(t *testing.T) {
	opts := newTestOpts(t.TempDir())
	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	require.NoError(t, w.file.Close()) // force the next write against it to fail

	n, err := w.WriteLineEvent("first line lost to the write error", logutil.StreamStdout)
	require.NoError(t, err, "a write failure is a drop, like disk-pressure and size-overflow, not a caller-visible error")
	assert.Equal(t, int64(-1), n)
	assert.True(t, w.stopped, "writer must stop after a genuine write error instead of retrying the same failing syscall on every later line")
	assert.True(t, w.truncated, "a lost line must count as truncation like every other drop reason")

	n2, err2 := w.WriteLineEvent("second line", logutil.StreamStdout)
	require.NoError(t, err2)
	assert.Equal(t, int64(-1), n2, "once stopped, later lines are dropped too rather than re-attempting the broken write")
}

// A retention sweep can remove the task's log directory (it was just emptied)
// between the executor's MkdirAll and the file create; the writer recreates it.
func TestNewLogWriter_RecreatesDirectoryRemovedBeforeCreate(t *testing.T) {
	opts := LogWriterOpts{LogPath: filepath.Join(t.TempDir(), "task", "run.log")}

	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	assert.FileExists(t, opts.LogPath)
}

// Stored lines used to have no time, so `runwisp logs --json` printed "ts":0.
func TestLogWriter_LineTimesSurviveRotation(t *testing.T) {
	const start, step = int64(1767225600000), int64(40)
	now := start
	opts := newTestOpts(t.TempDir())
	opts.MaxSize = 400
	opts.Overflow = "drop_old"
	opts.Now = func() time.Time { return time.UnixMilli(now) }
	w, err := NewLogWriter(opts)
	require.NoError(t, err)
	const total = 100
	for range total {
		_, err := w.WriteLineEvent(strings.Repeat("x", 50), logutil.StreamStdout)
		require.NoError(t, err)
		now += step
	}

	check := func(from int64) {
		t.Helper()
		lines, first, _, err := logutil.ReadLineRange(opts.LogPath, from, 1000)
		require.NoError(t, err)
		require.Positive(t, first, "test must trigger rotation")
		require.NotEmpty(t, lines)
		for _, l := range lines {
			if l.Stream != logutil.StreamStdout {
				continue
			}
			early := start + l.LineNum*step - l.UnixMs
			assert.GreaterOrEqual(t, early, int64(0), "line %d", l.LineNum)
			assert.Less(t, early, logutil.TimeResolution.Milliseconds(), "line %d", l.LineNum)
		}
	}
	check(0)
	check(-3)
	require.NoError(t, w.Close())
	check(0)

	_, first, last, err := logutil.ReadLineRange(opts.LogPath, 0, 1)
	require.NoError(t, err)
	assert.LessOrEqual(t, int64(len(logutil.ReadLineTimes(opts.LogPath, 0, last))), last-first+1,
		"times of dropped lines must go with them")
}
