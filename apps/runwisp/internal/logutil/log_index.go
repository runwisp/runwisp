// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logutil

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	// ScanBufferSize is the buffer size for scanning log files.
	ScanBufferSize = 32 * 1024
	// maxLogLineSize is the longest log line newLineScanner accepts.
	maxLogLineSize = 1024 * 1024
)

// newLineScanner returns a line scanner over r sized for log files. buf, if
// not nil, is its starting buffer, so one buffer can serve many scans.
func newLineScanner(r io.Reader, buf []byte) *bufio.Scanner {
	if buf == nil {
		buf = make([]byte, ScanBufferSize)
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(buf, maxLogLineSize)
	return scanner
}

// Stream identifiers used in LogLineEvent payloads and on-disk prefix mapping.
// These match the values published on the wire ("stdout" / "stderr" / "system").
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	StreamSystem = "system"
)

// FormatLine returns the on-disk representation of a single line for the given
// stream. Output is always exactly one '\n'-terminated line.
//
//   - stdout: text + "\n"
//   - stderr: "[ERR] " + text + "\n"
//   - anything else (system, custom prefixes): "[" + uppercase(stream) + "] " + text + "\n"
//
// `text` should be the raw content WITHOUT trailing newline. Existing trailing
// newlines are tolerated and stripped before re-appending exactly one.
func FormatLine(text, stream string) string {
	trimmed := strings.TrimSuffix(text, "\n")
	switch stream {
	case StreamStdout:
		return trimmed + "\n"
	case StreamStderr:
		return "[ERR] " + trimmed + "\n"
	default:
		return "[" + strings.ToUpper(stream) + "] " + trimmed + "\n"
	}
}

// ParseStreamPrefix splits an on-disk log line into its (stream, text) parts.
// Recognized prefixes:
//   - "[ERR] foo" → ("stderr", "foo")
//   - "[<ts>] [SYSTEM] foo" → ("system", "foo") (timestamp prefix tolerated)
//   - "[SYSTEM] foo" → ("system", "foo")
//   - anything else → ("stdout", line as-is)
//
// The trailing newline (if any) is stripped from the returned text.
//
// It takes a string or bytes alike, so a scan can parse the scanner's buffer
// without copying it.
func ParseStreamPrefix[S ~string | ~[]byte](line S) (stream string, text S) {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if rest, ok := cutPrefix(line, "[ERR] "); ok {
		return StreamStderr, rest
	}
	if rest, ok := stripSystemPrefix(line); ok {
		return StreamSystem, rest
	}
	return StreamStdout, line
}

// SystemLine formats msg as a run log's system line, the form
// ParseStreamPrefix reads back as StreamSystem.
func SystemLine(now time.Time, msg string) string {
	return fmt.Sprintf("[%s] [SYSTEM] %s\n", now.Format("2006-01-02 15:04:05"), msg)
}

// AppendSystemLine appends a system line to a run log no LogWriter has open,
// such as one left behind by a daemon that crashed mid-run.
func AppendSystemLine(logPath string, now time.Time, msg string) error {
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(SystemLine(now, msg))
	return errors.Join(err, f.Close())
}

// stripSystemPrefix peels an optional "[<ts>] " prefix followed by "[SYSTEM] ".
// Returns (rest, true) on match, (zero, false) otherwise. Never panics.
func stripSystemPrefix[S ~string | ~[]byte](line S) (rest S, ok bool) {
	rest = line
	if len(rest) > 0 && rest[0] == '[' {
		for end := 1; end+1 < len(rest); end++ {
			if rest[end] == ']' && rest[end+1] == ' ' {
				// A timestamp has at least 19 characters ("SYSTEM" has 6).
				if end > 19 {
					rest = rest[end+2:]
				}
				break
			}
		}
	}
	if r, ok := cutPrefix(rest, "[SYSTEM] "); ok {
		return r, true
	}
	return rest[:0], false
}

// cutPrefix is strings.CutPrefix for a string or bytes.
func cutPrefix[S ~string | ~[]byte](s S, prefix string) (S, bool) {
	if len(s) < len(prefix) || string(s[:len(prefix)]) != prefix {
		return s, false
	}
	return s[len(prefix):], true
}

