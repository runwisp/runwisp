// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

const (
	defaultDiskCheckInterval int64 = 10 * 1024 * 1024 // 10 MB
)

// LogWriter writes a plain-text `.log` file and a hidden sidecar next to it
// (see logutil.MetaPath) with the line index and times, rotation metadata, frame
// history and chat. The sidecar is opened on its first record.
type LogWriter struct {
	mu       sync.Mutex
	mainPath string
	metaPath string // consolidated sidecar container (hidden)

	file     *os.File
	metaFile *os.File // nil until the first sidecar record is appended

	// indexStarted is whether this segment has begun its line index. Reset on
	// rotation.
	indexStarted bool

	maxSize  int64  // 0 = unlimited
	overflow string // model.LogOverflow* constants
	kill     func() // stops the run as log_overflow, for kill mode

	minFreeDisk       int64  // 0 = disabled
	logDir            string // for statfs calls
	lastDiskCheck     int64  // offset at last disk check
	diskCheckInterval int64  // bytes between probes; defaults to defaultDiskCheckInterval
	diskPressureHit   bool   // set once after the first threshold crossing
	onDiskPressure    func(free, min int64, killedTask bool)
	freeDisk          func(dir string) int64 // injected for tests; defaults to freeDiskSpace

	// createSegment is os.Create; tests inject a failure.
	createSegment func(path string) (*os.File, error)

	// renameFile is os.Rename; tests inject a failure.
	renameFile func(oldpath, newpath string) error

	lastTimeMs int64 // of the last time record

	currentOffset int64
	lineCount     int64
	totalProduced int64 // total bytes the process output (before any truncation)
	// The process's lines per stream, dropped ones included.
	stdoutLines atomic.Int64
	stderrLines atomic.Int64
	truncated   bool
	stopped     bool // drop_new mode or disk-full: no more writes accepted

	// Cumulative counts from rotated-away segments.
	rotatedLines int64
	rotatedBytes int64
	// prevSegmentStart is the global line number the .prev segment starts at, so
	// readers number it correctly after more than one rotation.
	prevSegmentStart int64

	now func() time.Time // injected wall-clock; never call time.Now() inline
}

type LogWriterOpts struct {
	LogPath  string
	MaxSize  int64  // 0 = unlimited
	Overflow string // model.LogOverflow* constants; defaults to drop_old
	// Kill stops the run in kill mode. The executor records it as log_overflow.
	Kill        func()
	MinFreeDisk int64 // 0 = disabled
	LogDir      string
	// OnDiskPressure fires once, when min_free_space first trips. killedTask means
	// the run was also stopped (kill mode). It is called under the writer's mutex,
	// so it must not block.
	OnDiskPressure func(free, min int64, killedTask bool)
	// Now stamps system lines; nil means time.Now.
	Now func() time.Time
}

