// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
)

// pollUntil calls check every 200ms until it returns true or deadline passes,
// reporting which happened.
func pollUntil(deadline time.Time, check func() bool) bool {
	for time.Now().Before(deadline) {
		if check() {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func pollHealth(client *apiclient.Client, timeout time.Duration) error {
	var lastErr error
	ok := pollUntil(time.Now().Add(timeout), func() bool {
		lastErr = client.HealthCheck(context.Background())
		return lastErr == nil
	})
	if ok {
		return nil
	}
	return lastErr
}

// shutdownDaemon sends SIGTERM to the daemon process and waits for it to
// exit, with the default grace window.
func shutdownDaemon(f Flags) error {
	return shutdownDaemonWait(15*time.Second, f)
}

// shutdownDaemonWait is shutdownDaemon with a caller-chosen wait window —
// `runwisp stop`/`restart` size it from [daemon] shutdown_timeout so a
// long-draining daemon isn't reported as stuck.
func shutdownDaemonWait(timeout time.Duration, f Flags) error {
	pid, err := datadir.ReadPidFile(clientDataDir(f))
	if err != nil {
		return fmt.Errorf("cannot read daemon PID file: %w", err)
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("cannot find daemon process %d: %w", pid, err)
	}

	if err := process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("cannot signal daemon process %d: %w", pid, err)
	}

	fmt.Fprintf(os.Stderr, "Waiting for daemon (pid %d) to shut down...\n", pid)

	return waitForProcessExit(pid, timeout, clientDataDir(f))
}

// waitForProcessExit polls until the daemon has exited. It checks two signals:
// 1. PID file removal — the daemon deletes its PID file on clean shutdown.
// 2. Signal 0 failure — the process no longer exists in the kernel.
func waitForProcessExit(pid int, timeout time.Duration, dataDir string) error {
	pidPath := datadir.PidFilePath(dataDir)
	if !pollUntil(time.Now().Add(timeout), func() bool { return !processAlive(pid, pidPath) }) {
		return fmt.Errorf("daemon (pid %d) did not shut down within %s", pid, timeout)
	}
	if _, err := os.Stat(pidPath); err == nil {
		if rmErr := os.Remove(pidPath); rmErr != nil && !os.IsNotExist(rmErr) {
			slog.Warn("Failed to remove stale PID file", "path", pidPath, "err", rmErr)
		}
	}
	return nil
}

// processAlive returns true when the PID file exists, the process responds to
// signal 0, AND a daemon holds the PID file's lock. The lock check closes a
// PID-reuse hole: after an unclean death leaves a stale daemon.pid, the OS may
// recycle that PID for an unrelated process, and signalling it (stop/restart)
// would hit an innocent bystander. The lock is held for exactly as long as the
// daemon lives, whatever its binary is called and on every platform.
func processAlive(pid int, pidPath string) bool {
	if _, err := os.Stat(pidPath); os.IsNotExist(err) {
		return false
	}
	return datadir.ProcessAlive(pid) && datadir.PidFileLocked(pidPath)
}
