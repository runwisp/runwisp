// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	ssePrefixEvent = "event: "
	ssePrefixData  = "data: "
	ssePrefixID    = "id: "
)

// doSSE performs a GET request expecting an SSE stream.
// The returned response must be closed by the caller.
func (c *Client) doSSE(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create SSE request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	return c.send(c.streamClient, req)
}

// streamSSE opens the SSE stream at path and delivers every frame decode
// accepts until the stream ends or ctx is cancelled, then closes the channel.
// onErr, if not nil, turns a read error into a last message.
func streamSSE[T any](ctx context.Context, c *Client, path string, buffer int, decode func(sseFrame) (T, bool), onErr func(error) T) (<-chan T, error) {
	resp, err := c.doSSE(ctx, path)
	if err != nil {
		return nil, err
	}
	ch := make(chan T, buffer)
	send := func(msg T) bool {
		select {
		case ch <- msg:
			return true
		case <-ctx.Done():
			return false
		}
	}
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		err := readSSEFrames(resp.Body, func(f sseFrame) bool {
			msg, ok := decode(f)
			return !ok || send(msg)
		})
		if err != nil && onErr != nil {
			send(onErr(err))
		}
	}()
	return ch, nil
}

// sseFrame is one complete SSE event: the lines up to a blank line, with
// multi-line data joined by "\n".
type sseFrame struct {
	event, id, data string
}

// readSSEFrames reads SSE frames from body and hands each one carrying data to
// emit until the body ends or emit returns false. id:/event:/data: lines are
// folded into the frame; retry:, comments and unknown lines are ignored. It
// returns the read error, if any.
func readSSEFrames(body io.Reader, emit func(sseFrame) bool) error {
	scanner := bufio.NewScanner(body)
	// A backfill burst can carry up to a 64 KiB log line plus JSON overhead;
	// 256 KiB is a comfortable headroom.
	scanner.Buffer(make([]byte, 0, 256*1024), 1024*1024)

	var frame sseFrame
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				frame.data = strings.Join(data, "\n")
				if !emit(frame) {
					return nil
				}
			}
			frame, data = sseFrame{}, data[:0]
		case strings.HasPrefix(line, ssePrefixID):
			frame.id = strings.TrimPrefix(line, ssePrefixID)
		case strings.HasPrefix(line, ssePrefixEvent):
			frame.event = strings.TrimPrefix(line, ssePrefixEvent)
		case strings.HasPrefix(line, ssePrefixData):
			data = append(data, strings.TrimPrefix(line, ssePrefixData))
		}
	}
	return scanner.Err()
}
