// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// GetLogPage fetches log lines from absolute line from; a negative one counts
// from the end. limit <= 0 lets the server pick.
func (c *Client) GetLogPage(ctx context.Context, runID string, from, limit int64) (server.LogPageBody, error) {
	q := url.Values{}
	q.Set("from", strconv.FormatInt(from, 10))
	if limit > 0 {
		q.Set("limit", strconv.FormatInt(limit, 10))
	}
	var page server.LogPageBody
	err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/runs/%s/log?%s", runID, q.Encode()), nil, &page)
	return page, err
}

// GetLogRaw streams the whole raw log. The caller must close it.
func (c *Client) GetLogRaw(ctx context.Context, runID string) (io.ReadCloser, error) {
	path := fmt.Sprintf("/api/runs/%s/log/raw", runID)
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// GetLogLineHistory fetches the earlier frames of the progress bar or redraw
// that settled at line n, or an empty slice.
func (c *Client) GetLogLineHistory(ctx context.Context, runID string, n int64) ([][]string, error) {
	path := fmt.Sprintf("/api/runs/%s/log/line/%d/history", runID, n)
	body, err := doJSONAs[server.LogLineHistoryBody](ctx, c, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	return body.Frames, nil
}

// SearchLogsOptions: zero values pick the server defaults (substring match,
// case-insensitive, 200 hits).
type SearchLogsOptions struct {
	Query         string
	Regex         bool
	CaseSensitive bool
	RunID         string    // optional — empty means search every run of the task
	ActiveSince   time.Time // only runs still going, or ended at or after
	CreatedBefore time.Time
	Limit         int    // 0 = server default
	Cursor        string // opaque continuation token from a previous response
}

// SearchLogs searches a task's logs. The returned cursor is empty when the scan
// reached the last run.
func (c *Client) SearchLogs(ctx context.Context, taskName string, opts SearchLogsOptions) (server.LogSearchBody, error) {
	q := url.Values{}
	q.Set("q", opts.Query)
	if opts.Regex {
		q.Set("regex", "true")
	}
	if opts.CaseSensitive {
		q.Set("case", "true")
	}
	if opts.RunID != "" {
		q.Set("runId", opts.RunID)
	}
	if !opts.ActiveSince.IsZero() {
		q.Set("activeSince", opts.ActiveSince.Format(time.RFC3339Nano))
	}
	if !opts.CreatedBefore.IsZero() {
		q.Set("createdBefore", opts.CreatedBefore.Format(time.RFC3339Nano))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	}
	// Not doJSON: the server may search for longer than its timeout.
	ctx, cancel := context.WithTimeout(ctx, server.LogSearchTimeout+10*time.Second)
	defer cancel()
	var body server.LogSearchBody
	raw, err := c.Call(ctx, http.MethodGet, fmt.Sprintf("/api/tasks/%s/log/search?%s", taskName, q.Encode()), nil, math.MaxInt64)
	if err != nil {
		return body, err
	}
	err = json.Unmarshal(raw, &body)
	return body, err
}
