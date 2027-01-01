// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logsearch"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

const (
	// LogSearchRunPageSize bounds the runs scanned per request; the cursor
	// continues from there.
	LogSearchRunPageSize = 50

	// LogSearchTimeout ends a scan that would otherwise go on long after the HTTP
	// write timeout has failed the response.
	LogSearchTimeout = 60 * time.Second
)

type LogSearchInput struct {
	TaskName      string    `path:"taskName" minLength:"1" maxLength:"100" pattern:"^[a-zA-Z0-9._:-]+$" doc:"Task name"`
	RunID         string    `query:"runId" doc:"Restrict the search to one run (ULID). Empty searches every non-deleted run of the task."`
	Q             string    `query:"q" minLength:"1" maxLength:"1024" doc:"Substring (or regex when regex=true) to search for"`
	Regex         bool      `query:"regex" doc:"Treat q as an RE2 regular expression"`
	CaseSensitive bool      `query:"case" doc:"Match case-sensitively (default is case-insensitive)"`
	FirstPerRun   bool      `query:"firstPerRun" doc:"Return only the first matching line of each run, to find which runs match"`
	ActiveSince   time.Time `query:"activeSince" doc:"Only search runs still going, or ended at or after this RFC3339 time"`
	CreatedBefore time.Time `query:"createdBefore" doc:"Only search runs created at or before this RFC3339 time"`
	Limit         int       `query:"limit" minimum:"1" maximum:"1000" doc:"Max hits returned (default 200)"`
	Cursor        string    `query:"cursor" doc:"Opaque continuation token returned by a previous call"`
}

// LogSearchHit mirrors logsearch.Hit, which keeps that package out of the OpenAPI
// schema.
type LogSearchHit struct {
	RunID  string `json:"runId" doc:"ULID of the run containing this line"`
	N      int64  `json:"n" doc:"Absolute line number within the run"`
	Stream string `json:"stream" doc:"Stream identifier (stdout/stderr/system)"`
	Text   string `json:"text" doc:"Matched line content without trailing newline"`
	TS     int64  `json:"ts" doc:"Run created_at in Unix milliseconds (used for newest-first sort)"`
}

type LogSearchBody struct {
	Items       []LogSearchHit `json:"items" doc:"Hits ordered newest-run-first, then ascending line within a run"`
	NextCursor  string         `json:"nextCursor,omitempty" doc:"Opaque token to fetch the next page; empty when the scan is exhausted"`
	Exhausted   bool           `json:"exhausted" doc:"True when no further runs / lines need scanning"`
	ScannedRuns int            `json:"scannedRuns" doc:"Number of runs visited by this request"`
}

type LogSearchOutput struct {
	Body LogSearchBody
}

func (srv *Server) humaSearchLogs(ctx context.Context, input *LogSearchInput) (*LogSearchOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, LogSearchTimeout)
	defer cancel()

	matcherFactory, err := buildMatcherFactory(input.Q, input.Regex, input.CaseSensitive)
	if err != nil {
		return nil, err
	}

	cursor, err := decodeSearchCursor(input.Cursor)
	if err != nil {
		return nil, huma.Error400BadRequest("Invalid cursor")
	}

	var boundary storage.LogSearchBoundary
	var resumeRunID string
	var firstN int64
	if cursor != nil {
		boundary = storage.LogSearchBoundary{CreationKey: cursor.CreationKey, ID: cursor.RunID, Include: !cursor.After}
		if !cursor.After {
			resumeRunID, firstN = cursor.RunID, cursor.NextN
		}
	}

	boundary.ActiveSince, boundary.CreatedBefore = input.ActiveSince, input.CreatedBefore

	rows, err := srv.resolveSearchRuns(ctx, input, boundary)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return &LogSearchOutput{Body: LogSearchBody{Items: []LogSearchHit{}, Exhausted: true}}, nil
	}

	runs := make([]logsearch.RunRef, 0, len(rows))
	for _, row := range rows {
		runs = append(runs, logsearch.RunRef{
			ID: row.ID, CreatedAt: row.CreatedAt,
			LogPath: logutil.ResolveRunLogPath(srv.opts.LogDir, row.TaskName, row.ID, row.CreatedAt),
		})
	}

	hits, scanCursor, scanned, err := logsearch.ScanTask(ctx, runs, matcherFactory, logsearch.ScanOpts{MaxHits: input.Limit, FirstPerRun: input.FirstPerRun}, resumeRunID, firstN)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// The client went away mid-scan, so there is nothing to log.
			return nil, huma.Error408RequestTimeout("Search cancelled")
		}
		slog.Error("Log search failed", "task", input.TaskName, "err", err)
		return nil, huma.Error500InternalServerError("Search failed")
	}

	wire := make([]LogSearchHit, len(hits))
	for i, h := range hits {
		wire[i] = LogSearchHit(h)
	}

	next := searchContinuation(rows, scanCursor, input.RunID == "")

	return &LogSearchOutput{Body: LogSearchBody{
		Items:       wire,
		NextCursor:  next,
		Exhausted:   next == "",
		ScannedRuns: scanned,
	}}, nil
}

