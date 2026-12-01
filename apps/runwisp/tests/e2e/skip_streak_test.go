//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Overlap skips of a task still running come back as one collapsed entry
// that names how many there were, and the streak lists each of them.
func TestSkippedRunsCollapseIntoAStreak(t *testing.T) {
	t.Parallel()
	const taskName = "slow"
	dir := t.TempDir()
	configPath := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
[daemon]
shutdown_timeout = "500ms"

[tasks.slow]
run = "sleep 30"
on_overlap = "skip"
`), 0o600))

	projectDir := runwispProjectDir(t)
	daemon := startDaemon(t, projectDir, buildRunwispBinary(t, projectDir), configPath)
	client := socketClient(t, daemon.dataDir)

	_, err := client.TriggerRun(t.Context(), taskName, nil, "")
	require.NoError(t, err)
	for range 3 {
		// Each one is refused as an overlap skip, and recorded as a run.
		_, _ = client.TriggerRun(t.Context(), taskName, nil, "")
	}

	var skipped model.Run
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		runs, total, err := client.ListRuns(t.Context(), apiclient.RunsParams{TaskName: taskName, CollapseSkips: true})
		require.NoError(c, err)
		require.EqualValues(c, 2, total, "the running run and one entry for the three skips")
		skipped = runs[0]
		require.NotNil(c, skipped.SkipStreak)
		assert.EqualValues(c, 3, skipped.SkipStreak.Count)
	}, 10*time.Second, 50*time.Millisecond)
	require.NotNil(t, skipped.StreakID)

	_, total, err := client.ListRuns(t.Context(), apiclient.RunsParams{StreakID: *skipped.StreakID})
	require.NoError(t, err)
	assert.EqualValues(t, 3, total)
}
