//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResourceLimits checks only the outcome: whether the kernel or RunWisp
// enforces the limits depends on the machine.
func TestResourceLimits(t *testing.T) {
	t.Parallel()
	configPath := filepath.Join(t.TempDir(), "runwisp.toml")
	require.NoError(t, os.WriteFile(configPath, []byte(`
[tasks.hog]
max_memory = "32mb"
run = "head -c 64000000 /dev/zero | tail -c 64000000 | { sleep 30; cat; } >/dev/null"

[tasks.busy]
max_cpus = 0.5
run = '''
(while :; do :; done) & a=$!
(while :; do :; done) & b=$!
sleep 3
kill $a $b
wait
'''
`), 0o600))
	client := socketClient(t, startDaemon(t, configPath).dataDir)

	hog, err := client.TriggerRun(t.Context(), "hog", nil, "")
	require.NoError(t, err)
	busy, err := client.TriggerRun(t.Context(), "busy", nil, "")
	require.NoError(t, err)

	waitForRunEnded(t, client, hog.ID, 20*time.Second)
	hog, err = client.GetRun(t.Context(), hog.ID)
	require.NoError(t, err)
	require.NotNil(t, hog.EndReason)
	assert.Equal(t, model.ReasonOutOfMemory, *hog.EndReason)
	assert.True(t, hog.IsFailure)
	raw, err := client.GetLogRaw(t.Context(), hog.ID)
	require.NoError(t, err)
	log, err := io.ReadAll(raw)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	assert.Contains(t, string(log), "Killed for using more than max_memory (32 MB).")

	waitForRunEnded(t, client, busy.ID, 20*time.Second)
	if runtime.GOOS != "linux" {
		return
	}
	busy, err = client.GetRun(t.Context(), busy.ID)
	require.NoError(t, err)
	require.NotNil(t, busy.CPUTimeMs)
	// Half a core, or one where RunWisp can't write to cgroups. Without a limit the
	// two loops use two.
	cores := float64(*busy.CPUTimeMs) / float64(busy.EndedAt.Sub(*busy.StartedAt).Milliseconds())
	assert.Less(t, cores, 1.3)
	t.Logf("used %.2f cores", cores)
}
