// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server/logstream"
)

// StreamRunEvents opens an SSE connection to the unified /api/events/stream feed and
// delivers parsed run events on the returned channel. The stream also carries
// system/config/notification events, which the parser ignores. The channel is
// closed when the context is cancelled or the stream ends.
//
// lastEventID, when non-empty, is sent as the lastEventId query param so a
// reconnecting caller resumes the replay from the last event it saw instead
// of silently losing everything that fired during the gap — pass the ID
// field of the last RunStreamEvent this caller received.
func (c *Client) StreamRunEvents(ctx context.Context, lastEventID string) (<-chan RunStreamEvent, error) {
	path := "/api/events/stream"
	if lastEventID != "" {
		path += "?lastEventId=" + lastEventID
	}
	return streamSSE(ctx, c, path, 32, func(f sseFrame) (RunStreamEvent, bool) {
		return RunStreamEvent{Type: f.event, ID: f.id, Data: json.RawMessage(f.data)}, f.event != ""
	}, nil)
}

// LogStreamMsgKind discriminates the line-stream message types delivered to
// callers of StreamLogLines.
type LogStreamMsgKind int

const (
	LogStreamMsgKindLine LogStreamMsgKind = iota
	LogStreamMsgKindRegion
	LogStreamMsgKindRotated
	LogStreamMsgKindDropped
	LogStreamMsgKindDone
	LogStreamMsgKindErr
)

// LogStreamMsg is a tagged union of events emitted on the line-based SSE
// channel. Exactly one of the fields matching Kind is populated; others are
// the zero value.
type LogStreamMsg struct {
	Kind     LogStreamMsgKind
	Line     server.LogLineEntry
	Region   logstream.LogRegionSSEEvent
	Rotated  logstream.LogRotatedEvent
	Dropped  logstream.LogDroppedEvent
	Done     logstream.LogDoneEvent
	ErrValue error
}

// StreamLogLines opens the line-based SSE log stream. Each delivered message
// is one of the documented kinds (line / rotated / dropped / done / err).
// The channel is closed after a Done message, after Err, or after ctx is
// cancelled. fromLine is the absolute line anchor; negative values count
// from the end (e.g. -1000 returns the last 1000 lines as backfill).
func (c *Client) StreamLogLines(ctx context.Context, runID string, fromLine int64) (<-chan LogStreamMsg, error) {
	path := fmt.Sprintf("/api/runs/%s/log/stream?from=%d", runID, fromLine)
	return streamSSE(ctx, c, path, 64, func(f sseFrame) (LogStreamMsg, bool) {
		return parseLogStreamFrame(f.event, f.data)
	}, func(err error) LogStreamMsg {
		return LogStreamMsg{Kind: LogStreamMsgKindErr, ErrValue: err}
	})
}

// parseLogStreamFrame decodes one SSE event into a LogStreamMsg. The default
// (empty event name) is "line" per the SSE spec, but our server always names
// events explicitly; an unrecognised event is silently dropped (returns
// ok=false).
func parseLogStreamFrame(event, data string) (LogStreamMsg, bool) {
	var msg LogStreamMsg
	var payload any
	switch event {
	case "line", "":
		msg.Kind, payload = LogStreamMsgKindLine, &msg.Line
	case "region":
		msg.Kind, payload = LogStreamMsgKindRegion, &msg.Region
	case "rotated":
		msg.Kind, payload = LogStreamMsgKindRotated, &msg.Rotated
	case "dropped":
		msg.Kind, payload = LogStreamMsgKindDropped, &msg.Dropped
	case "done":
		msg.Kind, payload = LogStreamMsgKindDone, &msg.Done
	default:
		return LogStreamMsg{}, false
	}
	if err := json.Unmarshal([]byte(data), payload); err != nil {
		return LogStreamMsg{}, false
	}
	return msg, true
}

// RunStreamEvent is the client-side SSE dispatch frame: event type + raw JSON
// payload, plus the frame's id (empty when the server sent none — pings and
// notification updates carry no id and stay out of the resume sequence).
type RunStreamEvent struct {
	Type string
	ID   string
	Data json.RawMessage
}
