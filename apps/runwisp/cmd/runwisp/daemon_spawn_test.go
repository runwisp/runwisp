// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apiclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessAlive_NoPidFile(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "no-such-pid")
	assert.False(t, processAlive(os.Getpid(), pidPath))
}

func TestProcessAlive_PresentAndAlive(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "pid")
	require.NoError(t, os.WriteFile(pidPath, []byte("dummy"), 0o600))
	// Our own PID is alive, but nobody holds the PID file's lock.
	assert.False(t, processAlive(os.Getpid(), pidPath))

	lockedDir := t.TempDir()
	writeLivePidFile(t, lockedDir)
	assert.True(t, processAlive(os.Getpid(), filepath.Join(lockedDir, "daemon.pid")))
}

// TestProcessAlive_OtherUsersDaemon: a daemon running as another user (pid 1
// stands in: it is root's, so signal 0 from an unprivileged test gets EPERM)
// still exists, so a held PID-file lock must report it alive rather than let
// stop/restart treat it as gone.
func TestProcessAlive_OtherUsersDaemon(t *testing.T) {
	lockedDir := t.TempDir()
	writeLivePidFile(t, lockedDir)
	assert.True(t, processAlive(1, filepath.Join(lockedDir, "daemon.pid")))
}

func TestProcessAlive_PresentButDead(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "pid")
	require.NoError(t, os.WriteFile(pidPath, []byte("dummy"), 0o600))
	// PID 0 is the kernel scheduler placeholder on Linux; Signal(0) to it
	// fails with EINVAL/ESRCH, so processAlive reports false.
	assert.False(t, processAlive(0, pidPath))
}

// TestProcessAlive_RejectsForeignProcess: a stale PID recycled by an unrelated
// process must not be reported alive, so stop/restart never signal a bystander.
// The PID is live (this test process), but no daemon holds the PID file's lock,
// whatever this process or binary happens to be called.
func TestProcessAlive_RejectsForeignProcess(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "daemon.pid")
	require.NoError(t, os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0o600))
	assert.False(t, processAlive(os.Getpid(), pidPath), "stale PID file, live unrelated PID")

	// A renamed daemon binary still holds the lock, so it is recognised.
	lockedDir := t.TempDir()
	writeLivePidFile(t, lockedDir)
	assert.True(t, processAlive(os.Getpid(), filepath.Join(lockedDir, "daemon.pid")))
}

func TestPollHealth_TimesOut(t *testing.T) {
	c := apiclient.New("http://127.0.0.1:1", "")
	start := time.Now()
	err := pollHealth(c, 50*time.Millisecond)
	require.Error(t, err)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("pollHealth blew past timeout: %v", elapsed)
	}
}

func TestWaitForProcessExit_AlreadyDead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// No PID file → processAlive() reports false immediately.
	err := waitForProcessExit(0, 500*time.Millisecond, dir)
	require.NoError(t, err)
}

func TestWaitForProcessExit_TimesOutOnLivePid(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeLivePidFile(t, dir)

	err := waitForProcessExit(os.Getpid(), 50*time.Millisecond, dir)
	require.ErrorContains(t, err, "did not shut down")
}

func TestShutdownDaemon_MissingPidFile(t *testing.T) {
	t.Parallel()
	err := shutdownDaemon(Flags{DataDir: t.TempDir()})
	require.ErrorContains(t, err, "PID file")
}

func TestShutdownDaemon_PidFromInvalidContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Write garbage to the daemon PID file: ReadPidFile parses with strconv,
	// so non-numeric content surfaces as a parse error.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte("not-a-number"), 0o600))

	err := shutdownDaemon(Flags{DataDir: dir})
	require.ErrorContains(t, err, "PID file")
}

func TestPollHealth_HitsServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := apiclient.New(srv.URL, "")
	require.NoError(t, pollHealth(c, time.Second))
}
