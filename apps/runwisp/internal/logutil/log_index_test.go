// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logutil

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScanLines_PrevStartAfterMultipleRotations guards the regression where the
// `.prev` segment was always numbered from 0. After 2+ rotations the .prev slot
// holds a segment that started partway through the run, so it must be numbered
// from meta.PrevStart. Layout: segment 1 (3 lines, already discarded) → segment
// 2 in .prev starting at line 3 → current segment starting at line 5.
func TestScanLines_PrevStartAfterMultipleRotations(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "task.log")
	require.NoError(t, os.WriteFile(PrevPath(logPath), []byte("p3\np4\n"), 0644))
	require.NoError(t, os.WriteFile(logPath, []byte("c5\nc6\n"), 0644))
	writeContainer(t, logPath, MetaRecord(LogMeta{RotatedLines: 5, PrevStart: 3}))

	var got []int64
	err := ScanLines(context.Background(), logPath, 0, func(r LogLineRecord) bool {
		got = append(got, r.LineNum)
		return true
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{3, 4, 5, 6}, got)
}

func TestScanLinesSeeksIntoIndexedSegment(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	const rotated = 7
	const start = rotated + LogIndexInterval + 1
	// An oversized first line would make a scan from the start fail. The
	// index lands in the second chunk, one line before the requested line.
	prefix := strings.Repeat("x", maxLogLineSize+1) + "\n" + strings.Repeat("prefix\n", LogIndexInterval-1)
	require.NoError(t, os.WriteFile(logPath, []byte(prefix+"skip\n[ERR] hit\nlast\n"), 0o644))
	// Opening this .prev as a log would fail, and a current-segment resume
	// must skip it entirely.
	require.NoError(t, os.Mkdir(PrevPath(logPath), 0o755))
	writeContainer(t, logPath, MetaRecord(LogMeta{RotatedLines: rotated}), IndexRecord(0), IndexRecord(int64(len(prefix))))

	var got []LogLineRecord
	require.NoError(t, ScanLines(t.Context(), logPath, start, func(line LogLineRecord) bool {
		got = append(got, line)
		return true
	}))
	assert.Equal(t, []LogLineRecord{
		{LineNum: start, Stream: StreamStderr, Text: "hit"},
		{LineNum: start + 1, Stream: StreamStdout, Text: "last"},
	}, got)
}

// TestReadLineRange_PrevStartAfterMultipleRotations mirrors
// TestScanLines_PrevStartAfterMultipleRotations: ReadLineRange must also
// number the `.prev` segment from meta.PrevStart, not 0, and must be able to
// serve a range that starts in `.prev` and continues into the current
// segment. Same layout: segment 1 (3 lines, already discarded) → segment 2 in
// .prev starting at line 3 → current segment starting at line 5.
func TestReadLineRange_PrevStartAfterMultipleRotations(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "task.log")
	require.NoError(t, os.WriteFile(PrevPath(logPath), []byte("p3\np4\n"), 0644))
	require.NoError(t, os.WriteFile(logPath, []byte("c5\nc6\n"), 0644))
	writeContainer(t, logPath, MetaRecord(LogMeta{RotatedLines: 5, PrevStart: 3}))

	lines, firstAvailable, totalLines, err := ReadLineRange(logPath, 3, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(3), firstAvailable, "lines below PrevStart are gone, not RotatedLines")
	assert.Equal(t, int64(7), totalLines)

	var got []int64
	for _, l := range lines {
		got = append(got, l.LineNum)
	}
	assert.Equal(t, []int64{3, 4, 5, 6}, got)
}

// TestReadLineRange_EmptyPrevKeepsCurrentNumbering: a `.prev` that yields no
// lines (left empty by a crash mid-rotation) must not shift the current
// segment's line numbers back to the requested start.
func TestReadLineRange_EmptyPrevKeepsCurrentNumbering(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "task.log")
	require.NoError(t, os.WriteFile(PrevPath(logPath), nil, 0644))
	require.NoError(t, os.WriteFile(logPath, []byte("c5\nc6\n"), 0644))
	writeContainer(t, logPath, MetaRecord(LogMeta{RotatedLines: 5, PrevStart: 3}))

	lines, _, _, err := ReadLineRange(logPath, 3, 10)
	require.NoError(t, err)
	require.Len(t, lines, 2)
	assert.Equal(t, LogLineRecord{LineNum: 5, Stream: "stdout", Text: "c5"}, lines[0])
	assert.Equal(t, LogLineRecord{LineNum: 6, Stream: "stdout", Text: "c6"}, lines[1])
}

