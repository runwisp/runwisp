// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"io"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogsGrep(t *testing.T) {
	d := newFakeLogDaemon()
	d.addTask("backup", model.KindTask, 0)
	d.addTask("sync", model.KindTask, 0)
	d.addRun("01J00000000000000000000001", "backup", 0, model.ReasonFailed, 1, "copying", "err:Disk full")
	d.addRun("01J00000000000000000000002", "sync", 0, model.ReasonSuccess, 0, "ok")
	d.addRun("01J00000000000000000000003", "backup", 0, model.ReasonFailed, 1, "disk full", "disk full again")
	f, _, _ := serveServiceSocket(t, d.handler())
	grep := func(pattern, lines string, asJSON bool, args ...string) (string, string, error) {
		opts, err := parseLogsOptions(false, lines, asJSON)
		require.NoError(t, err)
		var out, errOut strings.Builder
		err = runLogsGrep(t.Context(), &out, &errOut, f, remoteFlags{}, args, grepOptions{Pattern: pattern}, opts)
		return out.String(), errOut.String(), err
	}

	// The fake answers one hit per page, so this also follows the cursor.
	out, note, err := grep("disk", "", false, "*")
	require.NoError(t, err)
	got := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, got, 3)
	assert.Contains(t, got[0], "01J00000000000000000000003:0  disk full")
	assert.Contains(t, got[2], "01J00000000000000000000001:1  Disk full")
	assert.Equal(t, "3 matches in the 3 runs searched.\n", note)

	out, _, err = grep("disk", "2", true, "backup")
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(out, `"type":"match"`))
	assert.Contains(t, out, `{"type":"summary","matches":2,"searchedRuns":2,"more":true}`)

	out, _, err = grep("disk", "3", true, "*")
	require.NoError(t, err)
	assert.Contains(t, out, `"matches":3,"searchedRuns":3,"more":false}`, "as many as asked for isn't more")

	out, _, err = grep("disk", "", false, "01J00000000000000000000001")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out, "\n"), "a run ID searches that run alone")

	out, note, err = grep("nothing", "", false, "*")
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, "No line matches \"nothing\" in the 3 runs searched.\n", note)

	opts, err := parseLogsOptions(false, "", false)
	require.NoError(t, err)
	search := func(s grepOptions, arg string) (string, error) {
		var out strings.Builder
		err := runLogsGrep(t.Context(), &out, io.Discard, f, remoteFlags{}, []string{arg}, s, opts)
		return out.String(), err
	}
	out, err = search(grepOptions{Pattern: "disk", Since: "2100-01-01"}, "*")
	require.NoError(t, err)
	assert.Empty(t, out, "the time range reaches the daemon")
	_, err = search(grepOptions{Pattern: "disk", Since: "soon"}, "*")
	require.ErrorContains(t, err, "invalid --since")
	_, err = search(grepOptions{Pattern: "disk", Since: "24h"}, "01J00000000000000000000001")
	require.ErrorContains(t, err, "can't be combined with a run ID")

	_, _, err = grep("x", "+3", false, "*")
	require.ErrorContains(t, err, "how many matches")
}
