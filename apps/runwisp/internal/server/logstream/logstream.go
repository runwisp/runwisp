// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package logstream runs one SSE connection to a run's log: backfill from disk
// from the requested anchor, then live lines from the event bus. The server
// package owns the routes.
package logstream

import (
	"context"
	"sync"

	"log/slog"

	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// PendingBufferLimit bounds the live lines waiting while the backfill is sent.
// Past it the oldest are evicted and reported in a `dropped` event, so the live
// tail stays right.
const PendingBufferLimit = 4096

// RegionBufferLimit bounds the waiting live-region frames. Each frame replaces the
// one before, so the oldest is dropped without a notice. They have their own
// buffer so they never evict a committed line.
const RegionBufferLimit = 256

// LogLineSSEEvent is the `line` event. The event types' names are the API's schema
// names, and huma/sse picks each event's name by its type.
type LogLineSSEEvent struct {
	N          int64  `json:"n" doc:"Absolute line number"`
	Ts         int64  `json:"ts" doc:"Unix milliseconds timestamp, up to 100 ms early for a line read back from the log; 0 if unavailable"`
	Stream     string `json:"stream" doc:"Stream identifier (stdout/stderr/system)"`
	Text       string `json:"text" doc:"Line content without trailing newline"`
	Continued  bool   `json:"continued,omitempty" doc:"True if this segment continues an oversized split line"`
	FrameCount int    `json:"frameCount,omitempty" doc:"Number of recorded prior frames if this line is a settled progress bar / redraw anchor; 0 otherwise"`
}

// LogRegionSSEEvent is a snapshot of output that still animates (a `\r` progress
// bar, a multi-line redraw). It has no line number: clients show it as an overlay
// per (Stream, Epoch), replace it on each event and never store it. Empty Rows
// clears it.
type LogRegionSSEEvent struct {
	Stream string   `json:"stream" doc:"Stream identifier (stdout/stderr)"`
	Epoch  int      `json:"epoch" doc:"Region generation; bumps on screen reset so stale frames can be discarded"`
	Rows   []string `json:"rows" doc:"Current frame of the region, one entry per row; empty clears the overlay"`
}

// LogRotatedEvent: rotation dropped the lines below FirstAvailable.
type LogRotatedEvent struct {
	FirstAvailable int64 `json:"firstAvailable" doc:"Lowest line number still on disk after rotation"`
}

// LogDroppedEvent: the pending buffer overflowed.
type LogDroppedEvent struct {
	After int64 `json:"after" doc:"Highest line number observed before drops occurred"`
	Count int64 `json:"count" doc:"Number of line events dropped due to overflow"`
}

// LogDoneEvent ends a stream. FinalLine is the last line sent.
type LogDoneEvent struct {
	FinalLine int64  `json:"finalLine" doc:"Last line number emitted before the run terminated"`
	Status    string `json:"status" doc:"Reason the stream is closing (e.g. 'ended')"`
}

// RunGetter lets Run read the run again AFTER subscribing, in case it ended
// between the handler's lookup and the subscription.
type RunGetter interface {
	GetRun(context.Context, string) (*model.Run, error)
}

type StreamConfig struct {
	Send        sse.Sender
	LogPath     string
	RunID       string
	Bus         *events.Bus
	DB          RunGetter // nil skips the post-subscribe run-state recheck
	AnchorFrom  int64
	ReplayLimit int64
	RunEnded    bool
}

// Run subscribes to the bus into a bounded buffer, backfills from disk, then
// drains the buffer and follows live events until the run ends.
func Run(ctx context.Context, cfg StreamConfig) {
	s := newStreamer(cfg.Send, cfg.LogPath)
	s.streamLoop(ctx, cfg.RunID, cfg.Bus, cfg.DB, cfg.AnchorFrom, cfg.ReplayLimit, cfg.RunEnded)
}

type streamer struct {
	logPath  string
	send     sse.Sender
	lastSent int64
}

func newStreamer(send sse.Sender, logPath string) *streamer {
	return &streamer{
		logPath:  logPath,
		send:     send,
		lastSent: -1,
	}
}

// emitLine skips lines up to lastSent, which both backfill and live may deliver.
func (s *streamer) emitLine(line LogLineSSEEvent) error {
	if line.N <= s.lastSent {
		return nil
	}
	// ID, not IDString: it leaves line 0 without an id, as clients expect.
	if err := s.send(sse.Message{ID: int(line.N), Data: line}); err != nil { //nolint:staticcheck // see above
		return err
	}
	s.lastSent = line.N
	return nil
}

func lineFromBus(le events.LogLineEvent) LogLineSSEEvent {
	return LogLineSSEEvent{
		N:          le.LineNum,
		Ts:         le.Timestamp,
		Stream:     le.Stream,
		Text:       le.Text,
		Continued:  le.Continued,
		FrameCount: le.FrameCount,
	}
}

func regionFromBus(re events.LogRegionEvent) LogRegionSSEEvent {
	return LogRegionSSEEvent{
		Stream: re.Stream,
		Epoch:  re.Epoch,
		Rows:   re.Rows,
	}
}

func lineFromRecord(rec logutil.LogLineRecord, frameCount int) LogLineSSEEvent {
	return LogLineSSEEvent{
		N:          rec.LineNum,
		Ts:         rec.UnixMs,
		Stream:     rec.Stream,
		Text:       rec.Text,
		FrameCount: frameCount,
	}
}

// resolveBackfillAnchor turns from into a line number: negative counts from the
// end, and rotated lines are skipped.
func resolveBackfillAnchor(from, replayLimit, totalLines, firstAvailable int64) int64 {
	from = logutil.ResolveStartLine(from, firstAvailable, totalLines)
	// Too large a window replays its newest lines. The live loop resumes at the
	// true end, so the oldest ones would leave a gap.
	if replayLimit > 0 && totalLines-from > replayLimit {
		from = totalLines - replayLimit
		if from < firstAvailable {
			from = firstAvailable
		}
	}
	return from
}

// streamDropTracker counts dropped lines. The bus handler writes it on the
// publisher's goroutine while the SSE loop reads, so every access holds mu.
type streamDropTracker struct {
	mu    sync.Mutex
	after int64 // highest dropped line number (-1 = none)
	count int64 // total dropped since last flush
}

func (dt *streamDropTracker) recordDrop(lineNum int64) {
	dt.mu.Lock()
	defer dt.mu.Unlock()
	dt.count++
	if lineNum > dt.after {
		dt.after = lineNum
	}
}

// snapshot doesn't reset the count.
func (dt *streamDropTracker) snapshot() (after, count int64) {
	dt.mu.Lock()
	defer dt.mu.Unlock()
	return dt.after, dt.count
}

// commitSent subtracts the drops already reported. Those recorded since the
// snapshot stay for the next notice.
func (dt *streamDropTracker) commitSent(count int64) {
	dt.mu.Lock()
	defer dt.mu.Unlock()
	dt.count -= count
	if dt.count <= 0 {
		dt.count = 0
		dt.after = -1
	}
}

func (s *streamer) streamLoop(ctx context.Context, runID string, bus *events.Bus, db RunGetter, anchorFrom, replayLimit int64, runEnded bool) {
	pendingCh := make(chan events.LogLineEvent, PendingBufferLimit)
	regionCh := make(chan events.LogRegionEvent, RegionBufferLimit)
	dt := &streamDropTracker{after: -1}

	// Subscribe before reading the disk, so no live line is missed.
	unsubLine := bus.Subscribe(events.EventLogLine, makeLineHandler(runID, pendingCh, dt))
	defer unsubLine()
	unsubRegion := bus.Subscribe(events.EventLogRegion, makeRegionHandler(runID, regionCh))
	defer unsubRegion()
	terminalCh, unsubEnd := events.RunEnded(bus, runID)
	defer unsubEnd()

	backfill, firstAvailable, totalLines, err := logutil.ReadLineRange(s.logPath, anchorFrom, replayLimit)
	if err != nil {
		slog.Warn("SSE: backfill read failed", "runID", runID, "err", err)
	}
	resolvedAnchor := resolveBackfillAnchor(anchorFrom, replayLimit, totalLines, firstAvailable)
	// The read started at anchorFrom, but too large a gap moved the anchor to the
	// tail. Read again from there, or emitBackfill would drop the whole slice.
	if len(backfill) > 0 && resolvedAnchor > backfill[0].LineNum {
		if reBackfill, reFirst, _, reErr := logutil.ReadLineRange(s.logPath, resolvedAnchor, replayLimit); reErr == nil {
			backfill, firstAvailable = reBackfill, reFirst
		}
	}
	// A finished run keeps its rewind too. Read once per connection.
	frameCounts := logutil.ReadFrameHistoryCounts(s.logPath)
	if err := s.emitBackfill(backfill, resolvedAnchor, firstAvailable, frameCounts); err != nil {
		return
	}

	// The run may have ended before we subscribed, and its event was missed. The
	// database settles that, so the stream doesn't hang.
	terminal := runEnded
	if !terminal && db != nil {
		if r, getErr := db.GetRun(ctx, runID); getErr == nil && r != nil && r.Status == model.PhaseEnded {
			terminal = true
		}
	}

	if terminal {
		s.sendTerminalEvents(pendingCh, dt)
		return
	}
	s.runLiveLoop(ctx, pendingCh, regionCh, terminalCh, dt)
}

func makeLineHandler(runID string, pendingCh chan events.LogLineEvent, dt *streamDropTracker) func(events.Event) {
	return func(e events.Event) {
		le, ok := e.Data.(events.LogLineEvent)
		if !ok || le.RunID != runID {
			return
		}
		bufferLogLine(le, pendingCh, dt)
	}
}

func makeRegionHandler(runID string, regionCh chan events.LogRegionEvent) func(events.Event) {
	return func(e events.Event) {
		re, ok := e.Data.(events.LogRegionEvent)
		if !ok || re.RunID != runID {
			return
		}
		// A frame replaces the one before, so a dropped one isn't counted.
		events.SendDropOldest(regionCh, re, nil)
	}
}

// bufferLogLine evicts the oldest line when the buffer is full and records it in
// dt.
func bufferLogLine(le events.LogLineEvent, pendingCh chan events.LogLineEvent, dt *streamDropTracker) {
	select {
	case pendingCh <- le:
	default:
		select {
		case dropped := <-pendingCh:
			dt.recordDrop(dropped.LineNum)
		default:
		}
		select {
		case pendingCh <- le:
		default:
			dt.recordDrop(le.LineNum)
		}
	}
}

// emitBackfill sends the rotated notice, if any, and the lines from
// resolvedAnchor.
func (s *streamer) emitBackfill(backfill []logutil.LogLineRecord, resolvedAnchor, firstAvailable int64, frameCounts map[int64]int) error {
	if firstAvailable > 0 {
		if err := s.send(sse.Message{Data: LogRotatedEvent{FirstAvailable: firstAvailable}}); err != nil {
			return err
		}
	}
	for _, rec := range backfill {
		if rec.LineNum < resolvedAnchor {
			continue
		}
		if err := s.emitLine(lineFromRecord(rec, frameCounts[rec.LineNum])); err != nil {
			return err
		}
	}
	return nil
}

// drainPendingCh sends what is buffered, without blocking.
func (s *streamer) drainPendingCh(pendingCh <-chan events.LogLineEvent) error {
	for {
		select {
		case le := <-pendingCh:
			if err := s.emitLine(lineFromBus(le)); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// sendTerminalEvents sends the buffered lines, the drop notice and the final done
// event.
func (s *streamer) sendTerminalEvents(pendingCh <-chan events.LogLineEvent, dt *streamDropTracker) {
	if err := s.drainPendingCh(pendingCh); err != nil {
		return
	}
	if after, count := dt.snapshot(); count > 0 {
		_ = s.send(sse.Message{Data: LogDroppedEvent{After: after, Count: count}})
	}
	_ = s.send(sse.Message{Data: LogDoneEvent{FinalLine: s.lastSent, Status: "ended"}})
}

// handleLiveLine sends a line and any pending drop notice; false on a send error.
func (s *streamer) handleLiveLine(le events.LogLineEvent, dt *streamDropTracker) bool {
	if err := s.emitLine(lineFromBus(le)); err != nil {
		return false
	}
	if after, count := dt.snapshot(); count > 0 {
		if err := s.send(sse.Message{Data: LogDroppedEvent{After: after, Count: count}}); err != nil {
			return false
		}
		dt.commitSent(count)
	}
	return true
}

// runLiveLoop runs until ctx ends, terminalCh fires or a send fails.
func (s *streamer) runLiveLoop(ctx context.Context, pendingCh <-chan events.LogLineEvent, regionCh <-chan events.LogRegionEvent, terminalCh <-chan struct{}, dt *streamDropTracker) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-terminalCh:
			s.sendTerminalEvents(pendingCh, dt)
			return
		case le := <-pendingCh:
			if !s.handleLiveLine(le, dt) {
				return
			}
		case re := <-regionCh:
			// No SSE id, so a region never becomes a resume cursor: a reconnect
			// resumes from the last committed line.
			if err := s.send(sse.Message{Data: regionFromBus(re)}); err != nil {
				return
			}
		}
	}
}
