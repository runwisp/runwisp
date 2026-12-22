// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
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
	// defaultDiskCheckInterval is how many bytes between disk-space probes.
	defaultDiskCheckInterval int64 = 10 * 1024 * 1024 // 10 MB
)

// LogWriter writes log output to a plain-text `.log` file, accompanied by a
// single hidden sidecar container (see logutil.MetaPath) that holds the line
// index, rotation metadata and progress-bar frame history.
//
// The container is created lazily: nothing is written to it until the run
// produces something worth recording — the segment crosses LogIndexInterval
// lines (1024), an in-place frame group settles, or the run closes (final
// metadata). A short ten-line cron run therefore leaves just its `.log` plus a
// container holding a single metadata record, and a plain `ls` of the log
// directory shows only the `.log`.
type LogWriter struct {
	mu       sync.Mutex
	mainPath string
	metaPath string // consolidated sidecar container (hidden)

	file     *os.File
	metaFile *os.File // nil until the first sidecar record is appended

	// indexStarted reports whether the current segment has begun recording the
	// line index (i.e. crossed LogIndexInterval lines and backfilled the chunk-0
	// entry). Reset to false on rotation.
	indexStarted bool

	// Size limiting
	maxSize  int64  // 0 = unlimited
	overflow string // model.LogOverflow* constants
	kill     func() // stops the run as log_overflow, for kill mode

	// Disk space monitoring
	minFreeDisk       int64  // 0 = disabled
	logDir            string // for statfs calls
	lastDiskCheck     int64  // offset at last disk check
	diskCheckInterval int64  // bytes between probes; defaults to defaultDiskCheckInterval
	diskPressureHit   bool   // set once after the first threshold crossing
	onDiskPressure    func(free, min int64, killedTask bool)
	freeDisk          func(dir string) int64 // injected for tests; defaults to freeDiskSpace

	// createSegment creates the fresh log file after a drop_old rotation moves
	// the old segment into .prev. Injected for tests to simulate a create
	// failure (e.g. ENOSPC) immediately following a successful rename;
	// defaults to os.Create.
	createSegment func(path string) (*os.File, error)

	// renameFile moves the current segment into its .prev slot during
	// rotation. Injected for tests to simulate a rename failure; defaults to
	// os.Rename.
	renameFile func(oldpath, newpath string) error

	// State
	currentOffset int64
	lineCount     int64
	totalProduced int64 // total bytes the process output (before any truncation)
	// stdoutLines and stderrLines count the process's lines per stream, dropped
	// ones included, like totalProduced.
	stdoutLines atomic.Int64
	stderrLines atomic.Int64
	truncated   bool
	stopped     bool // drop_new mode or disk-full: no more writes accepted

	// Rotation bookkeeping: cumulative counts from rotated-away files
	rotatedLines int64
	rotatedBytes int64
	// prevSegmentStart is the global line number the segment currently sitting in
	// the .prev slot started at (rotatedLines just before the most recent
	// rotation). Persisted so readers number .prev correctly after 2+ rotations.
	prevSegmentStart int64

	now func() time.Time // injected wall-clock; never call time.Now() inline
}

// LogWriterOpts configures a LogWriter.
type LogWriterOpts struct {
	LogPath  string
	MaxSize  int64  // 0 = unlimited
	Overflow string // model.LogOverflow* constants; defaults to drop_old
	// Kill stops the run for kill mode (log_max_size and disk-pressure). The
	// executor records the run as log_overflow, not stopped.
	Kill        func()
	MinFreeDisk int64 // 0 = disabled
	LogDir      string
	// OnDiskPressure fires once per writer when min_free_space first trips.
	// killedTask reports whether the writer also cancelled the task because
	// Overflow == kill. Invoked synchronously under the writer's mutex,
	// so the callback must not block.
	OnDiskPressure func(free, min int64, killedTask bool)
	// Now is the wall-clock source for system lines; nil defaults to time.Now.
	Now func() time.Time
}

