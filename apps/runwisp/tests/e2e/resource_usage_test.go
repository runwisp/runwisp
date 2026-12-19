//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResourceUsageLiveAndPersisted runs a shell task and checks both halves of
// resource usage: the task reports live usage while it runs, and the finished
// run carries its peak memory, CPU time and the lines it printed per stream. The
// run's usage history is there meanwhile, after it, and after a restart, and so
// is the task's layer of the machine history.
func TestResourceUsageLiveAndPersisted(t *testing.T) {
	t.Parallel()
	const taskName = "usage-task"

	configPath := filepath.Join(t.TempDir(), "runwisp.toml")
	body := fmt.Sprintf(`
[daemon]
shutdown_timeout = "500ms"

[tasks.%s]
run = "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done; echo hi; echo warn >&2; sleep 4"
`, taskName)
	require.NoError(t, os.WriteFile(configPath, []byte(body), 0o600))

	projectDir := runwispProjectDir(t)
	binaryPath := buildRunwispBinary(t, projectDir)
	daemon := startDaemon(t, projectDir, binaryPath, configPath)
	client := socketClient(t, daemon.dataDir)

	triggered, err := client.TriggerRun(t.Context(), taskName, nil, "")
	require.NoError(t, err)

	var live *model.ResourceUsage
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && live == nil {
		tasks, err := client.ListTasks(t.Context())
		require.NoError(t, err)
		for _, task := range tasks {
			if task.Name == taskName {
				live = task.Usage
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	require.NotNil(t, live, "a running shell task reports live usage")
	assert.Positive(t, live.MemoryBytes)

	require.Eventually(t, func() bool { return len(runUsageHistory(t, daemon.dataDir, triggered.ID)) > 0 },
		5*time.Second, 100*time.Millisecond, "a running run already has history")

	waitForRunEnded(t, client, triggered.ID, 10*time.Second)
	run, err := client.GetRun(t.Context(), triggered.ID)
	require.NoError(t, err)
	require.NotNil(t, run.PeakMemoryBytes, "the finished run records its peak memory")
	assert.Positive(t, *run.PeakMemoryBytes)
	require.NotNil(t, run.CPUTimeMs, "the finished run records its CPU time")
	assert.Equal(t, new(int64(1)), run.StdoutLines, "the finished run counts its stdout lines")
	assert.Equal(t, new(int64(1)), run.StderrLines, "the finished run counts its stderr lines")

	// The task list carries what the Web UI's task page shows without a
	// second request: the newest run and the run command.
	tasks, err := client.ListTasks(t.Context())
	require.NoError(t, err)
	for _, task := range tasks {
		if task.Name == taskName {
			require.NotNil(t, task.LastRun, "the task reports its newest run")
			assert.Equal(t, triggered.ID, task.LastRun.ID)
			assert.Equal(t, "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done; echo hi; echo warn >&2; sleep 4", task.RunCommand)
		}
	}

	history := runUsageHistory(t, daemon.dataDir, triggered.ID)
	require.GreaterOrEqual(t, len(history), 2)
	for i, p := range history {
		assert.Positive(t, p.MemoryBytes)
		if i > 0 {
			assert.Equal(t, history[i-1].EndAt, p.StartAt)
		}
	}
	assert.Positive(t, history[0].CPUPercent, "a busy shell loop uses some CPU")
	assert.WithinDuration(t, *run.EndedAt, time.UnixMilli(history[len(history)-1].EndAt), 2*time.Second)

	require.Eventually(t, func() bool { return machineHistoryHas(t, daemon.dataDir, taskName) },
		15*time.Second, 500*time.Millisecond, "the machine history has the task's layer")

	daemon.stop(t)
	restarted := startDaemonOn(t, projectDir, binaryPath, configPath, daemon.dataDir, reserveTCPPort(t))
	socketClient(t, restarted.dataDir)
	assert.Equal(t, history, runUsageHistory(t, restarted.dataDir, triggered.ID))
	assert.True(t, machineHistoryHas(t, restarted.dataDir, taskName), "stored at shutdown, read back after the restart")
}

// machineHistoryHas reports whether the last hour of GET /api/system/usage has
// a layer for task.
func machineHistoryHas(t *testing.T, dataDir, task string) bool {
	t.Helper()
	var h model.UsageHistory
	socketGet(t, dataDir, "/api/system/usage", &h)
	for _, s := range h.Tasks {
		if s.Name == task {
			return len(h.Times) > 0
		}
	}
	return false
}

// runUsageHistory reads GET /api/runs/{runId}/usage over the local socket.
func runUsageHistory(t *testing.T, dataDir, runID string) []model.UsagePoint {
	t.Helper()
	var body struct {
		Points []model.UsagePoint `json:"points"`
	}
	socketGet(t, dataDir, "/api/runs/"+runID+"/usage", &body)
	return body.Points
}

// socketGet decodes a GET over the local socket into out.
func socketGet(t *testing.T, dataDir, path string, out any) {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(dataDir, "runwisp.sock"))
		},
	}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://runwisp"+path, nil)
	require.NoError(t, err)
	resp, err := hc.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.NewDecoder(resp.Body).Decode(out))
}