// LogLineRecord is one line read back from disk by ReadLineRange. LineNum is
// the absolute line index (= rotated_lines + offset_within_segment), Stream
// and Text are the parsed parts of the on-disk representation.
type LogLineRecord struct {
	LineNum int64
	Stream  string
	Text    string
}

// ReadLineRange returns up to `limit` lines starting at the absolute line
// number `from`. When `from` is negative, the request is interpreted as a
// tail: the last (-from) lines available. The returned slice is sorted by
// ascending LineNum.
//
// firstAvailable is the lowest line number that survives on disk (lines below
// this were rotated away). totalLines is the total number of lines produced
// across all segments.
//
// When a `.log.prev` segment is present, requests that reach back that far are
// served from it — numbered from meta.PrevStart, per its doc — before falling
// through to the current segment, the same two-segment order ScanLines uses.
// Only lines below PrevStart (or RotatedLines, absent a `.prev`) are treated
// as genuinely gone.
//
// limit > 0 caps the returned slice; pass 0 for an internal default.
func ReadLineRange(logPath string, from, limit int64) (lines []LogLineRecord, firstAvailable, totalLines int64, err error) {
	if limit <= 0 {
		limit = 1000
	}
	sc := ReadSidecar(logPath)
	meta := sc.Meta
	prevPath, prevExists, firstAvailable := resolvePrevSegment(logPath, meta)

	file, openErr := os.Open(logPath)
	if openErr != nil {
		if os.IsNotExist(openErr) {
			return nil, firstAvailable, firstAvailable, nil
		}
		return nil, firstAvailable, firstAvailable, openErr
	}
	defer file.Close()

	stat, statErr := file.Stat()
	if statErr != nil {
		return nil, firstAvailable, firstAvailable, statErr
	}
	indices := sc.Index
	total, countErr := CalculateTotalLines(file, indices, stat.Size(), meta)
	if countErr != nil {
		return nil, firstAvailable, firstAvailable, countErr
	}
	totalLines = int64(total)
	if totalLines <= firstAvailable {
		return nil, firstAvailable, totalLines, nil
	}

	startLine := ResolveStartLine(from, firstAvailable, totalLines)
	if startLine >= totalLines {
		return nil, firstAvailable, totalLines, nil
	}

	// Either starting directly in the current segment, or continuing into it
	// right after the .prev segment ended, which lines up at RotatedLines
	// (see rotateTail) even when .prev yielded nothing.
	currentStart := startLine
	if prevExists && startLine < meta.RotatedLines {
		lines, err = readSegmentRange(prevPath, meta.PrevStart, startLine, limit)
		if err != nil {
			return lines, firstAvailable, totalLines, err
		}
		if int64(len(lines)) >= limit {
			return lines, firstAvailable, totalLines, nil
		}
		currentStart = meta.RotatedLines
	}

	more, scanErr := readCurrentSegment(file, indices, meta, currentStart, limit-int64(len(lines)))
	lines = append(lines, more...)
	return lines, firstAvailable, totalLines, scanErr
}

// readCurrentSegment reads up to limit lines of the current segment starting at
// absolute line startLine, seeking through the sidecar index.
func readCurrentSegment(file *os.File, indices []int64, meta LogMeta, startLine, limit int64) ([]LogLineRecord, error) {
	startOffset := CalculateLineOffset(file, indices, int(startLine), meta)
	if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
		return nil, err
	}
	scanner := newLineScanner(file, nil)
	return collectLines(scanner, startLine, limit)
}

// resolvePrevSegment reports whether logPath has a `.log.prev` segment and
// returns the resulting firstAvailable: numbered from meta.PrevStart when a
// `.prev` survives, else meta.RotatedLines.
func resolvePrevSegment(logPath string, meta LogMeta) (prevPath string, exists bool, firstAvailable int64) {
	prevPath = PrevPath(logPath)
	_, statErr := os.Stat(prevPath)
	exists = statErr == nil
	firstAvailable = meta.RotatedLines
	if exists {
		firstAvailable = meta.PrevStart
	}
	return prevPath, exists, firstAvailable
}