func NewLogWriter(opts LogWriterOpts) (*LogWriter, error) {
	f, err := os.Create(opts.LogPath)
	if errors.Is(err, fs.ErrNotExist) {
		// The caller made the directory just before this, but a retention or
		// purge sweep may have removed it again as empty. Recreate it once.
		if os.MkdirAll(filepath.Dir(opts.LogPath), 0755) == nil {
			f, err = os.Create(opts.LogPath)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create log file: %w", err)
	}

	overflow := opts.Overflow
	if overflow == "" {
		overflow = model.LogOverflowDropOld
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	// The sidecar container is created lazily. Make sure no stale container or
	// rotated-away segment from a prior run lingers at the same paths.
	metaPath := logutil.MetaPath(opts.LogPath)
	_ = os.Remove(metaPath)
	_ = os.Remove(logutil.PrevPath(opts.LogPath))

	return &LogWriter{
		mainPath:          opts.LogPath,
		metaPath:          metaPath,
		file:              f,
		maxSize:           opts.MaxSize,
		overflow:          overflow,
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

// WriteLineEvent appends a single line for the given stream and returns the
// absolute line number assigned by the writer (rotated_lines + line_count).
// Returns -1 when the line is silently dropped (writer stopped, drop_new,
// kill, disk-low, write error). The returned number is monotonically
// non-decreasing across rotations and is the canonical `n` for log events on
// the bus.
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

// OutputLines reports how many lines the process printed on stdout and on
// stderr, counting lines the log dropped. System lines are not counted.
func (w *LogWriter) OutputLines() (stdout, stderr int64) {
	return w.stdoutLines.Load(), w.stderrLines.Load()
}

// WriteFrameHistory appends the whole-region frame history for a settled commit
// group, keyed to the group's first committed line number (anchor). The sidecar
// container is opened lazily on the first call, so logs without any in-place
// output never create one. Best-effort and supplementary: a write failure is
// returned but never affects the durable log.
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

// WriteChatBlock records the current state of a chat block. It goes on after the
// log has hit its size limit: a noisy command must not cost the operator the
// agent's answer. Best-effort, like every sidecar record.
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

// writeOneLine is the single mutex-guarded write path. Returns the absolute
// line number assigned (or -1 if the line was dropped, including a genuine
// write error, which is treated as a drop like disk-pressure and size-overflow
// rather than surfaced to the caller) plus the bytes written (len(p) for drops).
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

	// Capture the assigned line number AFTER any rotation (which may have
	// reset lineCount and bumped rotatedLines), BEFORE the write+increment.
	assignedN := w.rotatedLines + w.lineCount

	n, err := w.file.Write(p)
	if err != nil {
		// A genuine write error gets the same treatment as disk-pressure and
		// size-overflow: stop the writer so every later line drops cheaply
		// instead of repeating the same failing syscall for the rest of the
		// run, and leave a SYSTEM line marking where output was lost (best
		// effort — if the file is truly unusable this write fails too and is
		// swallowed, same as any other writeSystemLine caller).
		w.stopped = true
		w.truncated = true
		w.writeSystemLine(fmt.Sprintf("Log output stopped: write error (%v). Process continues running.", err))
		return -1, len(p), nil
	}

	if n > 0 {
		w.updateSidecarsAfterWrite()
		w.currentOffset += int64(n)
		w.lineCount++
	}

	return assignedN, n, nil
}

// checkDiskPressure periodically samples free disk space and stops the writer
// when it drops below minFreeDisk. Fires OnDiskPressure once per writer
// instance on the first threshold crossing. Must be called with mu held.
// Returns true when the caller should drop the current write.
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

// handleSizeOverflow checks whether writing p would exceed the per-run maxSize
// cap and enforces the configured overflow policy. Must be called with mu held.
// Returns true when the caller should drop the current write.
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
		// rotateTail sets w.stopped on every rotation failure, even when w.file
		// is still writable, since a broken rotation can no longer enforce
		// log_max_size. Drop the current write like any other post-stop write.
		if w.stopped {
			return true
		}
	}
	return false
}

// ensureContainer lazily opens the sidecar container for appending. Returns
// false (logging once) when the container cannot be created; callers then skip
// the record — sidecar data is best-effort and its loss never affects the log.
// Caller must hold mu.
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

// appendRecord appends one framed sidecar record, opening the container if
// needed. Best-effort: failures are logged and swallowed. Caller must hold mu.
func (w *LogWriter) appendRecord(rec []byte) {
	if len(rec) == 0 || !w.ensureContainer() {
		return
	}
	if _, err := w.metaFile.Write(rec); err != nil {
		slog.Warn("Failed to write log sidecar record", "err", err)
	}
}

// updateSidecarsAfterWrite records line-index entries following a successful
// line write. Must be called with mu held, before lineCount is incremented.
func (w *LogWriter) updateSidecarsAfterWrite() {
	// Index policy: record a chunk offset only once the segment has produced a
	// full chunk. Below that, the container holds no index records. The first
	// crossing backfills the chunk-0 index entry.
	if w.lineCount > 0 && w.lineCount%logutil.LogIndexInterval == 0 {
		w.ensureIndexBackfill()
		if w.indexStarted {
			w.appendRecord(logutil.IndexRecord(w.currentOffset))
		}
	}
}

// ensureIndexBackfill writes the chunk-0 index record the first time the segment
// crosses LogIndexInterval lines, so readers can still locate line 0.
// Subsequent calls are no-ops. Caller must hold mu.
func (w *LogWriter) ensureIndexBackfill() {
	if w.indexStarted {
		return
	}
	// Chunk-0 index: line 0 sits at offset 0 in the segment.
	w.appendRecord(logutil.IndexRecord(0))
	w.indexStarted = true
}

func (w *LogWriter) writeSystemLine(msg string) {
	n, err := w.file.WriteString(logutil.SystemLine(w.now(), msg))
	if err != nil {
		slog.Warn("Failed to write system log line", "err", err)
		return
	}
	w.currentOffset += int64(n)
	w.lineCount++
}

// rotateTail rotates the current log file to keep only the most recent output.
// The rotated-away segment is renamed to its hidden .prev slot. The sidecar
// container is rewritten to preserve run-scoped frame history while resetting
// the segment-scoped line index; the new segment re-records its index lazily if
// and when it crosses the threshold. Caller must hold mu.
func (w *LogWriter) rotateTail() error {
	// The segment about to move into .prev started at the current cumulative
	// count; capture it before folding this segment's lines into the total.
	w.prevSegmentStart = w.rotatedLines
	w.rotatedLines += w.lineCount
	w.rotatedBytes += w.currentOffset

	if err := w.file.Sync(); err != nil {
		slog.Warn("Failed to sync log file before rotation", "err", err)
	}
	if err := w.file.Close(); err != nil {
		slog.Warn("Failed to close log file before rotation", "err", err)
	}

	// os.Rename atomically replaces an existing prevPath, so it is not removed
	// first: that would destroy the previous segment if the rename then fails.
	prevPath := logutil.PrevPath(w.mainPath)

	if err := w.renameFile(w.mainPath, prevPath); err != nil {
		// Undo accumulation and re-open the original log for appending.
		w.rotatedLines -= w.lineCount
		w.rotatedBytes -= w.currentOffset
		var reopenErr error
		w.file, reopenErr = os.OpenFile(w.mainPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if reopenErr != nil {
			w.stopped = true
			slog.Error("Failed to re-open log file after rotation failure", "err", reopenErr)
			return fmt.Errorf("failed to rotate log: %w", err)
		}
		// The file is writable again, but rotation (what enforces log_max_size)
		// is broken, so continuing would grow the log past the cap. Stop capture
		// and say so inline, the same treatment a write error gets.
		w.stopped = true
		w.truncated = true
		w.writeSystemLine(fmt.Sprintf("Log output stopped: log rotation failed (%v). Process continues running.", err))
		return fmt.Errorf("failed to rotate log: %w", err)
	}

	f, err := w.createSegment(w.mainPath)
	if err != nil {
		// The old segment is already in .prev and w.file is closed, so every
		// later write would fail against the closed handle. Stop the writer,
		// mirroring the reopen-failure branch above.
		w.stopped = true
		w.truncated = true
		slog.Error("Failed to create new log file after rotation; log writer stopped", "err", err)
		return fmt.Errorf("failed to create new log file after rotation: %w", err)
	}
	w.file = f
	w.currentOffset = 0
	w.lineCount = 0
	// lastDiskCheck tracks currentOffset, so reset it too or the
	// (currentOffset - lastDiskCheck) throttle stays negative and disk-pressure
	// checks never fire again for the rest of the run.
	w.lastDiskCheck = 0
	w.truncated = true

	// Rewrite the container: keep frame history, reset the index, persist the
	// new rotation counts so readers can compute virtual offsets.
	if err := w.rewriteContainerForRotation(); err != nil {
		slog.Warn("Failed to rewrite log sidecar after rotation", "err", err)
	}

	w.writeSystemLine(fmt.Sprintf(
		"Log rotated: output exceeded log_max_size (%s). Earlier output truncated.",
		config.FormatByteSize(w.maxSize)))

	return nil
}

// rewriteContainerForRotation truncates the sidecar container and rewrites it
// with the run-scoped frame history and chat (which span the whole run) plus a
// fresh rotation-metadata record. Segment-scoped index records are dropped; the new
// segment re-records them lazily. This keeps the container from growing
// without bound across repeated rotations. Caller must hold mu.
func (w *LogWriter) rewriteContainerForRotation() error {
	old := logutil.ReadSidecar(w.mainPath)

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

	// Persist finalized metadata so readers never need to scan the file. This
	// also creates the container for short runs that produced no index/frames.
	// PrevStart must be carried forward from the last rotation (see
	// rewriteContainerForRotation) — sidecar records are last-write-wins, so
	// omitting it here would zero out the .prev segment's real start line the
	// moment the run ends.
	w.appendRecord(logutil.MetaRecord(logutil.LogMeta{
		RotatedLines: w.rotatedLines,
		RotatedBytes: w.rotatedBytes,
		PrevStart:    w.prevSegmentStart,
		FinalLines:   w.lineCount,
		Finalized:    true,
	}))

	var errs []error
	if w.file != nil {
		if err := w.file.Sync(); err != nil {
			errs = append(errs, err)
		}
		if err := w.file.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if w.metaFile != nil {
		if err := w.metaFile.Sync(); err != nil {
			errs = append(errs, err)
		}
		if err := w.metaFile.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	// The `.prev` segment (if any) is NOT removed here: retention accounts
	// for its size and deletes it with the run (see
	// internal/runtime/retention.go, softdelete_purger.go), and a station
	// run's log archive includes it before the upload deletes it
	// (logutil.Segments). Deleting it on every Close would destroy the
	// pre-rotation output of a run the instant it ends, before an operator
	// can ever view or download it.

	return errors.Join(errs...)
}

// writeTotalProducedLine appends a system summary of total bytes produced when
// any output was truncated. Caller must hold mu.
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

// freeDiskSpace returns available bytes on the filesystem containing path,
// or -1 if the check fails.
func freeDiskSpace(path string) int64 {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return -1
	}
	return int64(stat.Bavail) * int64(stat.Bsize) //nolint:unconvert // Bsize is uint32 on macOS
}
