// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
	"github.com/runwisp/runwisp/apps/runwisp/internal/textutil"
)

const grepDefaultMatches = 50

// grepMatch is a `logs --grep --json` line. RunCreatedAt is there because a
// match names a run the reader hasn't seen.
type grepMatch struct {
	Type         string    `json:"type"`
	Task         string    `json:"task"`
	RunID        string    `json:"runId"`
	RunCreatedAt time.Time `json:"runCreatedAt"`
	N            int64     `json:"n"`
	Stream       string    `json:"stream"`
	Text         string    `json:"text"`
}

func (m grepMatch) String() string {
	return fmt.Sprintf("%s  %s  %s:%d  %s", localTime(&m.RunCreatedAt), m.Task, m.RunID, m.N, m.Text)
}

// grepResult is the outcome of a search, and its closing --json line. More
// means the limit cut it short.
type grepResult struct {
	Type         string `json:"type"`
	Matches      int    `json:"matches"`
	SearchedRuns int    `json:"searchedRuns"`
	More         bool   `json:"more"`
}

// grepOptions is what to search for. Since and Until are as the caller wrote them.
type grepOptions struct {
	Pattern string
	Since   string
	Until   string
}

// grepLimit reads -n as a number of matches.
func grepLimit(opts logsOptions) (int, error) {
	switch {
	case opts.Follow:
		return 0, errors.New("--grep searches finished output, so it can't be combined with --follow")
	case opts.Head || opts.Lines == 0:
		return 0, errors.New("with --grep, -n is how many matches to show: use a number above 0")
	case opts.Lines < 0:
		return grepDefaultMatches, nil
	}
	return int(opts.Lines), nil
}

func runLogsGrep(ctx context.Context, out, errOut io.Writer, f Flags, rf remoteFlags, args []string, search grepOptions, opts logsOptions) error {
	limit, err := grepLimit(opts)
	if err != nil {
		return err
	}
	matches, res, err := grepLogs(ctx, f, rf, args, search, limit)
	if err != nil {
		return err
	}
	if opts.JSON {
		enc := json.NewEncoder(out)
		for _, m := range matches {
			if err := enc.Encode(m); err != nil {
				return err
			}
		}
		return enc.Encode(res)
	}
	for _, m := range matches {
		if _, err := fmt.Fprintln(out, m); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(errOut, res.summary(search.Pattern))
	return err
}

func (r grepResult) summary(pattern string) string {
	runs := textutil.Count(r.SearchedRuns, "run", "runs")
	switch {
	case r.More:
		return fmt.Sprintf("Showing the first %d matches, newest run first. There are more: raise -n, name a task, or shorten --since.", r.Matches)
	case r.Matches == 0:
		return fmt.Sprintf("No line matches %q in the %s searched.", pattern, runs)
	}
	return fmt.Sprintf("%s in the %s searched.", textutil.Count(r.Matches, "match", "matches"), runs)
}

func (o grepOptions) query(now time.Time) (apiclient.SearchLogsOptions, error) {
	q := apiclient.SearchLogsOptions{Query: o.Pattern, Regex: true}
	if o.Pattern == "" {
		return q, errors.New("--grep needs a pattern")
	}
	var err error
	if q.ActiveSince, err = parseWhen("--since", o.Since, now, false); err != nil {
		return q, err
	}
	q.CreatedBefore, err = parseWhen("--until", o.Until, now, true)
	return q, err
}

// grepLogs searches every kept run of the named tasks, or just the named runs,
// and returns the first limit matches: newest run first, lines in order.
func grepLogs(ctx context.Context, f Flags, rf remoteFlags, args []string, search grepOptions, limit int) ([]grepMatch, grepResult, error) {
	res := grepResult{Type: "summary"}
	query, err := search.query(time.Now())
	if err != nil {
		return nil, res, err
	}
	client, baseURL, tasks, err := connectAndListTasks(ctx, f, rf)
	if err != nil {
		return nil, res, err
	}
	scopes, err := grepScopes(ctx, client, baseURL, tasks, args, search.Since != "" || search.Until != "")
	if err != nil {
		return nil, res, err
	}

	var matches []grepMatch
	for _, s := range scopes {
		query.RunID = s.runID
		found, err := res.searchScope(ctx, client, s.task, query, limit+1)
		if err != nil {
			return nil, res, fmt.Errorf("search logs of %q: %w", s.task, err)
		}
		matches = append(matches, found...)
	}
	slices.SortStableFunc(matches, func(a, b grepMatch) int { return b.RunCreatedAt.Compare(a.RunCreatedAt) })
	if len(matches) > limit {
		matches, res.More = matches[:limit], true
	}
	res.Matches = len(matches)
	return matches, res, nil
}

// grepScope is a task to search, or one run of it.
type grepScope struct{ task, runID string }

func grepScopes(ctx context.Context, client *apiclient.Client, baseURL string, tasks []model.TaskResponse, args []string, timed bool) ([]grepScope, error) {
	targets, runIDs, err := resolveTargets(args, tasks, true, allTargets)
	if err != nil {
		return nil, err
	}
	if timed {
		if len(runIDs) > 0 {
			return nil, errors.New("--since and --until pick runs of a task, so they can't be combined with a run ID")
		}
		if err := requireActiveSince(ctx, client); err != nil {
			return nil, err
		}
	}
	var scopes []grepScope
	for _, t := range targets {
		scopes = append(scopes, grepScope{task: t.Name})
	}
	for _, id := range runIDs {
		run, err := client.GetRun(ctx, id)
		if err != nil {
			return nil, controlError(err, baseURL, "read", id, true)
		}
		scopes = append(scopes, grepScope{run.TaskName, id})
	}
	return scopes, nil
}

// searchScope returns at most limit matches, one more than wanted, so the caller
// knows whether it has them all.
func (r *grepResult) searchScope(ctx context.Context, client *apiclient.Client, task string, opts apiclient.SearchLogsOptions, limit int) ([]grepMatch, error) {
	var out []grepMatch
	for {
		opts.Limit = min(limit-len(out), logSearchMaxLimit)
		page, err := client.SearchLogs(ctx, task, opts)
		if err != nil {
			return nil, err
		}
		r.SearchedRuns += page.ScannedRuns
		for _, h := range page.Items {
			out = append(out, newGrepMatch(task, h))
		}
		if page.NextCursor == "" || len(out) >= limit {
			return out, nil
		}
		opts.Cursor = page.NextCursor
	}
}

// logSearchMaxLimit is the API's own cap on limit.
const logSearchMaxLimit = 1000

func newGrepMatch(task string, h server.LogSearchHit) grepMatch {
	return grepMatch{
		Type: "match", Task: task, RunID: h.RunID, RunCreatedAt: time.UnixMilli(h.TS).UTC(),
		N: h.N, Stream: cmp.Or(h.Stream, "stdout"), Text: h.Text,
	}
}