func tempFileWithContent(t *testing.T, content string) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "logtest-*")
	require.NoError(t, err)
	_, err = f.WriteString(content)
	require.NoError(t, err)
	_, err = f.Seek(0, 0)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	return f
}

// Segments lists `.prev` before the current segment and starts at PrevStart;
// without a `.prev` it is the current segment alone, from RotatedLines.
func TestSegments(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "task.log")
	require.NoError(t, os.WriteFile(logPath, []byte("c5\n"), 0644))
	writeContainer(t, logPath, MetaRecord(LogMeta{RotatedLines: 5, PrevStart: 3}))

	paths, first := Segments(logPath)
	assert.Equal(t, []string{logPath}, paths)
	assert.Equal(t, int64(5), first)

	require.NoError(t, os.WriteFile(PrevPath(logPath), []byte("p3\np4\n"), 0644))
	paths, first = Segments(logPath)
	assert.Equal(t, []string{PrevPath(logPath), logPath}, paths)
	assert.Equal(t, int64(3), first)
}

func TestScanOffset_CountAllLines(t *testing.T) {
	f := tempFileWithContent(t, "line1\nline2\nline3\n")
	_, lines, err := ScanOffset(f, 0, -1)
	require.NoError(t, err)
	assert.Equal(t, 3, lines)
}

func TestScanOffset_SkipLines(t *testing.T) {
	f := tempFileWithContent(t, "aaa\nbbb\nccc\nddd\n")
	offset, lines, err := ScanOffset(f, 0, 2)
	require.NoError(t, err)
	assert.Equal(t, 2, lines)
	assert.Equal(t, int64(8), offset) // "aaa\n" (4) + "bbb\n" (4) = 8
}

func TestScanOffset_FromMiddle(t *testing.T) {
	content := "aaa\nbbb\nccc\n"
	f := tempFileWithContent(t, content)
	// Start after "aaa\n" (offset 4), skip 1 line ("bbb\n")
	offset, lines, err := ScanOffset(f, 4, 1)
	require.NoError(t, err)
	assert.Equal(t, 1, lines)
	assert.Equal(t, int64(8), offset)
}

func TestScanOffset_EmptyFile(t *testing.T) {
	f := tempFileWithContent(t, "")
	_, lines, err := ScanOffset(f, 0, -1)
	require.NoError(t, err)
	assert.Equal(t, 0, lines)
}

func TestScanOffset_SkipBeyondEnd(t *testing.T) {
	f := tempFileWithContent(t, "one\n")
	_, lines, err := ScanOffset(f, 0, 5)
	assert.Equal(t, 1, lines)
	assert.ErrorIs(t, err, io.EOF)
}

func TestCalculateTotalLines_Finalized(t *testing.T) {
	f := tempFileWithContent(t, "unused")
	meta := LogMeta{Finalized: true, RotatedLines: 10, FinalLines: 5}
	total, err := CalculateTotalLines(f, nil, 6, meta)
	require.NoError(t, err)
	assert.Equal(t, 15, total)
}

func TestCalculateTotalLines_NoIndex(t *testing.T) {
	f := tempFileWithContent(t, "a\nb\nc\n")
	meta := LogMeta{RotatedLines: 2}
	total, err := CalculateTotalLines(f, nil, 6, meta)
	require.NoError(t, err)
	assert.Equal(t, 5, total) // 2 rotated + 3 current
}

