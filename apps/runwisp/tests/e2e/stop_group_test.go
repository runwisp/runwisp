//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/require"
)

// TestStopLeavesNoProcessBehind: the shell of a multi-line script with a
// redirect exits on SIGTERM at once, but the command it waits for may not. Every
// way to end a run must wait for that command, and SIGKILL it after
// graceful_stop.
func TestStopLeavesNoProcessBehind(t *testing.T) {
	t.Parallel()

	dir := testutil.ShortTempDir(t)
	// Each copy appends its pid. The stubborn one never exits on SIGTERM.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stubborn.sh"),
		[]byte("trap '' TERM\necho $$ >> $1.pids\nwhile :; do sleep 0.1; done\n"), 0o600))
	// The server holds a lock, as it would a port, until a second after SIGTERM.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "server.sh"),
		[]byte("mkdir server.lock || { touch clash; exit 1; }\ntrap 'sleep 1; rmdir server.lock; exit 0' TERM\necho $$ >> server.pids\nwhile :; do sleep 0.1; done\n"), 0o600))
	configPath := filepath.Join(dir, "runwisp.toml")
	config := `
[defaults]
graceful_stop = "1s"
`
	for name, extra := range map[string]string{"timeout": `timeout = "1s"`, "stop": "", "overlap": `on_overlap = "kill"`, "shutdown": ""} {
		config += fmt.Sprintf("[tasks.%s]\nrun = '''\ncd %s\nsh stubborn.sh %s >> out.log 2>&1\necho done\n'''\n%s\n", name, dir, name, extra)
	}
	config += fmt.Sprintf("[services.server]\ngraceful_stop = \"10s\"\nrestart_delay = \"10ms\"\nrun = '''\ncd %s\nsh server.sh >> out.log 2>&1\necho done\n'''\n", dir)
	require.NoError(t, os.WriteFile(configPath, []byte(config), 0o600))

	daemon := startDaemon(t, configPath)
	client := socketClient(t, daemon.dataDir)

	// waitPIDs waits until n copies of a script have started.
	waitPIDs := func(t *testing.T, name string, n int) []int {
		t.Helper()
		var pids []int
		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(filepath.Join(dir, name+".pids"))
			pids = nil
			for f := range strings.FieldsSeq(string(raw)) {
				pid, err := strconv.Atoi(f)
				require.NoError(t, err)
				pids = append(pids, pid)
			}
			return len(pids) >= n
		}, 10*time.Second, 20*time.Millisecond, "%s should start %d times", name, n)
		return pids
	}
	// An exited process stays visible until init has reaped it, so allow it a moment.
	requireGone := func(t *testing.T, pid int, msg string) {
		t.Helper()
		require.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }, 500*time.Millisecond, 10*time.Millisecond, msg)
	}
	t.Cleanup(func() {
		files, _ := filepath.Glob(filepath.Join(dir, "*.pids"))
		for _, file := range files {
			raw, _ := os.ReadFile(file)
			for f := range strings.FieldsSeq(string(raw)) {
				if pid, err := strconv.Atoi(f); err == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	trigger := func(t *testing.T, name string) string {
		t.Helper()
		run, err := client.TriggerRun(t.Context(), name, nil, "cli")
		require.NoError(t, err)
		return run.ID
	}
	// requireEndsAfter checks that the process is gone by the time the run ends.
	requireEndsAfter := func(t *testing.T, runID string, pid int, reason model.EndReason) {
		t.Helper()
		var run *model.Run
		require.Eventually(t, func() bool {
			var err error
			run, err = client.GetRun(t.Context(), runID)
			return err == nil && run.Status == model.PhaseEnded
		}, 10*time.Second, 20*time.Millisecond, "the run should end")
		requireGone(t, pid, "the run ended while its process was alive")
		require.NotNil(t, run.EndReason)
		require.Equal(t, reason, *run.EndReason)
	}

	t.Run("runs", func(t *testing.T) {
		t.Run("timeout", func(t *testing.T) {
			t.Parallel()
			id := trigger(t, "timeout")
			requireEndsAfter(t, id, waitPIDs(t, "timeout", 1)[0], model.ReasonTimeout)
		})
		t.Run("stop", func(t *testing.T) {
			t.Parallel()
			id := trigger(t, "stop")
			pid := waitPIDs(t, "stop", 1)[0]
			out, err := runCLI(t, "stop", "stop", "--data", daemon.dataDir, "--config", configPath)
			require.NoError(t, err, out)
			requireEndsAfter(t, id, pid, model.ReasonStopped)
		})
		t.Run("overlap", func(t *testing.T) {
			t.Parallel()
			id := trigger(t, "overlap")
			pid := waitPIDs(t, "overlap", 1)[0]
			trigger(t, "overlap")
			requireEndsAfter(t, id, pid, model.ReasonStopped)
		})
		t.Run("restart", func(t *testing.T) {
			t.Parallel()
			waitPIDs(t, "server", 1)
			out, err := runCLI(t, "restart", "server", "--data", daemon.dataDir, "--config", configPath)
			require.NoError(t, err, out)
			waitPIDs(t, "server", 2)
			require.NoFileExists(t, filepath.Join(dir, "clash"), "the new copy must start after the old one has exited")
		})
	})

	trigger(t, "shutdown")
	left := []int{waitPIDs(t, "shutdown", 1)[0], waitPIDs(t, "overlap", 2)[1], waitPIDs(t, "server", 2)[1]}
	daemon.stop(t)
	for _, pid := range left {
		requireGone(t, pid, "the daemon exited while a process of its runs was alive")
	}
}
