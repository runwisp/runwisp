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
	ScanBufferSize = 32 * 1024
	// maxLogLineSize is the longest log line newLineScanner accepts.
	maxLogLineSize = 1024 * 1024
)

// newLineScanner scans the lines of a log. buf, if not nil, is its starting
// buffer, so one buffer can serve many scans.
func newLineScanner(r io.Reader, buf []byte) *bufio.Scanner {
	if buf == nil {
		buf = make([]byte, ScanBufferSize)
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(buf, maxLogLineSize)
	return scanner
}

// Stream names, as published on the wire.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	StreamSystem = "system"
)

// outPrefix marks a stdout line that would read back as another stream's.
const outPrefix = "[OUT] "

// FormatLine is a line as stored on disk: stdout as it is (after "[OUT] " when it
// starts like another stream's), stderr after "[ERR] ", any other stream after its
// upper-case name in brackets. It always ends in exactly one newline.
func FormatLine(text, stream string) string {
	trimmed := strings.TrimSuffix(text, "\n")
	switch stream {
	case StreamStdout:
		if looksPrefixed(trimmed) {
			return outPrefix + trimmed + "\n"
		}
		return trimmed + "\n"
	case StreamStderr:
		return "[ERR] " + trimmed + "\n"
	default:
		return "[" + strings.ToUpper(stream) + "] " + trimmed + "\n"
	}
}

// ParseStreamPrefix splits a line as stored on disk into stream and text: the
// reverse of FormatLine for stderr and system (with or without a timestamp
// before "[SYSTEM] "), and stdout for anything else, less an "[OUT] " it needed. It takes bytes too, so a
// scan needn't copy its buffer.
func ParseStreamPrefix[S ~string | ~[]byte](line S) (stream string, text S) {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	if rest, ok := cutPrefix(line, outPrefix); ok && looksPrefixed(rest) {
		return StreamStdout, rest
	}
	if rest, ok := cutPrefix(line, "[ERR] "); ok {
		return StreamStderr, rest
	}
	if rest, ok := stripSystemPrefix(line); ok {
		return StreamSystem, rest
	}
	return StreamStdout, line
}

// looksPrefixed reports whether a stdout line needs outPrefix: it starts with
// another stream's prefix, or with outPrefix before one.
func looksPrefixed[S ~string | ~[]byte](line S) bool {
	for ok := true; ok; {
		line, ok = cutPrefix(line, outPrefix)
	}
	_, isErr := cutPrefix(line, "[ERR] ")
	_, isSystem := stripSystemPrefix(line)
	return isErr || isSystem
}

// SystemLine formats msg as a system line of a run log.
func SystemLine(now time.Time, msg string) string {
	return fmt.Sprintf("[%s] [SYSTEM] %s\n", now.Format("2006-01-02 15:04:05"), msg)
}

// AppendSystemLine appends a system line to a run log no LogWriter has open,
// such as one left behind by a daemon that crashed mid-run.
func AppendSystemLine(logPath string, now time.Time, msg string) error {
	_, _, total, err := ReadLineRange(logPath, -1, 1)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(SystemLine(now, msg))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return appendSidecar(logPath, LineTime{Line: total, UnixMs: now.UnixMilli()}.Record())
}

// stripSystemPrefix peels an optional "[<ts>] " and then "[SYSTEM] ".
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

func cutPrefix[S ~string | ~[]byte](s S, prefix string) (S, bool) {
	if len(s) < len(prefix) || string(s[:len(prefix)]) != prefix {
		return s, false
	}
	return s[len(prefix):], true
}

// LogLineRecord is one line read back from disk; LineNum is absolute.
type LogLineRecord struct {
	LineNum int64
	UnixMs  int64 // set by ReadLineRange only; 0 when unknown
	Stream  string
	Text    string
}

// ReadLineRange returns up to limit lines (0 means a default) from absolute line
// from, or the last -from lines when it is negative, across the `.prev` and the
// current segment. firstAvailable is the oldest line still on disk, totalLines
// the number ever written.
func ReadLineRange(logPath string, from, limit int64) (lines []LogLineRecord, firstAvailable, totalLines int64, err error) {
	defer func() { setLineTimes(logPath, lines) }()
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

	visit := func(n int64, stream string, text []byte) bool {
		lines = append(lines, LogLineRecord{LineNum: n, Stream: stream, Text: string(text)})
		return int64(len(lines)) < limit
	}
	if prevExists && startLine < meta.RotatedLines {
		done, err := scanSegment(context.Background(), prevPath, nil, meta.PrevStart, startLine, nil, visit)
		if err != nil || done {
			return lines, firstAvailable, totalLines, err
		}
	}
	// Rewind the open file rather than open the path again: a rotation since could
	// hand us a newer segment that meta doesn't number.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return lines, firstAvailable, totalLines, err
	}
	_, err = scanFile(context.Background(), file, indices, meta.RotatedLines, startLine, nil, visit)
	return lines, firstAvailable, totalLines, err
}

