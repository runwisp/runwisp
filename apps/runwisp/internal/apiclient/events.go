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

// StreamRunEvents delivers the run events of /api/events/stream until ctx is
// cancelled or the stream ends, then closes the channel. A non-empty
// lastEventID (the ID of the last event received) replays what was missed.
func (c *Client) StreamRunEvents(ctx context.Context, lastEventID string) (<-chan RunStreamEvent, error) {
	path := "/api/events/stream"
	if lastEventID != "" {
		path += "?lastEventId=" + lastEventID
	}
	return streamSSE(ctx, c, path, 32, func(f sseFrame) (RunStreamEvent, bool) {
		return RunStreamEvent{Type: f.event, ID: f.id, Data: json.RawMessage(f.data)}, f.event != ""
	}, nil)
}

type LogStreamMsgKind int

const (
	LogStreamMsgKindLine LogStreamMsgKind = iota
	LogStreamMsgKindRegion
	LogStreamMsgKindRotated
	LogStreamMsgKindDropped
	LogStreamMsgKindDone
	LogStreamMsgKindErr
)

// LogStreamMsg is one event of the line stream; only the fields of its Kind are
// set.
type LogStreamMsg struct {
	Kind     LogStreamMsgKind
	Line     server.LogLineEntry
	Region   logstream.LogRegionSSEEvent
	Rotated  logstream.LogRotatedEvent
	Dropped  logstream.LogDroppedEvent
	Done     logstream.LogDoneEvent
	ErrValue error
}

// StreamLogLines streams a run's log from absolute line fromLine; a negative one
// counts from the end. The channel closes after Done, Err or a cancelled ctx.
func (c *Client) StreamLogLines(ctx context.Context, runID string, fromLine int64) (<-chan LogStreamMsg, error) {
	path := fmt.Sprintf("/api/runs/%s/log/stream?from=%d", runID, fromLine)
	return streamSSE(ctx, c, path, 64, func(f sseFrame) (LogStreamMsg, bool) {
		return parseLogStreamFrame(f.event, f.data)
	}, func(err error) LogStreamMsg {
		return LogStreamMsg{Kind: LogStreamMsgKindErr, ErrValue: err}
	})
}

// parseLogStreamFrame returns ok=false for an event it doesn't know.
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

// RunStreamEvent is one SSE event. ID is empty for pings and notification
// updates, which stay out of the resume sequence.
type RunStreamEvent struct {
	Type string
	ID   string
	Data json.RawMessage
}
