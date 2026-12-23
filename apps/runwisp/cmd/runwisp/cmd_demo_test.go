// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/datadir"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setSeedOnly flips the package-global demoFlags into --seed-only mode for the
// duration of a test and restores them afterwards. demoFlags is a global, so
// these tests must not run in parallel with each other.
func setSeedOnly(t *testing.T, station bool) {
	t.Helper()
	prev := demoFlags
	demoFlags.SeedOnly = true
	demoFlags.Station = station
	t.Cleanup(func() { demoFlags = prev })
}

func TestRunDemoSeedOnlyWritesConfigAndSeeds(t *testing.T) {
	setSeedOnly(t, false)
	testutil.StubSleep(t) // seeding runs every demo script; their pacing is for show

	dir := t.TempDir()
	f := Flags{
		CfgFile: filepath.Join(dir, "runwisp.toml"),
		DataDir: filepath.Join(dir, "data"),
	}

	require.NoError(t, runDemo(demoCmd, f))

	// --seed-only writes the embedded demo config and seeds a real database +
	// log dir into the caller-supplied paths, then returns without spawning a
	// daemon or TUI.
	assert.FileExists(t, f.CfgFile)
	assert.FileExists(t, f.DBPath())
	assert.DirExists(t, f.LogDir())
}

func TestDemoPathFlagsRejection(t *testing.T) {
	t.Parallel()
	assert.NoError(t, demoPathFlagsRejection(false, false), "no explicit paths → demo proceeds")

	for _, tc := range []struct {
		name              string
		config, dataFlags bool
	}{
		{"config only", true, false},
		{"data only", false, true},
		{"both", true, true},
	} {
		err := demoPathFlagsRejection(tc.config, tc.dataFlags)
		require.Errorf(t, err, "%s must be rejected", tc.name)
		assert.Contains(t, err.Error(), "--seed-only")
	}
}

func TestRunDemoSeedOnlyRejectsStation(t *testing.T) {
	setSeedOnly(t, true)

	f := Flags{
		CfgFile: filepath.Join(t.TempDir(), "runwisp.toml"),
		DataDir: filepath.Join(t.TempDir(), "data"),
	}

	err := runDemo(demoCmd, f)
	require.ErrorContains(t, err, "--seed-only cannot be combined with --station")
}

func TestDemoTerminalRejection(t *testing.T) {
	assert.NoError(t, demoTerminalRejection(false, true), "a terminal runs the TUI")
	assert.NoError(t, demoTerminalRejection(true, false), "--no-tui needs no terminal")
	err := demoTerminalRejection(false, false)
	require.ErrorContains(t, err, "--no-tui")
}

// A demo killed without cleanup leaves its temp dir behind; the next demo
// removes it, but never a dir a running demo (or its daemon) still holds.
func TestSweepStaleDemoDirs(t *testing.T) {
	root := t.TempDir()
	mk := func(name string) string {
		dir := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "data"), 0o700))
		return dir
	}
	own, stale, other := mk(demoDirPrefix+"own"), mk(demoDirPrefix+"stale"), mk("unrelated")
	require.NoError(t, os.WriteFile(datadir.PidFilePath(filepath.Join(stale, "data")), []byte("1\n"), 0o600))
	live := mk(demoDirPrefix + "live")
	lock, err := datadir.AcquireDaemonLock(live)
	require.NoError(t, err)
	defer lock.Release()
	daemon := mk(demoDirPrefix + "daemon")
	daemonLock, err := datadir.AcquireDaemonLock(filepath.Join(daemon, "data"))
	require.NoError(t, err)
	defer daemonLock.Release()

	sweepStaleDemoDirs(root, own)

	assert.NoDirExists(t, stale)
	for _, kept := range []string{own, live, daemon, other} {
		assert.DirExists(t, kept)
	}
}

func TestPrepareDemoDirSeedsAndCleansUp(t *testing.T) {
	testutil.StubSleep(t)

	f, cleanup, err := prepareDemoDir(demoCmd, Flags{})
	require.NoError(t, err)
	assert.True(t, f.Throwaway)
	assert.FileExists(t, f.CfgFile)
	assert.FileExists(t, f.DBPath())

	tmp := filepath.Dir(f.CfgFile)
	cleanup()
	assert.NoDirExists(t, tmp)
}

func TestPrepareDemoDirCleansUpOnSetupError(t *testing.T) {
	prev := demoFlags
	demoFlags.Station = true
	t.Cleanup(func() { demoFlags = prev })
	t.Setenv("RUNWISP_STATION_TOKEN", "")
	t.Chdir(t.TempDir()) // no stray .env

	before, _ := filepath.Glob(filepath.Join(os.TempDir(), demoDirPrefix+"*"))
	_, cleanup, err := prepareDemoDir(demoCmd, Flags{})
	require.Error(t, err)
	assert.Nil(t, cleanup)
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), demoDirPrefix+"*"))
	assert.Len(t, after, len(before), "failed setup must not leave its temp dir")
}

func TestPrepareDemoDirInterrupted(t *testing.T) {
	testutil.StubSleep(t)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	_, _, err := prepareDemoDir(demoCmd, Flags{})
	require.ErrorContains(t, err, "interrupted")
}

func TestDemoHelpHidesPathFlags(t *testing.T) {
	var out bytes.Buffer
	demoCmd.SetOut(&out)
	t.Cleanup(func() { demoCmd.SetOut(nil) })
	require.NoError(t, demoCmd.Help())
	assert.Contains(t, out.String(), "--seed-only")
	assert.NotRegexp(t, `(?m)^\s+--(config|data)\b`, out.String())
}
