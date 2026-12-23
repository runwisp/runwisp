// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"syscall"
)

// restartSignal asks the daemon to shut down gracefully and re-execute itself
// under the same PID. The process never exits, so the Docker container or
// terminal it runs in keeps going.
const restartSignal = syscall.SIGUSR2

// errRestartInPlace tells main to re-execute the binary; handleCLIError prints
// nothing for it.
var errRestartInPlace = errors.New("restart in place")

// requestRestart refuses when the binary to re-execute can't be found, so the
// daemon keeps running instead of shutting down for good.
func (rt *daemonRuntime) requestRestart() bool {
	if _, err := reexecPath(); err != nil {
		slog.Error("restart requested, but the runwisp binary can't be found; still running", "err", err)
		return false
	}
	slog.Info("restart requested, shutting down to start again")
	rt.restart.Store(true)
	return true
}

// restartOutcome returns errRestartInPlace instead of re-executing, so the
// deferred cleanup runs first.
func (rt *daemonRuntime) restartOutcome(runErr error) error {
	if runErr == nil && rt.restart.Load() {
		return errRestartInPlace
	}
	return runErr
}

// reexecPath resolves os.Args[0] again rather than using os.Executable, so a
// symlink an upgrade repointed (Homebrew, npm) gives the new version and not a
// file the upgrade removed.
func reexecPath() (string, error) {
	if path, err := exec.LookPath(os.Args[0]); err == nil {
		return path, nil
	}
	return os.Executable()
}

// reexec only returns on failure.
func reexec() error {
	path, err := reexecPath()
	if err != nil {
		return err
	}
	return syscall.Exec(path, os.Args, os.Environ())
}