func TestCalculateTotalLines_WithIndex(t *testing.T) {
	// 2050 lines, index entry every 1024 lines → indices[0]=0, indices[1]=offset of line 1024
	var lines []string
	for i := 0; i < 2050; i++ {
		lines = append(lines, "x")
	}
	content := strings.Join(lines, "\n") + "\n"
	f := tempFileWithContent(t, content)

	// Build a simple index: index[0] = 0, index[1] = offset of line 1024
	// Each line is "x\n" = 2 bytes
	indices := []int64{0, int64(1024 * 2)}
	total, err := CalculateTotalLines(f, indices, int64(len(content)), LogMeta{})
	require.NoError(t, err)
	assert.Equal(t, 2050, total)
}

// A line longer than bufio.Scanner's 64 KiB default token cap must not stop the
// count: runs without final metadata (running, kill -9) rely on it for totals.
func TestCalculateTotalLines_LongLine(t *testing.T) {
	content := "a\n" + strings.Repeat("x", 200*1024) + "\nb\nc\n"
	f := tempFileWithContent(t, content)
	total, err := CalculateTotalLines(f, nil, int64(len(content)), LogMeta{})
	require.NoError(t, err)
	assert.Equal(t, 4, total)
}

func TestScanOffset_CountsUnterminatedLastLine(t *testing.T) {
	f := tempFileWithContent(t, "one\ntwo")
	_, lines, err := ScanOffset(f, 0, -1)
	require.NoError(t, err)
	assert.Equal(t, 2, lines)
}

// seekOffset is the byte offset seekToLine leaves f at.
func seekOffset(t *testing.T, f io.ReadSeeker, indices []int64, segmentStart, line int64) int64 {
	t.Helper()
	_, err := seekToLine(f, indices, segmentStart, line)
	require.NoError(t, err)
	offset, err := f.Seek(0, io.SeekCurrent)
	require.NoError(t, err)
	return offset
}

func TestSeekToLine_NoIndex(t *testing.T) {
	f := tempFileWithContent(t, "aaa\nbbb\nccc\n")
	meta := LogMeta{}
	offset := seekOffset(t, f, nil, meta.RotatedLines, 2)
	assert.Equal(t, int64(8), offset) // skip 2 lines: "aaa\n"(4) + "bbb\n"(4) = 8
}

func TestSeekToLine_WithRotation(t *testing.T) {
	f := tempFileWithContent(t, "ccc\nddd\n")
	meta := LogMeta{RotatedLines: 5}
	// Requesting global line 6 → local line 1
	offset := seekOffset(t, f, nil, meta.RotatedLines, 6)
	assert.Equal(t, int64(4), offset) // skip "ccc\n"
}

func TestSeekToLine_BeforeRotation(t *testing.T) {
	f := tempFileWithContent(t, "ccc\nddd\n")
	meta := LogMeta{RotatedLines: 5}
	// Requesting line 2 (before rotation start) → clamped to local line 0
	offset := seekOffset(t, f, nil, meta.RotatedLines, 2)
	assert.Equal(t, int64(0), offset)
}

func TestSidecarIndex_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "test.log")

	f, err := os.Create(MetaPath(logPath))
	require.NoError(t, err)
	for _, offset := range []int64{0, 2048, 4096} {
		_, err := f.Write(IndexRecord(offset))
		require.NoError(t, err)
	}
	require.NoError(t, f.Close())

	assert.Equal(t, []int64{0, 2048, 4096}, ReadSidecar(logPath).Index)
}

func TestSidecarIndex_MissingContainer(t *testing.T) {
	assert.Empty(t, ReadSidecar(filepath.Join(t.TempDir(), "absent.log")).Index)
}

// --- FormatLine ---

func TestFormatLine_Stdout(t *testing.T) {
	got := FormatLine("hello", StreamStdout)
	assert.Equal(t, "hello\n", got)
}

func TestFormatLine_Stderr(t *testing.T) {
	got := FormatLine("oops", StreamStderr)
	assert.Equal(t, "[ERR] oops\n", got)
}

func TestFormatLine_SystemStream(t *testing.T) {
	got := FormatLine("starting", StreamSystem)
	assert.Equal(t, "[SYSTEM] starting\n", got)
}

func TestFormatLine_CustomStream(t *testing.T) {
	got := FormatLine("msg", "trace")
	assert.Equal(t, "[TRACE] msg\n", got)
}