func searchContinuation(rows []storage.LogSearchRun, scanCursor *logsearch.Cursor, taskWide bool) string {
	if scanCursor != nil {
		for _, row := range rows {
			if row.ID == scanCursor.RunID {
				return encodeSearchCursor(searchCursor{RunID: row.ID, CreationKey: row.CreationKey, NextN: scanCursor.NextN})
			}
		}
	}
	if taskWide && len(rows) == LogSearchRunPageSize {
		last := rows[len(rows)-1]
		return encodeSearchCursor(searchCursor{RunID: last.ID, CreationKey: last.CreationKey, After: true})
	}
	return ""
}

// resolveSearchRuns returns a newest-first window of the task's runs, or the one
// run the request names.
func (srv *Server) resolveSearchRuns(ctx context.Context, input *LogSearchInput, boundary storage.LogSearchBoundary) ([]storage.LogSearchRun, error) {
	if input.RunID != "" {
		run, err := srv.getRunByID(ctx, input.RunID)
		if err != nil {
			if errors.Is(err, errInvalidRunID) {
				return nil, huma.Error400BadRequest("Invalid run ID")
			}
			return nil, mapDomainError(ctx, err, "Failed to load run")
		}
		// A run of another task is not found here.
		if run.TaskName != input.TaskName {
			return nil, huma.Error404NotFound("Run not found")
		}
		return []storage.LogSearchRun{{RunRef: storage.RunRef{
			ID: run.ID, TaskName: run.TaskName, CreatedAt: run.CreatedAt,
		}}}, nil
	}

	runs, err := srv.opts.DB.ListLogSearchRuns(ctx, input.TaskName, LogSearchRunPageSize, boundary)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to list runs")
	}
	if _, configured := srv.runService.tasks.Get(input.TaskName); len(runs) == 0 && !configured {
		// A removed task keeps its runs, so only one without any is unknown.
		_, kept, err := srv.opts.DB.ListRuns(ctx, storage.RunQuery{Limit: 1, Filter: model.RunFilter{TaskName: input.TaskName}})
		if err == nil && kept == 0 {
			return nil, huma.Error404NotFound("Task not found")
		}
	}
	return runs, nil
}

// buildMatcherFactory makes a matcher per scan goroutine, since a matcher has a
// scratch buffer that can't be shared.
func buildMatcherFactory(q string, regex, caseSensitive bool) (func() logsearch.Matcher, error) {
	// Check once up front, so a bad regex is a 400.
	if _, err := logsearch.NewMatcher(q, regex, caseSensitive); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	return func() logsearch.Matcher {
		m, _ := logsearch.NewMatcher(q, regex, caseSensitive)
		return m
	}, nil
}

// searchCursor names the next run and line to scan, or the last run of a fully
// scanned window (After).
type searchCursor struct {
	CreationKey string `json:"c,omitempty"`
	RunID       string `json:"r"`
	NextN       int64  `json:"n,omitempty"`
	After       bool   `json:"a,omitempty"`
}

// The cursor is opaque to the client and need only survive one server build.
func encodeSearchCursor(c searchCursor) string {
	data, _ := json.Marshal(c)
	return base64.URLEncoding.EncodeToString(data)
}

func decodeSearchCursor(raw string) (*searchCursor, error) {
	if raw == "" {
		return nil, nil
	}
	data, err := base64.URLEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	var c searchCursor
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.RunID == "" || c.NextN < 0 {
		return nil, errors.New("invalid search position")
	}
	return &c, nil
}
