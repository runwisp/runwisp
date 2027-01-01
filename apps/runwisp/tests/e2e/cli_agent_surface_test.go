//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCLIAgentSurface drives what an AI agent uses instead of the web UI
// against a real daemon: start a run without waiting, look runs up, search
// their output, and the same over MCP.
func TestCLIAgentSurface(t *testing.T) {
	t.Parallel()
	configPath := writeE2EConfig(t, t.TempDir())
	daemon := startDaemon(t, configPath)
	base := []string{"--data", daemon.dataDir, "--config", configPath}
	cli := func(args ...string) *exec.Cmd {
		cmd := exec.Command(buildRunwispBinary(t), append(args, base...)...)
		cmd.Dir = runwispProjectDir(t)
		cmd.Env = subprocEnv()
		return cmd
	}

	out, err := cli("run", "bravo-fail", "--detach").Output()
	require.NoError(t, err, "a detached run doesn't report the task's exit code")
	runID := strings.TrimSpace(string(out))
	require.Len(t, runID, 26, "stdout is the run ID alone: %q", out)

	var doc struct {
		Total int `json:"total"`
		Runs  []struct {
			ID       string `json:"id"`
			ExitCode *int   `json:"exitCode"`
			Failed   bool   `json:"isFailure"`
		} `json:"runs"`
	}
	require.Eventually(t, func() bool {
		out, err := cli("runs", "bravo-fail", "--failed", "--since", "1h", "--json").Output()
		return err == nil && json.Unmarshal(out, &doc) == nil && doc.Total == 1
	}, 15*time.Second, 100*time.Millisecond, "the failed run is listed")
	assert.Equal(t, runID, doc.Runs[0].ID)
	assert.Equal(t, 1, *doc.Runs[0].ExitCode)
	assert.True(t, doc.Runs[0].Failed)

	out, err = cli("logs", "*", "--grep", "BRAVO-line-2").Output()
	require.NoError(t, err)
	assert.Contains(t, string(out), runID)
	assert.Equal(t, 1, strings.Count(string(out), "\n"), "%s", out)

	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: cli("mcp", "--read-only")}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "listRuns", Arguments: map[string]any{"taskName": "bravo-fail"}})
	require.NoError(t, err)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.False(t, res.IsError, text.Text)
	assert.Contains(t, text.Text, runID)
}
