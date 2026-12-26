// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

const (
	// liveLineBuffer bounds the live lines held for a slow subscription. Dropped
	// ones are on disk and read back from there, so nothing is lost.
	liveLineBuffer = 4096
	logBatchWindow = 50 * time.Millisecond
	diskReadLines  = 1000
)

type logSubscription struct {
	sess    *session
	replyTo string
	path    string
	next    int64 // the next line to send
	limit   int64 // 0 = none
	sent    int64
	batch   []protocol.LogLine
	size    int
	budget  int
}

// streamLog replays from disk, then follows live. It subscribes before the disk
// read, and a line is on disk before it is published, so the two meet without a
// gap: missing lines are read back from disk. Only rotated-away lines are a
// gap.
func (s *session) streamLog(ctx context.Context, id string, req protocol.LogSubscribe) (any, error) {
	run, err := s.client.lookupRun(ctx, req.ExecutionID)
	if err != nil {
		return nil, err
	}
	ctx, done, err := s.track(ctx, id)
	if err != nil {
		return nil, err
	}
	defer done()
	return s.streamRun(ctx, id, run, req.FromLine, req.Limit, req.Follow)
}

// track registers a streaming command so cancel can end it. An id already
// running is refused: it would take over the first one's cancel.
func (s *session) track(ctx context.Context, id string) (_ context.Context, done func(), err error) {
	s.mu.Lock()
	if _, dup := s.subs[id]; dup {
		s.mu.Unlock()
		return nil, nil, newError(protocol.ErrorCodeInvalid, "command id %q is already running", id)
	}
	ctx, cancel := context.WithCancel(ctx)
	s.subs[id] = cancel
	s.mu.Unlock()
	return ctx, func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
		cancel()
	}, nil
}

func (s *session) streamRun(ctx context.Context, id string, run *model.Run, from, limit int64, follow bool) (protocol.LogSubscribeResult, error) {
	path := logutil.ResolveRunLogPath(s.client.deps.LogDir, run.TaskName, run.ID, run.CreatedAt)
	sub := &logSubscription{
		sess:    s,
		replyTo: id,
		path:    path,
		next:    startLine(path, from),
		limit:   limit,
		budget:  s.params.maxFrameBytes / 2,
	}

	var live <-chan events.LogLineEvent
	var finished <-chan struct{}
	if follow && !run.Status.IsTerminal() {
		var stop func()
		live, finished, stop = followRun(s.client.deps.EventBus, run.ID)
		defer stop()
	}
	// The run may have ended before the subscriptions above existed.
	ended := s.client.runEnded(ctx, run)

	err := sub.replay()
	switch {
	case err != nil:
		return sub.fail(err)
	case sub.full(), ended:
		return sub.end(protocol.LogSubscribeStopDone), nil
	case !follow:
		return sub.end(protocol.LogSubscribeStopCaughtUp), nil
	}
	return sub.tail(ctx, live, finished)
}

// startLine resolves fromLine: a negative one asks for the last -fromLine
// lines.
func startLine(path string, from int64) int64 {
	if from >= 0 {
		return from
	}
	_, first, total, err := logutil.ReadLineRange(path, 0, 1)
	if err != nil {
		return 0
	}
	return logutil.ResolveStartLine(from, first, total)
}

func (client *Client) runEnded(ctx context.Context, run *model.Run) bool {
	if run.Status.IsTerminal() {
		return true
	}
	fresh, err := client.deps.RunRepo.GetRun(ctx, run.ID)
	return err == nil && fresh.Status.IsTerminal()
}

func followRun(bus events.Subscriber, runID string) (<-chan events.LogLineEvent, <-chan struct{}, func()) {
	live := make(chan events.LogLineEvent, liveLineBuffer)
	stopLines := bus.Subscribe(events.EventLogLine, func(e events.Event) {
		if le, ok := e.Data.(events.LogLineEvent); ok && le.RunID == runID {
			events.SendDropOldest(live, le, nil)
		}
	})
	finished, stopEnd := events.RunEnded(bus, runID)
	return live, finished, func() {
		stopLines()
		stopEnd()
	}
}

func (sub *logSubscription) tail(ctx context.Context, live <-chan events.LogLineEvent, finished <-chan struct{}) (protocol.LogSubscribeResult, error) {
	ticker := time.NewTicker(logBatchWindow)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return sub.end(protocol.LogSubscribeStopCancelled), nil
		case <-finished:
			// Every line is on disk before the run ends: read to the end.
			if err := sub.replay(); err != nil {
				return sub.fail(err)
			}
			return sub.end(protocol.LogSubscribeStopDone), nil
		case le := <-live:
			if !sub.addLive(le) {
				return sub.fail(errSessionClosed)
			}
			if sub.full() {
				return sub.end(protocol.LogSubscribeStopDone), nil // stops at the limit
			}
		case <-ticker.C:
			if !sub.flush() {
				return sub.fail(errSessionClosed)
			}
		}
	}
}

