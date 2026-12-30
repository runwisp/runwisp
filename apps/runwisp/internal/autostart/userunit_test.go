// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package autostart

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseUnit_ReadsBackWhatWasRendered(t *testing.T) {
	want := InstallOptions{
		Binary: "/opt/my apps/runwisp", Config: "/home/bob/a & b/$x/runwisp.toml",
		DataDir: "/home/bob/Library/Application Support/runwisp", Host: "::1", Port: 9500,
	}
	plist, err := RenderLaunchdPlist(LaunchdParams{
		Binary: want.Binary, Config: want.Config, DataDir: want.DataDir, Host: want.Host, Port: want.Port,
		Home: "/home/bob", Path: "/usr/bin", LogPath: "/tmp/log", Label: "x",
	})
	require.NoError(t, err)
	unit, err := RenderSystemdUnit(SystemdParams{
		Binary: want.Binary, Config: want.Config, DataDir: want.DataDir, Host: want.Host, Port: want.Port,
		Home: "/home/bob", Path: "/usr/bin",
	})
	require.NoError(t, err)
	for _, body := range [][]byte{plist, unit} {
		got, ok := ParseUnit(body)
		assert.True(t, ok)
		assert.Equal(t, want, got)
	}
	_, ok := ParseUnit([]byte("not a unit"))
	assert.False(t, ok)
}

func TestFindUserUnit(t *testing.T) {
	home := t.TempDir()
	write := func(fingerprint, dataDir string) {
		_, path := ScopeCandidates(Deps{Home: home, Fingerprint: fingerprint})
		body, err := RenderSystemdUnit(SystemdParams{Binary: "/b", Config: "/c", DataDir: dataDir, Host: "h", Port: 1, Home: home, Path: "/usr/bin"})
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, body, 0o600))
	}

	_, ok := FindUserUnit(home, "here")
	assert.False(t, ok, "nothing installed")

	write("first", "/first")
	got, ok := FindUserUnit(home, "here")
	assert.True(t, ok, "the only one, installed from another folder")
	assert.Equal(t, "first", got.Fingerprint)

	write("second", "/second")
	_, ok = FindUserUnit(home, "here")
	assert.False(t, ok, "two, and nothing says which")
	got, ok = FindUserUnit(home, "second")
	assert.True(t, ok)
	assert.Equal(t, "/second", got.DataDir)
}
