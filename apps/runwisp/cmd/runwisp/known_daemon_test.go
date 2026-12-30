// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const normalUser = 1000

// resolvedIn returns --config and --data as a command run in dir gets them.
func resolvedIn(t *testing.T, dir string, euid int, given Flags) Flags {
	t.Helper()
	t.Chdir(dir)
	prev := flags
	t.Cleanup(func() { flags = prev })
	flags = given
	resolvePathDefaults(euid, false)
	return flags
}

// fakeSystemConfig points systemConfigFile at a temp file, written when exists.
func fakeSystemConfig(t *testing.T, exists bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runwisp.toml")
	if exists {
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}
	prev := systemConfigFile
	t.Cleanup(func() { systemConfigFile = prev })
	systemConfigFile = path
	return path
}

func fakeUserUnit(t *testing.T) autostart.InstallOptions {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	opts := autostart.InstallOptions{
		Config:  filepath.Join(home, "app", "runwisp.toml"),
		DataDir: filepath.Join(home, ".local", "share", "runwisp"),
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(opts.Config), 0o700))
	require.NoError(t, os.WriteFile(opts.Config, nil, 0o600))
	_, unit := autostart.ScopeCandidates(autostart.Deps{Home: home, Fingerprint: "bright-falcon"})
	body, err := autostart.RenderSystemdUnit(autostart.SystemdParams{
		Binary: "/usr/local/bin/runwisp", Config: opts.Config, DataDir: opts.DataDir,
		Host: "127.0.0.1", Port: 9477, Home: home, Path: "/usr/bin",
	})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(unit), 0o700))
	require.NoError(t, os.WriteFile(unit, body, 0o600))
	return opts
}

func TestPathDefaults_UserServiceIsFoundFromAnyFolder(t *testing.T) {
	fakeSystemConfig(t, false)
	unit := fakeUserUnit(t)
	for _, dir := range []string{t.TempDir(), filepath.Dir(unit.Config)} {
		got := resolvedIn(t, dir, normalUser, Flags{})
		assert.Equal(t, unit.Config, got.CfgFile, "in %s", dir)
		assert.Equal(t, unit.DataDir, got.DataDir, "in %s", dir)
	}

	got := resolvedIn(t, t.TempDir(), normalUser, Flags{CfgFile: unit.Config})
	assert.Equal(t, unit.DataDir, got.DataDir, "naming its config means that service")

	got = resolvedIn(t, t.TempDir(), 0, Flags{})
	assert.Equal(t, "/var/lib/runwisp", got.DataDir, "root has the system service")
}

func TestPathDefaults_FolderWithItsOwnSetupWins(t *testing.T) {
	fakeSystemConfig(t, false)
	fakeUserUnit(t)

	withConfig := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(withConfig, "runwisp.toml"), nil, 0o600))
	withData := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(withData, ".runwisp"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(withData, ".runwisp", "runwisp.db"), nil, 0o600))
	for _, dir := range []string{withConfig, withData} {
		got := resolvedIn(t, dir, normalUser, Flags{})
		assert.Equal(t, "runwisp.toml", got.CfgFile)
		assert.Equal(t, ".runwisp", got.DataDir)
	}

	got := resolvedIn(t, t.TempDir(), normalUser, Flags{CfgFile: "other.toml"})
	assert.Equal(t, ".runwisp", got.DataDir, "another config is another daemon")
}

func TestPathDefaults_InstallIgnoresTheInstalledService(t *testing.T) {
	fakeSystemConfig(t, true)
	fakeUserUnit(t)
	t.Chdir(t.TempDir())
	prev := flags
	t.Cleanup(func() { flags = prev })
	flags = Flags{}
	resolvePathDefaults(normalUser, true)
	assert.Equal(t, "runwisp.toml", flags.CfgFile)
	assert.Equal(t, ".runwisp", flags.DataDir)
}

func TestPathDefaults_InsideARunItIsTheDaemonThatStartedIt(t *testing.T) {
	fakeSystemConfig(t, false)
	t.Setenv(executor.DaemonDataEnv, "/data")
	t.Setenv(executor.DaemonConfigEnv, "/config/runwisp.toml")
	t.Setenv(executor.DaemonSocketEnv, "/run/rw.sock")
	for _, euid := range []int{0, normalUser} {
		got := resolvedIn(t, t.TempDir(), euid, Flags{})
		assert.Equal(t, Flags{CfgFile: "/config/runwisp.toml", DataDir: "/data", Socket: "/run/rw.sock"}, got)
	}
	got := resolvedIn(t, t.TempDir(), 0, Flags{DataDir: "/elsewhere"})
	assert.Equal(t, "/elsewhere", got.DataDir)
	assert.Empty(t, got.Socket)
}

func TestPathDefaults_ConfigInTheOtherPlace(t *testing.T) {
	local := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(local, "runwisp.toml"), nil, 0o600))

	system := fakeSystemConfig(t, false)
	assert.Equal(t, "runwisp.toml", resolvedIn(t, local, 0, Flags{}).CfgFile, "root in a folder with a config")
	assert.Equal(t, system, resolvedIn(t, t.TempDir(), 0, Flags{}).CfgFile, "root with no config anywhere")

	system = fakeSystemConfig(t, true)
	assert.Equal(t, system, resolvedIn(t, local, 0, Flags{}).CfgFile, "the system config comes first for root")
	assert.Equal(t, system, resolvedIn(t, t.TempDir(), normalUser, Flags{}).CfgFile, "a normal user in an image")
	assert.Equal(t, "runwisp.toml", resolvedIn(t, local, normalUser, Flags{}).CfgFile)

	fakeSystemConfig(t, false)
	fakeSystemUnit(t, "/var/lib/runwisp")
	assert.Equal(t, systemConfigFile, resolvedIn(t, local, 0, Flags{}).CfgFile, "the installed service has its own config")
}

func TestStop_FailsAndNamesTheDataDirWithNoDaemon(t *testing.T) {
	dir := t.TempDir()
	err := runStop(stopCmd, nil, Flags{DataDir: dir, CfgFile: filepath.Join(dir, "runwisp.toml")}, false)
	require.ErrorContains(t, err, "no daemon is running on data dir "+dir)
}

// A second daemon used to start every service before it noticed the taken port.
func TestRunDaemon_TakenPortFailsBeforeAnythingStarts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	f := Flags{
		CfgFile: writeConfig(t, minimalCfgServiceTask), DataDir: t.TempDir(),
		Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port,
	}
	require.Error(t, runDaemon(modeStandalone, f, true))
	assert.NoFileExists(t, f.DBPath())
}

func TestEnsureDataDir_NamesTheFolderAndTheFlag(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	parent := t.TempDir()
	require.NoError(t, os.Chmod(parent, 0o500))
	err := ensureDataDir(Flags{DataDir: filepath.Join(parent, ".runwisp")})
	require.ErrorContains(t, err, filepath.Join(parent, ".runwisp"))
	var ue *userFacingError
	require.ErrorAs(t, err, &ue)
	assert.Contains(t, ue.details, "--data")
}