func (s *session) unsubscribe(id string) {
	s.mu.Lock()
	cancel := s.subs[id]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (sub *logSubscription) replay() error {
	for !sub.full() {
		records, firstAvailable, _, err := logutil.ReadLineRange(sub.path, sub.next, diskReadLines)
		if err != nil {
			return err
		}
		if sub.next < firstAvailable {
			sub.gap(firstAvailable)
		}
		before := sub.next
		if !sub.addRecords(records) {
			return errSessionClosed
		}
		if sub.next == before {
			return nil
		}
	}
	return nil
}

func (sub *logSubscription) addRecords(records []logutil.LogLineRecord) bool {
	for _, r := range records {
		if sub.full() {
			break
		}
		if r.LineNum >= sub.next && !sub.add(protocol.LogLine{N: r.LineNum, Ts: r.UnixMs, Stream: protocol.LogStream(r.Stream), Text: r.Text}) {
			return false
		}
	}
	return true
}

// addLive takes one live line. If the live buffer dropped lines before it,
// those are read back from disk first.
func (sub *logSubscription) addLive(le events.LogLineEvent) bool {
	if le.LineNum > sub.next {
		if err := sub.replay(); err != nil {
			return false
		}
		if sub.next < le.LineNum && !sub.full() {
			sub.gap(le.LineNum) // not on disk any more
		}
	}
	if le.LineNum < sub.next || sub.full() {
		return true
	}
	return sub.add(protocol.LogLine{N: le.LineNum, Ts: le.Timestamp, Stream: protocol.LogStream(le.Stream), Text: le.Text, Continued: le.Continued})
}

// lineFrameOverhead is a generous estimate of a line's JSON framing.
const lineFrameOverhead = 96

// add appends a line, sending the batch first when the frame would outgrow its
// budget. A line too long on its own is cut and marked truncated, so it never
// fails the subscription.
func (sub *logSubscription) add(line protocol.LogLine) bool {
	text, size := jsonTextCut(line.Text, sub.budget-lineFrameOverhead)
	if len(text) < len(line.Text) {
		line.Text, line.Truncated = text, true
	}
	lineSize := size + lineFrameOverhead
	if len(sub.batch) > 0 && sub.size+lineSize > sub.budget && !sub.flush() {
		return false
	}
	sub.batch = append(sub.batch, line)
	sub.size += lineSize
	sub.next = line.N + 1
	sub.sent++
	return true
}

// gap reports that lines [next, to) can't be sent, then skips them.
func (sub *logSubscription) gap(to int64) {
	if !sub.flush() {
		return
	}
	_ = sub.sess.send(typeLogLines, "", sub.replyTo, protocol.LogLines{Lines: []protocol.LogLine{}, Gap: &protocol.LogGap{From: sub.next, To: to}})
	sub.next = to
}

func (sub *logSubscription) flush() bool {
	if len(sub.batch) == 0 {
		return true
	}
	err := sub.sess.send(typeLogLines, "", sub.replyTo, protocol.LogLines{Lines: sub.batch})
	// send encoded the batch already, so its array is free to reuse.
	sub.batch, sub.size = sub.batch[:0], 0
	return err == nil
}

func (sub *logSubscription) full() bool {
	return sub.limit > 0 && sub.sent >= sub.limit
}

// end sends what is batched and returns the result. A reached limit wins over
// whatever else ended it.
func (sub *logSubscription) end(stopped protocol.LogSubscribeStop) protocol.LogSubscribeResult {
	sub.flush()
	if sub.full() {
		stopped = protocol.LogSubscribeStopLimit
	}
	return protocol.LogSubscribeResult{NextLine: sub.next, Stopped: stopped}
}

// fail reports only a log the daemon couldn't read: a closed session can't take
// a result.
func (sub *logSubscription) fail(err error) (protocol.LogSubscribeResult, error) {
	if !errors.Is(err, errSessionClosed) {
		sub.flush()
	}
	return protocol.LogSubscribeResult{}, err
}

// jsonTextCut returns the longest prefix of s whose JSON encoding fits limit
// bytes, and an upper bound on its size: HTML characters, control bytes,
// U+2028, U+2029 and invalid UTF-8 take 6 bytes each.
func jsonTextCut(s string, limit int) (string, int) {
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		w := size
		switch {
		case r == utf8.RuneError && size == 1, r < 0x20, r == '<', r == '>', r == '&', r == '\u2028', r == '\u2029':
			w = 6
		case r == '"', r == '\\':
			w = 2
		}
		if n+w > limit {
			return s[:i], n
		}
		n += w
		i += size
	}
	return s, n
}