func TestFormatLine_StripsTrailingNewline(t *testing.T) {
	got := FormatLine("line\n", StreamStdout)
	assert.Equal(t, "line\n", got, "trailing newline must be stripped and re-added exactly once")
}

// --- ParseStreamPrefix ---

func TestParseStreamPrefix_Stdout(t *testing.T) {
	stream, text := ParseStreamPrefix("plain text")
	assert.Equal(t, StreamStdout, stream)
	assert.Equal(t, "plain text", text)
}

func TestParseStreamPrefix_Stderr(t *testing.T) {
	stream, text := ParseStreamPrefix("[ERR] error message")
	assert.Equal(t, StreamStderr, stream)
	assert.Equal(t, "error message", text)
}

func TestParseStreamPrefix_System(t *testing.T) {
	stream, text := ParseStreamPrefix("[SYSTEM] system message")
	assert.Equal(t, StreamSystem, stream)
	assert.Equal(t, "system message", text)
}

func TestParseStreamPrefix_SystemWithTimestamp(t *testing.T) {
	// "[2024-01-15T12:00:00] [SYSTEM] foo" — timestamp prefix is tolerated
	stream, text := ParseStreamPrefix("[2024-01-15T12:00:00] [SYSTEM] foo")
	assert.Equal(t, StreamSystem, stream)
	assert.Equal(t, "foo", text)
}

func TestParseStreamPrefix_StripTrailingNewline(t *testing.T) {
	stream, text := ParseStreamPrefix("output line\n")
	assert.Equal(t, StreamStdout, stream)
	assert.Equal(t, "output line", text)
}

func TestParseStreamPrefix_EmptyLine(t *testing.T) {
	stream, text := ParseStreamPrefix("")
	assert.Equal(t, StreamStdout, stream)
	assert.Equal(t, "", text)
}

func TestFormatLine_RoundTrips(t *testing.T) {
	for _, text := range []string{
		"", "plain", "[ERR] x", "[SYSTEM] x", "[2026-01-15 12:00:00] [SYSTEM] x", "[OUT] x", "[OUT] [ERR] x", "[OUT] [OUT] [SYSTEM] x", "[OUT] ",
	} {
		for _, stream := range []string{StreamStdout, StreamStderr, StreamSystem} {
			gotStream, got := ParseStreamPrefix(FormatLine(text, stream))
			assert.Equal(t, stream, gotStream, text)
			assert.Equal(t, text, got)
		}
	}
	assert.Equal(t, "[OUT] x\n", FormatLine("[OUT] x", StreamStdout), "only a line that would be misread is marked")
}

// --- stripSystemPrefix ---

func TestStripSystemPrefix_ExactSystem(t *testing.T) {
	rest, ok := stripSystemPrefix("[SYSTEM] payload")
	assert.True(t, ok)
	assert.Equal(t, "payload", rest)
}

func TestStripSystemPrefix_NoMatch(t *testing.T) {
	_, ok := stripSystemPrefix("plain text")
	assert.False(t, ok)
}

func TestStripSystemPrefix_TimestampThenSystem(t *testing.T) {
	// "[2024-01-15T12:00:00.000Z] [SYSTEM] message"
	rest, ok := stripSystemPrefix("[2024-01-15T12:00:00.000Z] [SYSTEM] message")
	assert.True(t, ok)
	assert.Equal(t, "message", rest)
}

func TestStripSystemPrefix_ShortBracketedPrefix(t *testing.T) {
	// "[ERR] [SYSTEM] msg" — "[ERR]" is length 3 which is < 19 chars, so treated as a tag,
	// not a timestamp prefix. The CutPrefix then looks for [SYSTEM] on the remaining.
	_, ok := stripSystemPrefix("[ERR] [SYSTEM] msg")
	// "[ERR] " is head="ERR", len 3, < 19, so not stripped as timestamp.
	// rest stays "[ERR] [SYSTEM] msg", then CutPrefix("[SYSTEM] ") fails → false
	assert.False(t, ok)
}

func TestStripSystemPrefix_EmptyString(t *testing.T) {
	_, ok := stripSystemPrefix("")
	assert.False(t, ok)
}