// resolvePrevSegment also returns the oldest line on disk: meta.PrevStart when a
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

// Segments returns a run's log files in line order and the absolute line the
// first one starts at.
func Segments(logPath string) (paths []string, firstLine int64) {
	prevPath, prevExists, firstLine := resolvePrevSegment(logPath, ReadLogMeta(logPath))
	if prevExists {
		return []string{prevPath, logPath}, firstLine
	}
	return []string{logPath}, firstLine
}

// ResolveStartLine makes from absolute (a negative one counts back from
// totalLines), and no lower than firstAvailable.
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

// ScanLines visits a run's surviving lines from absolute line firstN, in order,
// until visit returns false.
func ScanLines(ctx context.Context, logPath string, firstN int64, visit func(LogLineRecord) bool) error {
	return ScanLineBytes(ctx, logPath, firstN, nil, func(n int64, stream string, text []byte) bool {
		return visit(LogLineRecord{LineNum: n, Stream: stream, Text: string(text)})
	})
}

// ScanLineBytes is ScanLines without a copy per line: text points into the
// scan buffer and is valid only until visit returns. buf, if not nil, is
// the scan buffer, so one buffer can serve the scans of many runs.
func ScanLineBytes(ctx context.Context, logPath string, firstN int64, buf []byte, visit func(n int64, stream string, text []byte) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sc := ReadSidecar(logPath)
	meta := sc.Meta
	if firstN < meta.RotatedLines {
		done, err := scanSegment(ctx, PrevPath(logPath), nil, meta.PrevStart, firstN, buf, visit)
		if err != nil || done {
			return err
		}
	}
	_, err := scanSegment(ctx, logPath, sc.Index, meta.RotatedLines, firstN, buf, visit)
	return err
}

// scanSegment returns done when visit asked to stop. A missing segment is
// skipped: there may be no .prev, or the run may have been pruned.
func scanSegment(ctx context.Context, path string, indices []int64, segmentStart, firstN int64, buf []byte, visit func(n int64, stream string, text []byte) bool) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	return scanFile(ctx, f, indices, segmentStart, firstN, buf, visit)
}

func scanFile(ctx context.Context, f io.ReadSeeker, indices []int64, segmentStart, firstN int64, buf []byte, visit func(n int64, stream string, text []byte) bool) (bool, error) {
	current, err := seekToLine(f, indices, segmentStart, firstN)
	if err != nil {
		return false, err
	}
	scanner := newLineScanner(f, buf)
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

// ScanOffset counts newlines from startPos, up to linesToSkip or, when that is
// negative, to the end. It returns the offset reached and the count.
func ScanOffset(rs io.ReadSeeker, startPos int64, linesToSkip int) (int64, int, error) {
	if _, err := rs.Seek(startPos, io.SeekStart); err != nil {
		return startPos, 0, err
	}
	if linesToSkip < 0 {
		return scanAllLines(rs, startPos)
	}
	return scanToLine(rs, startPos, linesToSkip)
}

// scanAllLines counts the lines left, including a last one without a newline yet
// (a run still writing). Unlike bufio.Scanner it has no line length limit.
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

// scanToLine returns the byte offset after the linesToSkip-th newline.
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

// countNewlinesInBuf returns the offset after the linesToSkip-th newline, -1 when
// buf ends before it, and the updated count.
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

// seekToLine moves f, at the start of a segment whose first line is absolute
// line segmentStart, to absolute line max(line, segmentStart), returned as
// start. indices is the segment's sidecar index, or nil to skip linearly.
func seekToLine(f io.ReadSeeker, indices []int64, segmentStart, line int64) (start int64, err error) {
	start = max(line, segmentStart)
	if start == segmentStart {
		return start, nil
	}
	offset, err := calculateLineOffset(f, indices, start-segmentStart)
	if err == nil || errors.Is(err, io.EOF) {
		_, err = f.Seek(offset, io.SeekStart)
	}
	return start, err
}

func calculateLineOffset(rs io.ReadSeeker, indices []int64, localLine int64) (int64, error) {
	var baseOffset int64
	skip := localLine
	if len(indices) > 0 {
		chunkIdx := min(localLine/LogIndexInterval, int64(len(indices)-1))
		baseOffset = indices[chunkIdx]
		skip -= chunkIdx * LogIndexInterval
	}
	offset, _, err := ScanOffset(rs, baseOffset, int(skip))
	return offset, err
}
