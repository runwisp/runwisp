// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseWhen(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("test", 2*3600)
	now := time.Date(2026, 12, 31, 15, 0, 0, 0, zone)
	for raw, want := range map[string]time.Time{
		"":                     {},
		"24h":                  now.Add(-24 * time.Hour),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2026-12-30":           time.Date(2026, 12, 30, 0, 0, 0, 0, zone),
		"2026-12-30 03:00":     time.Date(2026, 12, 30, 3, 0, 0, 0, zone),
		"2026-12-30T03:00:00Z": time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC),
	} {
		got, err := parseWhen("--since", raw, now, false)
		require.NoError(t, err, raw)
		assert.True(t, want.Equal(got), "%q: want %s, got %s", raw, want, got)
	}
	until, err := parseWhen("--until", "2026-12-30", now, true)
	require.NoError(t, err)
	assert.True(t, until.After(time.Date(2026, 12, 30, 23, 59, 59, 0, zone)), "--until includes the whole day")

	for _, raw := range []string{"yesterday", "7", "0s", "-3h", "2026-13-01"} {
		_, err := parseWhen("--since", raw, now, false)
		assert.ErrorContains(t, err, "invalid --since", raw)
	}
}

func TestRunsOptionsParams(t *testing.T) {
	t.Parallel()
	now := time.Now()
	p, err := runsOptions{Status: []string{"running", "timeout"}, Since: "1h", Sort: "created", Limit: 5}.params(now)
	require.NoError(t, err)
	assert.Equal(t, "running,timeout", p.Status)
	assert.Equal(t, now.Add(-time.Hour), p.ActiveSince)

	p, err = runsOptions{Failed: true, Sort: "duration", Limit: 1}.params(now)
	require.NoError(t, err)
	assert.Equal(t, model.FailureStatusToken, p.Status)
	assert.Equal(t, "desc", p.SortDirection)

	for want, o := range map[string]runsOptions{
		"--limit must be between 1 and 1000": {Sort: "created", Limit: 1001},
		"not both":                           {Failed: true, Status: []string{"failed"}, Sort: "created", Limit: 1},
		"invalid --sort":                     {Sort: "createdAt", Limit: 1},
		"invalid --status":                   {Status: []string{model.FailureStatusToken}, Sort: "created", Limit: 1},
		"can't be combined with filters":     {Target: "01J00000000000000000000001", Failed: true, Sort: "created", Limit: 1},
	} {
		_, err := o.params(now)
		assert.ErrorContains(t, err, want)
	}
}

func TestRuns(t *testing.T) {
	d := newFakeLogDaemon()
	d.addTask("backup", model.KindTask, 0)
	d.addTask("idle", model.KindTask, 0)
	d.addRun("01J00000000000000000000001", "removed", 0, model.ReasonSuccess, 0)
	d.addRun("01J00000000000000000000002", "backup", 0, model.ReasonFailed, 7)
	f, _, _ := serveServiceSocket(t, d.handler())
	list := func(target string, asJSON bool) (string, error) {
		var out bytes.Buffer
		err := runRuns(t.Context(), &out, f, remoteFlags{}, runsOptions{Target: target, Sort: "created", Limit: 20}, asJSON)
		return out.String(), err
	}

	table, err := list("", false)
	require.NoError(t, err)
	assert.Regexp(t, `01J00000000000000000000002 +backup +failed +7 `, table)

	raw, err := list("backup", true)
	require.NoError(t, err)
	var doc runsJSONDoc
	require.NoError(t, json.Unmarshal([]byte(raw), &doc))
	require.Len(t, doc.Runs, 1)
	assert.Equal(t, "backup", doc.Runs[0].TaskName)
	assert.True(t, doc.Runs[0].IsFailure)
	assert.EqualValues(t, 1, doc.Total)

	one, err := list("01J00000000000000000000002", false)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(one, "\n"), "a header and the run: %s", one)

	_, err = list("removed", false)
	require.NoError(t, err, "a removed task keeps its history")
	empty, err := list("idle", false)
	require.NoError(t, err)
	assert.Equal(t, "No runs match.\n", empty)

	_, err = list("bakup", false)
	require.ErrorContains(t, err, `Did you mean "backup"?`)
	_, err = list("01J00000000000000000000009", false)
	require.ErrorContains(t, err, "no run with ID")
	raw, err = list("bakup", true)
	require.Error(t, err)
	require.NoError(t, json.Unmarshal([]byte(raw), &doc), "a failure is a document too")
	assert.NotEmpty(t, doc.Error)
}

// A daemon from before 1.17 ignores the time range, so it must be refused
// instead of its whole history passed off as the answer.
func TestRunsSinceNeedsNewDaemon(t *testing.T) {
	d := newFakeLogDaemon()
	d.addRun("01J00000000000000000000001", "backup", 0, model.ReasonFailed, 1)
	current := d.handler()
	old := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		q.Del("activeSince")
		r.URL.RawQuery = q.Encode()
		current.ServeHTTP(w, r)
	})
	opts := runsOptions{Since: "1h", Sort: "created", Limit: 20}
	f, _, _ := serveServiceSocket(t, old)
	require.ErrorContains(t, runRuns(t.Context(), io.Discard, f, remoteFlags{}, opts, false), "older than 1.17")
	f, _, _ = serveServiceSocket(t, current)
	require.NoError(t, runRuns(t.Context(), io.Discard, f, remoteFlags{}, opts, false))
}

func TestRefuseEmptyFlags(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--since=", "--status="} {
		cmd := &cobra.Command{}
		cmd.Flags().String("since", "", "")
		cmd.Flags().StringSlice("status", nil, "")
		require.NoError(t, refuseEmptyFlags(cmd, "since", "status"), "left out")
		require.NoError(t, cmd.ParseFlags([]string{arg}))
		require.ErrorContains(t, refuseEmptyFlags(cmd, "since", "status"), "is empty", arg)
	}
}
