// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package executor

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSignalFromName(t *testing.T) {
	cases := map[string]syscall.Signal{
		"SIGTERM": syscall.SIGTERM,
		"term":    syscall.SIGTERM,
		"INT":     syscall.SIGINT,
		"SIGINT":  syscall.SIGINT,
		"SIGQUIT": syscall.SIGQUIT,
		"SIGHUP":  syscall.SIGHUP,
		"SIGKILL": syscall.SIGKILL,
		"SIGUSR1": syscall.SIGUSR1,
		"SIGUSR2": syscall.SIGUSR2,
		"":        syscall.SIGTERM, // empty falls back to the default
		"bogus":   syscall.SIGTERM, // unknown falls back (validation rejects earlier)
	}
	for in, want := range cases {
		assert.Equalf(t, want, signalFromName(in), "signalFromName(%q)", in)
	}
}

// TestShellBackend_StopSignalDeliversConfiguredSignal is the bug-first proof
// that stop_signal is wired through, not just stored: the script ignores
// SIGTERM but exits 42 on SIGINT. With stop_signal="SIGINT" the run exits via
// its trap almost immediately; before the wiring it would sit through the full
// graceful_stop window and die by SIGKILL (exit code -1).
func TestShellBackend_StopSignalDeliversConfiguredSignal(t *testing.T) {
	script := `trap '' TERM
trap 'exit 42' INT
echo ready
while true; do sleep 0.05; done
`
	task := &model.Task{Name: "sig", GracefulStop: new(5 * time.Second), StopSignal: "SIGINT"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend := &ShellBackend{}
	proc, err := backend.Start(ctx, task, nil, &model.ShellExecution{Script: script})
	require.NoError(t, err)

	// Barrier: wait until the traps are installed and the script signals ready.
	br := bufio.NewReader(proc.Stdout)
	line, _ := br.ReadString('\n')
	require.Contains(t, line, "ready")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(io.Discard, br) }()
	go func() { defer wg.Done(); _, _ = io.Copy(io.Discard, proc.Stderr) }()

	cancel()
	exitCode, _ := proc.Wait()
	wg.Wait()

	assert.Equal(t, 42, exitCode, "run should exit via its SIGINT trap, not be SIGKILLed after grace")
}

// A shell that waits for a redirected command exits on SIGTERM and closes the
// run's pipes, while the command can live on. The run must last until its whole
// process group is gone.
func TestShellBackend_StopWaitsForTheWholeGroup(t *testing.T) {
	cases := []struct {
		name, onTerm string
		grace        time.Duration
		atLeast      time.Duration
	}{
		{"a command that ignores the signal is killed after graceful_stop", "", 300 * time.Millisecond, 300 * time.Millisecond},
		{"a command that takes a while gets to finish", "sleep 0.3; exit", time.Minute, 300 * time.Millisecond},
		{"graceful_stop = 0 kills at once", "", 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready := filepath.Join(t.TempDir(), "ready")
			script := fmt.Sprintf("(trap '%s' TERM; touch %s; while :; do sleep 0.05; done) >/dev/null 2>&1\necho done\n", tc.onTerm, ready)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			proc, err := (&ShellBackend{}).Start(ctx, &model.Task{Name: "redirected", GracefulStop: &tc.grace}, nil, &model.ShellExecution{Script: script})
			require.NoError(t, err)
			t.Cleanup(proc.ForceKill)
			require.Eventually(t, func() bool { _, err := os.Stat(ready); return err == nil }, 5*time.Second, 10*time.Millisecond)

			began := time.Now()
			cancel()
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(io.Discard, proc.Stdout)
				_, _ = proc.Wait()
				close(done)
			}()
			await.Recv(t, done, 10*time.Second, "the run should end once its group is gone")
			assert.False(t, groupAlive(proc.Pid), "nothing of the run is left when it ends")
			assert.GreaterOrEqual(t, time.Since(began), tc.atLeast)
		})
	}
}

func TestOnlyZombies(t *testing.T) {
	stat := func(state string, pgid, threads int) *fstest.MapFile {
		return &fstest.MapFile{Data: fmt.Appendf(nil, "1 (a) b) %s 1 %d 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 %d 0 4242\n", state, pgid, threads)}
	}
	other := stat("S", 7, 1)
	cases := []struct {
		name string
		proc fstest.MapFS
		want bool
	}{
		{"all have exited", fstest.MapFS{"43/stat": stat("Z", 42, 1), "44/stat": stat("Z", 42, 1), "7/stat": other}, true},
		{"one still runs", fstest.MapFS{"43/stat": stat("Z", 42, 1), "44/stat": stat("S", 42, 1)}, false},
		{"only the main thread has ended", fstest.MapFS{"43/stat": stat("Z", 42, 3)}, false},
		{"none visible", fstest.MapFS{"7/stat": other}, false},
		{"no /proc", fstest.MapFS{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, onlyZombies(tc.proc, 42)) })
	}
}