// --- seekToLine with indices ---

func TestSeekToLine_WithIndex_FirstChunk(t *testing.T) {
	// 3 lines of "abc\n" each (4 bytes), index=[0, 8] (every 2 lines)
	content := "abc\nabc\nabc\n"
	f := tempFileWithContent(t, content)
	indices := []int64{0, 8}
	// Requesting local line 1 (chunk 0, skip 1) → offset 4
	offset := seekOffset(t, f, indices, 0, 1)
	assert.Equal(t, int64(4), offset)
}

func TestSeekToLine_WithIndex_SecondChunk(t *testing.T) {
	content := "abc\nabc\nabc\nabc\n"
	f := tempFileWithContent(t, content)
	// Each "abc\n" = 4 bytes; index entries every LogIndexInterval lines.
	// Use a small manual index to force the second chunk path.
	indices := []int64{0, 8}
	// Line 2 → chunkIdx=1 (8/2=4 exceeds but is clamped at len-1=1), base=8, skip=0 → offset 8
	meta := LogMeta{}
	offset := seekOffset(t, f, indices, meta.RotatedLines, 2)
	assert.Equal(t, int64(8), offset)
}

func TestSeekToLine_ChunkIdxClamped(t *testing.T) {
	content := "x\ny\nz\n"
	f := tempFileWithContent(t, content)
	// indices has only 1 entry; requesting a line beyond that clamps to last chunk
	indices := []int64{0}
	offset := seekOffset(t, f, indices, 0, 100)
	// clamped to last index (0), then skip 100 lines from 0 → EOF, returns end of file
	assert.True(t, offset >= 0)
}

// --- seekToLine edge case: RotatedLines exact ---

func TestSeekToLine_RotatedLinesExact(t *testing.T) {
	// Line requested == RotatedLines → localLine 0, starts at offset 0
	f := tempFileWithContent(t, "line0\nline1\n")
	meta := LogMeta{RotatedLines: 3}
	offset := seekOffset(t, f, nil, meta.RotatedLines, 3)
	assert.Equal(t, int64(0), offset)
}

// failingReadSeeker fails Seek (seekErr) or, when Seek succeeds, every Read.
type failingReadSeeker struct{ seekErr error }

func (f failingReadSeeker) Seek(int64, int) (int64, error) { return 0, f.seekErr }
func (failingReadSeeker) Read([]byte) (int, error)         { return 0, errors.New("read failed") }

func TestScanOffset_ReadErrorIsReturned(t *testing.T) {
	_, _, err := ScanOffset(failingReadSeeker{}, 0, -1)
	assert.EqualError(t, err, "read failed")
}

func TestCalculateTotalLines_ReturnsScanErrors(t *testing.T) {
	rs := failingReadSeeker{seekErr: errors.New("seek failed")}

	_, err := CalculateTotalLines(rs, nil, 10, LogMeta{})
	assert.EqualError(t, err, "seek failed", "no index")

	_, err = CalculateTotalLines(rs, []int64{0}, 10, LogMeta{})
	assert.EqualError(t, err, "seek failed", "with index")
}

// A log that cannot be read must surface an error instead of an empty (or
// truncated) page: a directory opens fine but fails on read.
func TestReadLineRange_ReturnsCountError(t *testing.T) {
	_, _, _, err := ReadLineRange(t.TempDir(), 0, 10)
	assert.Error(t, err)
}

func TestAppendSystemLineReadsBackAsSystem(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "task.log")
	require.NoError(t, os.WriteFile(logPath, []byte("working\n"), 0o644))

	now := time.UnixMilli(1767225600123)
	require.NoError(t, AppendSystemLine(logPath, now, "stopped"))

	lines, _, total, err := ReadLineRange(logPath, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	assert.Zero(t, lines[0].UnixMs, "a line from before times were kept has none")
	assert.Equal(t, LogLineRecord{LineNum: 1, UnixMs: now.UnixMilli(), Stream: StreamSystem, Text: "stopped"}, lines[1])
	assert.Error(t, AppendSystemLine(filepath.Join(t.TempDir(), "gone.log"), time.Now(), "x"), "must not create a missing log")
}
