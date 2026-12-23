// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serveServiceSocket binds an HTTP mux to the daemon's Unix socket and makes
// isDaemonRunning see a live daemon: it holds the PID-file lock for this test
// process. Returns Flags aimed at the socket plus a command whose stdout is
// captured.
func serveServiceSocket(t *testing.T, mux http.Handler) (Flags, *bytes.Buffer, *cobra.Command) {
	t.Helper()
	f := serveStatusSocket(t, mux)
	writeLivePidFile(t, f.DataDir)

	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	return f, buf, cmd
}

// stopTargets and restartTargets drive controlTargets the way runStop and
// runRestart do, against the local socket.
func stopTargets(cmd *cobra.Command, f Flags, args ...string) error {
	return controlTargets(cmd, f, remoteFlags{}, args, stopVerb, false)
}

func restartTargets(cmd *cobra.Command, f Flags, args ...string) error {
	return controlTargets(cmd, f, remoteFlags{}, args, restartVerb, false)
}

// tasksHandler serves a fixed /api/tasks list plus a best-effort health check,
// so resolveTargets can classify each target's kind/manualTrigger.
func tasksHandler(itemsJSON string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"items":[` + itemsJSON + `]}`))
	}
}

func TestControlTargets_NoDaemonRunning(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&bytes.Buffer{})
	f := Flags{DataDir: testutil.ShortTempDir(t)}

	err := stopTargets(cmd, f, "web")
	require.ErrorContains(t, err, "no daemon is running")
}

func TestControlTargets_StopHappyPath(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(`{"name":"web","kind":"service","manualTrigger":true}`))
	var gotMethod string
	mux.HandleFunc("/api/tasks/web/stop", func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		w.WriteHeader(http.StatusOK)
	})
	f, buf, cmd := serveServiceSocket(t, mux)

	require.NoError(t, stopTargets(cmd, f, "web"))
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Contains(t, buf.String(), `Service "web" stopped.`)
}

func TestControlTargets_TaskStopSaysTask(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(`{"name":"backup","kind":"task","manualTrigger":true}`))
	mux.HandleFunc("/api/tasks/backup/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	f, buf, cmd := serveServiceSocket(t, mux)

	require.NoError(t, stopTargets(cmd, f, "backup"))
	assert.Contains(t, buf.String(), `Task "backup" stopped.`)
}

// A verb that changes nothing says so, but is still sent: a stop also cancels a
// retry waiting out its delay.
func TestControlTargets_NoEffectIsSaid(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(`
		{"name":"idle","kind":"task","manualTrigger":true},
		{"name":"busy","kind":"task","manualTrigger":true},
		{"name":"paused","kind":"task","manualTrigger":true,"cron":"@daily","pausedAt":"2026-07-14T09:30:00Z"},
		{"name":"web","kind":"service","manualTrigger":true,"service":{"state":"stopped"}}`))
	mux.HandleFunc("/api/runs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"id":"r1","taskName":"busy","status":"pending"}],"total":1}`))
	})
	sent := 0
	mux.HandleFunc("POST /api/tasks/{name}/{verb}", func(w http.ResponseWriter, _ *http.Request) {
		sent++
		w.WriteHeader(http.StatusOK)
	})
	f, buf, cmd := serveServiceSocket(t, mux)

	require.NoError(t, stopTargets(cmd, f, "idle", "busy", "web"))
	require.NoError(t, controlTargets(cmd, f, remoteFlags{}, []string{"paused"}, pauseVerb, false))
	require.NoError(t, controlTargets(cmd, f, remoteFlags{}, []string{"idle"}, resumeVerb, false))
	assert.Equal(t, `Task "idle" was not running.
Task "busy" stopped.
Service "web" was already stopped.
Task "paused" was already paused.
Task "idle" was not paused.
`, buf.String())
	assert.Equal(t, 5, sent)
}

// An unknown name alongside a valid one fails before anything is dispatched,
// so a typo in a multi-target command acts on nothing at all.
func TestControlTargets_UnknownNameFailsBeforeDispatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(`{"name":"web","kind":"service","manualTrigger":true}`))
	restarted := 0
	mux.HandleFunc("/api/tasks/web/restart", func(w http.ResponseWriter, _ *http.Request) {
		restarted++
		w.WriteHeader(http.StatusNoContent)
	})
	f, _, cmd := serveServiceSocket(t, mux)

	err := restartTargets(cmd, f, "web", "wbe")
	require.ErrorContains(t, err, `"wbe"`)
	assert.Contains(t, err.Error(), `Did you mean "web"?`)
	assert.Zero(t, restarted)
}

func TestControlTargets_ManualTriggerDisabledMaps403(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(`{"name":"locked","kind":"task","manualTrigger":false}`))
	mux.HandleFunc("/api/tasks/locked/restart", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	f, _, cmd := serveServiceSocket(t, mux)

	err := restartTargets(cmd, f, "locked")
	require.ErrorContains(t, err, "manual_trigger = false")
}

func TestControlTargets_RunIDHitsStopRunEndpoint(t *testing.T) {
	const runID = "01J8Z3K9QK6VN8XG2R5F7T1C4M"
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(``))
	var gotPath string
	mux.HandleFunc("/api/runs/"+runID+"/stop", func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})
	f, buf, cmd := serveServiceSocket(t, mux)

	require.NoError(t, stopTargets(cmd, f, runID))
	assert.Equal(t, "/api/runs/"+runID+"/stop", gotPath)
	assert.Contains(t, buf.String(), "Run "+runID+" stopped.")
}

func TestControlTargets_MultiTargetPartialFailureAggregates(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/tasks", tasksHandler(
		`{"name":"web","kind":"service","manualTrigger":true},`+
			`{"name":"ghost","kind":"service","manualTrigger":true}`,
	))
	mux.HandleFunc("/api/tasks/web/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/api/tasks/ghost/stop", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	f, buf, cmd := serveServiceSocket(t, mux)

	err := stopTargets(cmd, f, "web", "ghost")
	require.ErrorContains(t, err, `stop "ghost"`)
	assert.NotContains(t, err.Error(), `"web"`)
	assert.Contains(t, buf.String(), `Service "web" stopped.`)
}