func NewLogWriter(opts LogWriterOpts) (*LogWriter, error) {
	f, err := os.Create(opts.LogPath)
	if errors.Is(err, fs.ErrNotExist) {
		// A retention sweep may just have removed the directory as empty. Recreate it
		// once.
		if os.MkdirAll(filepath.Dir(opts.LogPath), 0755) == nil {
			f, err = os.Create(opts.LogPath)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create log file: %w", err)
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	// The sidecar is created lazily, so remove a stale one from the same path.
	metaPath := logutil.MetaPath(opts.LogPath)
	_ = os.Remove(metaPath)
	_ = os.Remove(logutil.PrevPath(opts.LogPath))

	return &LogWriter{
		mainPath:          opts.LogPath,
		metaPath:          metaPath,
		file:              f,
		maxSize:           opts.MaxSize,
		overflow:          cmp.Or(opts.Overflow, model.LogOverflowDropOld),
		kill:              opts.Kill,
		minFreeDisk:       opts.MinFreeDisk,
		logDir:            opts.LogDir,
		onDiskPressure:    opts.OnDiskPressure,
		diskCheckInterval: defaultDiskCheckInterval,
		freeDisk:          freeDiskSpace,
		createSegment:     os.Create,
		renameFile:        os.Rename,
		now:               now,
	}, nil
}

// WriteLineEvent appends one line and returns its absolute line number, or -1
// when the line was dropped. The number never goes back across rotations and is
// the `n` of log events on the bus.
func (w *LogWriter) WriteLineEvent(text, stream string) (int64, error) {
	switch stream {
	case logutil.StreamStdout:
		w.stdoutLines.Add(1)
	case logutil.StreamStderr:
		w.stderrLines.Add(1)
	}
	formatted := []byte(logutil.FormatLine(text, stream))
	lineNum, _, err := w.writeOneLine(formatted)
	return lineNum, err
}

// OutputLines counts the lines the process printed per stream, dropped ones
// included and system lines not.
func (w *LogWriter) OutputLines() (stdout, stderr int64) {
	return w.stdoutLines.Load(), w.stderrLines.Load()
}

// WriteFrameHistory stores the frame history of a commit group under its first
// line's number (anchor). Best-effort: a failure never affects the log.
func (w *LogWriter) WriteFrameHistory(anchor int64, frames [][]string) error {
	if len(frames) == 0 {
		return nil
	}
	rec, err := logutil.FrameRecord(anchor, frames)
	if err != nil {
		return fmt.Errorf("encode frame history: %w", err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stopped {
		return nil
	}
	if !w.ensureContainer() {
		return fmt.Errorf("create sidecar container")
	}
	if _, err := w.metaFile.Write(rec); err != nil {
		return fmt.Errorf("write frame history: %w", err)
	}
	return nil
}

// WriteChatBlock records a chat block's current state. It goes on after the
// size limit: a noisy command must not cost the operator the agent's answer.
func (w *LogWriter) WriteChatBlock(block model.ChatBlock) {
	rec, err := logutil.ChatRecord(block)
	if err != nil {
		slog.Warn("Failed to encode chat block", "err", err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.diskPressureHit {
		return
	}
	w.appendRecord(rec)
}

// writeOneLine is the single write path. It returns the line's number, or -1
// when it was dropped, a write error included.
func (w *LogWriter) writeOneLine(p []byte) (lineNum int64, written int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.totalProduced += int64(len(p))

	if w.stopped {
		return -1, len(p), nil
	}

	if w.checkDiskPressure() {
		return -1, len(p), nil
	}

	if w.handleSizeOverflow(p) {
		return -1, len(p), nil
	}

	// Read after any rotation, which changes both counters, and before the write.
	assignedN := w.rotatedLines + w.lineCount

	n, err := w.file.Write(p)
	if err != nil {
		// Stop the writer, so later lines drop cheaply instead of repeating the failing
		// syscall, and try to mark where output was lost.
		w.stopped = true
		w.truncated = true
		w.writeSystemLine(fmt.Sprintf("Log output stopped: write error (%v). Process continues running.", err))
		return -1, len(p), nil
	}

	if n > 0 {
		w.updateSidecarsAfterWrite()
		w.recordTime(w.now())
		w.currentOffset += int64(n)
		w.lineCount++
	}

	return assignedN, n, nil
}

// checkDiskPressure samples free disk space now and then and stops the writer
// when it is low. True means drop this write. Caller holds mu.
func (w *LogWriter) checkDiskPressure() bool {
	if w.minFreeDisk <= 0 || w.currentOffset-w.lastDiskCheck <= w.diskCheckInterval {
		return false
	}
	w.lastDiskCheck = w.currentOffset
	free := w.freeDisk(w.logDir)
	if free < 0 || free >= w.minFreeDisk {
		return false
	}
	killed := w.overflow == model.LogOverflowKill
	if killed {
		w.writeSystemLine(fmt.Sprintf(
			"Process killed: disk space critically low (%s free, minimum %s required); log_on_full=\"kill\".",
			config.FormatByteSize(free), config.FormatByteSize(w.minFreeDisk)))
	} else {
		w.writeSystemLine(fmt.Sprintf(
			"Log output stopped: disk space critically low (%s free, minimum %s required).",
			config.FormatByteSize(free), config.FormatByteSize(w.minFreeDisk)))
	}
	w.stopped = true
	w.truncated = true
	if killed && w.kill != nil {
		w.kill()
	}
	if !w.diskPressureHit {
		w.diskPressureHit = true
		if w.onDiskPressure != nil {
			w.onDiskPressure(free, w.minFreeDisk, killed)
		}
	}
	return true
}

// handleSizeOverflow applies the overflow policy when p would exceed maxSize.
// True means drop this write. Caller holds mu.
func (w *LogWriter) handleSizeOverflow(p []byte) bool {
	if w.maxSize <= 0 || w.currentOffset+int64(len(p)) <= w.maxSize {
		return false
	}
	switch w.overflow {
	case model.LogOverflowDropNew:
		w.writeSystemLine(fmt.Sprintf(
			"Log output truncated: exceeded log_max_size (%s). Process continues running.",
			config.FormatByteSize(w.maxSize)))
		w.stopped = true
		w.truncated = true
		return true
	case model.LogOverflowKill:
		w.writeSystemLine(fmt.Sprintf(
			"Process killed: log output exceeded log_max_size (%s).",
			config.FormatByteSize(w.maxSize)))
		w.truncated = true
		w.stopped = true
		if w.kill != nil {
			w.kill()
		}
		return true
	case model.LogOverflowDropOld:
		if err := w.rotateTail(); err != nil {
			slog.Error("Failed to rotate log file; log capture stopped", "err", err)
		}
		// rotateTail stops the writer on every failure: a broken rotation can no longer
		// enforce log_max_size.
		if w.stopped {
			return true
		}
	}
	return false
}

// ensureContainer opens the sidecar if needed. When it can't, the record is
// skipped and the log goes on. Caller holds mu.
func (w *LogWriter) ensureContainer() bool {
	if w.metaFile != nil {
		return true
	}
	f, err := os.OpenFile(w.metaPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		slog.Warn("Failed to create log sidecar container", "err", err)
		return false
	}
	w.metaFile = f
	return true
}

// appendRecord appends one sidecar record, best-effort. Caller holds mu.
func (w *LogWriter) appendRecord(rec []byte) {
	if len(rec) == 0 || !w.ensureContainer() {
		return
	}
	if _, err := w.metaFile.Write(rec); err != nil {
		slog.Warn("Failed to write log sidecar record", "err", err)
	}
}

// updateSidecarsAfterWrite must run before lineCount is incremented. Caller
// holds mu.
func (w *LogWriter) updateSidecarsAfterWrite() {
	// Index only full chunks, so a short log has no index records.
	if w.lineCount > 0 && w.lineCount%logutil.LogIndexInterval == 0 {
		w.ensureIndexBackfill()
		if w.indexStarted {
			w.appendRecord(logutil.IndexRecord(w.currentOffset))
		}
	}
}

// ensureIndexBackfill writes the index record of line 0 when the first full
// chunk is indexed. Caller holds mu.
func (w *LogWriter) ensureIndexBackfill() {
	if w.indexStarted {
		return
	}
	w.appendRecord(logutil.IndexRecord(0))
	w.indexStarted = true
}

// recordTime dates the line just written. Like updateSidecarsAfterWrite, it must
// run before lineCount is incremented. Caller holds mu.
func (w *LogWriter) recordTime(now time.Time) {
	ms := now.UnixMilli()
	if since := ms - w.lastTimeMs; since >= 0 && since < logutil.TimeResolution.Milliseconds() {
		return
	}
	w.lastTimeMs = ms
	w.appendRecord(logutil.LineTime{Line: w.rotatedLines + w.lineCount, UnixMs: ms}.Record())
}

func (w *LogWriter) writeSystemLine(msg string) {
	now := w.now()
	n, err := w.file.WriteString(logutil.SystemLine(now, msg))
	if err != nil {
		slog.Warn("Failed to write system log line", "err", err)
		return
	}
	w.recordTime(now)
	w.currentOffset += int64(n)
	w.lineCount++
}

// rotateTail moves the current segment to its hidden .prev slot, replacing the
// one there, and starts a new one. Caller holds mu.
func (w *LogWriter) rotateTail() error {
	// This segment starts at the count before its own lines are added.
	w.prevSegmentStart = w.rotatedLines
	w.rotatedLines += w.lineCount
	w.rotatedBytes += w.currentOffset

	if err := w.file.Sync(); err != nil {
		slog.Warn("Failed to sync log file before rotation", "err", err)
	}
	if err := w.file.Close(); err != nil {
		slog.Warn("Failed to close log file before rotation", "err", err)
	}

	// Rename replaces prevPath atomically. Removing it first would lose the
	// previous segment if the rename then fails.
	prevPath := logutil.PrevPath(w.mainPath)

	if err := w.renameFile(w.mainPath, prevPath); err != nil {
		w.rotatedLines -= w.lineCount
		w.rotatedBytes -= w.currentOffset
		var reopenErr error
		w.file, reopenErr = os.OpenFile(w.mainPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if reopenErr != nil {
			w.stopped = true
			slog.Error("Failed to re-open log file after rotation failure", "err", reopenErr)
			return fmt.Errorf("failed to rotate log: %w", err)
		}
		// The file is writable again, but without rotation it would grow past the cap,
		// so stop and say so inline.
		w.stopped = true
		w.truncated = true
		w.writeSystemLine(fmt.Sprintf("Log output stopped: log rotation failed (%v). Process continues running.", err))
		return fmt.Errorf("failed to rotate log: %w", err)
	}

	f, err := w.createSegment(w.mainPath)
	if err != nil {
		// w.file is closed, so every later write would fail.
		w.stopped = true
		w.truncated = true
		slog.Error("Failed to create new log file after rotation; log writer stopped", "err", err)
		return fmt.Errorf("failed to create new log file after rotation: %w", err)
	}
	w.file = f
	w.currentOffset = 0
	w.lineCount = 0
	// It tracks currentOffset. Left as is, the throttle would stay negative and the
	// disk would never be checked again in this run.
	w.lastDiskCheck = 0
	w.truncated = true

	if err := w.rewriteContainerForRotation(); err != nil {
		slog.Warn("Failed to rewrite log sidecar after rotation", "err", err)
	}

	// No system line about it: that would take a line number, and every rotation
	// would shift the numbers of the output further. Readers report the missing
	// lines from the rotation metadata, and Close says how much there was.
	return nil
}

// rewriteContainerForRotation keeps the sidecar's frame history and chat, which
// span the whole run, and the times of the lines still on disk. It drops the old
// segment's index, so repeated rotations don't grow it without bound. Caller
// holds mu.
func (w *LogWriter) rewriteContainerForRotation() error {
	old := logutil.ReadSidecar(w.mainPath)
	times := logutil.ReadLineTimes(w.mainPath, w.prevSegmentStart, w.rotatedLines)

	if w.metaFile != nil {
		_ = w.metaFile.Close() // its contents are truncated below
		w.metaFile = nil
	}
	w.indexStarted = false

	f, err := os.Create(w.metaPath) // truncates
	if err != nil {
		return fmt.Errorf("recreate sidecar container: %w", err)
	}
	w.metaFile = f

	var records []byte
	var errs []error
	for anchor, fr := range old.Frames {
		rec, err := logutil.FrameRecord(anchor, fr)
		if err != nil {
			errs = append(errs, fmt.Errorf("encode frame history: %w", err))
			continue
		}
		records = append(records, rec...)
	}
	for _, block := range old.Chat {
		records = append(records, logutil.RawChatRecord(block)...)
	}
	for _, t := range times {
		records = append(records, t.Record()...)
	}
	records = append(records, logutil.MetaRecord(logutil.LogMeta{
		RotatedLines: w.rotatedLines,
		RotatedBytes: w.rotatedBytes,
		PrevStart:    w.prevSegmentStart,
	})...)
	if _, err := w.metaFile.Write(records); err != nil {
		errs = append(errs, fmt.Errorf("write sidecar container: %w", err))
	}
	return errors.Join(errs...)
}

func (w *LogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.writeTotalProducedLine()

	// Final metadata saves readers from scanning the file. PrevStart must be
	// repeated: the last record wins, so leaving it out would reset where the .prev
	// segment starts.
	w.appendRecord(logutil.MetaRecord(logutil.LogMeta{
		RotatedLines: w.rotatedLines,
		RotatedBytes: w.rotatedBytes,
		PrevStart:    w.prevSegmentStart,
		FinalLines:   w.lineCount,
		Finalized:    true,
	}))

	// The .prev segment must stay: it is part of the run's output until retention
	// deletes the run, and a Station run's log archive includes it.

	return errors.Join(append(syncAndClose(w.file), syncAndClose(w.metaFile)...)...)
}

// syncAndClose accepts a nil f, which was never opened.
func syncAndClose(f *os.File) []error {
	if f == nil {
		return nil
	}
	return []error{f.Sync(), f.Close()}
}

// writeTotalProducedLine says how much was produced when any of it was dropped.
// Caller holds mu.
func (w *LogWriter) writeTotalProducedLine() {
	if !w.truncated {
		return
	}
	if w.maxSize > 0 {
		w.writeSystemLine(fmt.Sprintf(
			"Total process output: %s (limit: %s).",
			config.FormatByteSize(w.totalProduced), config.FormatByteSize(w.maxSize)))
	} else {
		w.writeSystemLine(fmt.Sprintf(
			"Total process output: %s.",
			config.FormatByteSize(w.totalProduced)))
	}
}

// freeDiskSpace returns the bytes available at path, or -1 if the check fails.
func freeDiskSpace(path string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return -1
	}
	return int64(stat.Bavail) * int64(stat.Bsize) //nolint:unconvert // Bsize is uint32 on macOS
}
