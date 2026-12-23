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
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/logstream"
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

// followRunLog streams runID's log from line `from` (negative counts from the
// end) until the run ends, re-opening the stream without repeating or losing a
// line. done=false with a nil error means ctx was cancelled.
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
	highest, done = drainLogStream(ch, taskName, runID, from, onLine)
	return highest, done, nil
}

func runNotPersistedYet(err error) bool {
	return apiclient.IsHTTPStatus(err, http.StatusNotFound)
}

// drainLogStream forwards one connection's lines, skipping those below `from`. It
// returns the highest line forwarded (from-1 when none) and whether the run ended.
// A read error is treated like a clean close: a proxy cutting the stream is a
// blip, and the caller re-opens.
func drainLogStream(ch <-chan apiclient.LogStreamMsg, taskName, runID string, from int64, onLine func(server.LogLineEntry)) (highest int64, done bool) {
	highest = from - 1
	for msg := range ch {
		switch msg.Kind {
		case apiclient.LogStreamMsgKindLine:
			if msg.Line.N < from {
				continue
			}
			onLine(msg.Line)
			highest = max(highest, msg.Line.N)
		case apiclient.LogStreamMsgKindDropped:
			warnDroppedLines(taskName, runID, msg.Dropped)
		case apiclient.LogStreamMsgKindDone:
			return highest, true
		case apiclient.LogStreamMsgKindErr:
			slog.Debug("Log stream connection lost; re-opening", "run", runID, "err", msg.ErrValue)
			return highest, false
		}
	}
	return highest, false
}

// writeLogLine sends stderr lines to errOut and the rest, RunWisp's own system
// lines included, to out.
func writeLogLine(out, errOut io.Writer, stream, text, prefix string) {
	if stream == logutil.StreamStderr {
		out = errOut
	}
	fmt.Fprintln(out, prefix+text)
}

// warnDroppedLines reports lines the daemon dropped because this client read too
// slowly, so a gap never passes unremarked.
func warnDroppedLines(taskName, runID string, d logstream.LogDroppedEvent) {
	slog.Warn("Log lines dropped: the output was read too slowly",
		"task", taskName, "run", runID, "count", d.Count, "after_line", d.After)
}