// Segments returns a run's on-disk log files in line order (the `.prev`
// segment, if any, then the current one) and the absolute line the first one
// starts at. Joined, they are every line the daemon still holds.
func Segments(logPath string) (paths []string, firstLine int64) {
	prevPath, prevExists, firstLine := resolvePrevSegment(logPath, ReadLogMeta(logPath))
	if prevExists {
		return []string{prevPath, logPath}, firstLine
	}
	return []string{logPath}, firstLine
}

// ResolveStartLine converts `from` into an absolute line number: negative
// values count back from totalLines (a tail request), then the result is
// clamped to the oldest surviving line, firstAvailable.
func ResolveStartLine(from, firstAvailable, totalLines int64) int64 {
	start := from
	if start < 0 {
		start = totalLines + from
	}
	if start < firstAvailable {
		start = firstAvailable
	}
	return start
}

// collectLines scans up to `limit` lines from scanner, numbering them
// sequentially from startLineNum. Shared by ReadLineRange's current-segment
// read and readSegmentRange's `.prev` read.
func collectLines(scanner *bufio.Scanner, startLineNum, limit int64) ([]LogLineRecord, error) {
	var lines []LogLineRecord
	current := startLineNum
	for scanner.Scan() && int64(len(lines)) < limit {
		stream, text := ParseStreamPrefix(scanner.Text())
		lines = append(lines, LogLineRecord{LineNum: current, Stream: stream, Text: text})
		current++
	}
	return lines, scanner.Err()
}

// readSegmentRange reads up to `limit` lines from a single segment file
// starting at the absolute line number `startAt`, which must be >=
// segmentStart (the absolute line number the segment's first line
// represents). The segment has no byte-offset index of its own (that index is
// reset on rotation), so the skip is a linear scan — acceptable since this
// only runs for reads reaching back into `.prev`, not the common current-
// segment path, which still uses the sidecar index via CalculateLineOffset.
func readSegmentRange(path string, segmentStart, startAt, limit int64) ([]LogLineRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	skip := int(startAt - segmentStart)
	if skip < 0 {
		skip = 0
	}
	offset, _, scanErr := ScanOffset(f, 0, skip)
	if scanErr != nil && !errors.Is(scanErr, io.EOF) {
		return nil, scanErr
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}

	scanner := newLineScanner(f, nil)
	return collectLines(scanner, segmentStart+int64(skip), limit)
}

// ScanLines streams every on-disk line of a run in display order: the
// rotated-away segment (`.log.prev`) first, then the current segment.
// Each line is numbered with its absolute (cumulative) line index, matching
// the numbering used by ReadLineRange and the SSE log wire.
//
// visit is invoked for every line; it returns false to stop the scan early
// (treated as success — ScanLines returns nil). ctx.Err() is checked
// between lines so a cancelled context aborts within one iteration.
func ScanLines(ctx context.Context, logPath string, visit func(LogLineRecord) bool) error {
	return ScanLineBytes(ctx, logPath, nil, func(n int64, stream string, text []byte) bool {
		return visit(LogLineRecord{LineNum: n, Stream: stream, Text: string(text)})
	})
}

// ScanLineBytes is ScanLines without a copy per line: text points into the
// scan buffer and is valid only until visit returns. buf, if not nil, is
// the scan buffer, so one buffer can serve the scans of many runs.
func ScanLineBytes(ctx context.Context, logPath string, buf []byte, visit func(n int64, stream string, text []byte) bool) error {
	meta := ReadLogMeta(logPath)

	done, err := scanSegment(ctx, PrevPath(logPath), meta.PrevStart, buf, visit)
	if err != nil || done {
		return err
	}
	_, err = scanSegment(ctx, logPath, meta.RotatedLines, buf, visit)
	return err
}

// scanSegment scans one segment file, numbering lines starting at startLine.
// Returns (done=true, nil) when visit asked to stop, so the caller can
// short-circuit subsequent segments. Returns (false, nil) if the file does
// not exist — rotation may not have produced a .prev yet.
func scanSegment(ctx context.Context, path string, startLine int64, buf []byte, visit func(n int64, stream string, text []byte) bool) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()

	scanner := newLineScanner(f, buf)
	current := startLine
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		stream, text := ParseStreamPrefix(scanner.Bytes())
		if !visit(current, stream, text) {
			return true, nil
		}
		current++
	}
	if err := scanner.Err(); err != nil {
		return false, err
	}
	return false, nil
}

