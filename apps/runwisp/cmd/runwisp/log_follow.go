// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// followPace paces followRunLog's re-opens of a run's log stream.
//
// maxStalls bounds consecutive opens that find nothing (a 404, or a stream that
// closes empty). A just-triggered run is persisted asynchronously, so the first
// opens may find no run; stallBackoff gives its row time to land.
//
// quietAfter separates a stall from a quiet run: the server closes streams after
// server.LogStreamTimeout, so one that stayed open this long was live and must
// not spend the stall budget.
type followPace struct {
	maxStalls    int
	stallBackoff time.Duration
	quietAfter   time.Duration
}

var defaultFollowPace = followPace{maxStalls: 50, stallBackoff: 100 * time.Millisecond, quietAfter: time.Second}

var errLogStreamStalled = errors.New("log stream never became available")

// followRunLog streams runID's log from line `from` until the run ends, re-opening
// the stream without repeating or losing a line. done=false with a nil error means
// ctx was cancelled.
func followRunLog(ctx context.Context, client *apiclient.Client, taskName, runID string, from int64, pace followPace, onLine func(server.LogLineEntry)) (bool, error) {
	stalls := 0
	for {
		opened := time.Now()
		highest, done, err := followOnce(ctx, client, taskName, runID, from, onLine)
		if ctx.Err() != nil {
			return false, nil // interrupted — stop reconnecting
		}
		if done {
			return true, err
		}

		switch {
		case highest >= from:
			// Re-open from the next unseen line; progress resets the stall budget.
			from = highest + 1
			stalls = 0
			continue
		case time.Since(opened) >= pace.quietAfter:
			stalls = 0
			continue
		}

		// The run was just triggered and its row lags the response. Giving up here would
		// swallow its output silently.
		stalls++
		if stalls > pace.maxStalls {
			return false, errLogStreamStalled
		}
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(pace.stallBackoff):
		}
	}
}

// followOnce opens one log stream and drains it. done means the loop must stop
// and err says why. A 404 is not an error here: the run's row has not landed yet,
// which counts as a stall.
func followOnce(ctx context.Context, client *apiclient.Client, taskName, runID string, from int64, onLine func(server.LogLineEntry)) (highest int64, done bool, err error) {
	ch, err := client.StreamLogLines(ctx, runID, from)
	if runNotPersistedYet(err) {
		return from - 1, false, nil
	}
	if err != nil {
		return from - 1, true, fmt.Errorf("open log stream: %w", err)
	}
	next, done := drainLogStream(ch, from, onLine, func(next, until int64) (int64, error) {
		return fillLogGap(ctx, client, taskName, runID, next, until, onLine)
	})
	return next - 1, done, nil
}

// fillLogGap forwards the lines next..until-1 from the stored log. The stream skips
// ahead when a client reads slower than the run prints, but a line is on disk
// before it is streamed. It returns the line to go on from: until, unless a
// request failed.
func fillLogGap(ctx context.Context, client *apiclient.Client, taskName, runID string, next, until int64, onLine func(server.LogLineEntry)) (int64, error) {
	for next < until {
		page, err := client.GetLogPage(ctx, runID, next, min(until-next, server.LogPageMaxLimit))
		if err != nil {
			return next, err
		}
		got := until
		if len(page.Lines) > 0 {
			got = min(page.Lines[0].N, until)
		}
		if got > next {
			slog.Warn("Log lines are missing: the log rotated before they could be read",
				"task", taskName, "run", runID, "count", got-next, "from_line", next)
			next = got
		}
		for _, l := range page.Lines {
			if l.N >= next && l.N < until {
				onLine(l)
				next = l.N + 1
			}
		}
	}
	return next, nil
}

func runNotPersistedYet(err error) bool {
	return apiclient.IsHTTPStatus(err, http.StatusNotFound)
}

// drainLogStream forwards one connection's lines in order, each once, starting at
// next. It returns the line to go on from and whether the run ended. A read error
// is treated like a clean close: a proxy cutting the stream is a blip, and the
// caller re-opens.
func drainLogStream(ch <-chan apiclient.LogStreamMsg, next int64, onLine func(server.LogLineEntry), fill func(next, until int64) (int64, error)) (_ int64, done bool) {
	for msg := range ch {
		var err error
		switch msg.Kind {
		case apiclient.LogStreamMsgKindLine:
			if next, err = fill(next, msg.Line.N); err == nil && msg.Line.N == next {
				onLine(msg.Line)
				next++
			}
		case apiclient.LogStreamMsgKindDropped:
			next, err = fill(next, msg.Dropped.After+1)
		case apiclient.LogStreamMsgKindDone:
			return next, true
		case apiclient.LogStreamMsgKindErr:
			err = msg.ErrValue
		}
		if err != nil {
			slog.Debug("Log stream connection lost; re-opening", "err", err)
			return next, false
		}
	}
	return next, false
}

// writeLogLine sends stderr lines to errOut and the rest, RunWisp's own system
// lines included, to out.
func writeLogLine(out, errOut io.Writer, stream, text, prefix string) {
	if stream == logutil.StreamStderr {
		out = errOut
	}
	fmt.Fprintln(out, prefix+text)
}