// ScanOffset scans a reader from startPos, counting newlines.
// If linesToSkip < 0, counts all remaining lines.
func ScanOffset(rs io.ReadSeeker, startPos int64, linesToSkip int) (int64, int, error) {
	if _, err := rs.Seek(startPos, io.SeekStart); err != nil {
		return startPos, 0, err
	}
	if linesToSkip < 0 {
		return scanAllLines(rs, startPos)
	}
	return scanToLine(rs, startPos, linesToSkip)
}

// scanAllLines counts all remaining lines from the current reader position:
// every newline, plus one for a trailing line that has no newline yet (a run
// still writing). Unlike bufio.Scanner it has no per-line length limit.
func scanAllLines(rs io.Reader, startPos int64) (int64, int, error) {
	buf := make([]byte, ScanBufferSize)
	pos := startPos
	lines := 0
	var last byte
	for {
		n, err := rs.Read(buf)
		if n > 0 {
			lines += bytes.Count(buf[:n], []byte{'\n'})
			last = buf[n-1]
			pos += int64(n)
		}
		if errors.Is(err, io.EOF) {
			if pos > startPos && last != '\n' {
				lines++
			}
			return pos, lines, nil
		}
		if err != nil {
			return pos, lines, err
		}
	}
}

// scanToLine advances through the reader counting newlines until linesToSkip
// have been passed, returning the byte offset after the last counted newline.
func scanToLine(rs io.ReadSeeker, startPos int64, linesToSkip int) (int64, int, error) {
	currentPos := startPos
	linesFound := 0
	buf := make([]byte, ScanBufferSize)

	for linesFound < linesToSkip {
		n, err := rs.Read(buf)
		if n > 0 {
			offset, newCount := countNewlinesInBuf(buf[:n], linesFound, linesToSkip)
			linesFound = newCount
			if offset >= 0 {
				return currentPos + int64(offset), linesFound, nil
			}
			currentPos += int64(n)
		}
		if err != nil {
			return currentPos, linesFound, err
		}
	}
	return currentPos, linesFound, nil
}

// countNewlinesInBuf scans buf for newlines, stopping when linesToSkip have
// been seen in total. Returns the byte offset after the linesToSkip-th newline
// within buf and the updated total count; offset is -1 when buf did not
// contain enough newlines to reach linesToSkip.
func countNewlinesInBuf(buf []byte, linesFound, linesToSkip int) (offset, newLinesFound int) {
	for i, b := range buf {
		if b != '\n' {
			continue
		}
		linesFound++
		if linesFound == linesToSkip {
			return i + 1, linesFound
		}
	}
	return -1, linesFound
}

// CalculateTotalLines returns the total number of lines across rotated
// and current log segments.
func CalculateTotalLines(rs io.ReadSeeker, indices []int64, fileSize int64, meta LogMeta) (int, error) {
	if meta.Finalized {
		return int(meta.RotatedLines + meta.FinalLines), nil
	}

	var currentLines int
	if len(indices) == 0 {
		if fileSize > 0 {
			_, lines, err := ScanOffset(rs, 0, -1)
			if err != nil {
				return 0, err
			}
			currentLines = lines
		}
	} else {
		lastIdx := len(indices) - 1
		_, tailLines, err := ScanOffset(rs, indices[lastIdx], -1)
		if err != nil {
			return 0, err
		}
		currentLines = (lastIdx * LogIndexInterval) + tailLines
	}

	return int(meta.RotatedLines) + currentLines, nil
}

func CalculateLineOffset(rs io.ReadSeeker, indices []int64, line int, meta LogMeta) int64 {
	localLine := line - int(meta.RotatedLines)
	if localLine < 0 {
		localLine = 0
	}

	if len(indices) == 0 {
		offset, _, _ := ScanOffset(rs, 0, localLine)
		return offset
	}

	chunkIdx := localLine / LogIndexInterval
	if chunkIdx >= len(indices) {
		chunkIdx = len(indices) - 1
	}
	baseOffset := indices[chunkIdx]
	skip := localLine - (chunkIdx * LogIndexInterval)
	offset, _, _ := ScanOffset(rs, baseOffset, skip)
	return offset
}
