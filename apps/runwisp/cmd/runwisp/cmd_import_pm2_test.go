// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pm2Dump = `[{"name":"my api","pm_exec_path":"/srv/app.js","pm_cwd":"/srv","exec_interpreter":"node","status":"online","env":{}}]`

func importPM2(t *testing.T, stdin string, sources ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errb bytes.Buffer
	err = runImportPM2(&out, &errb, openTempFile(t, stdin), sources, Flags{}, importOpts{})
	return out.String(), errb.String(), err
}

func TestImportPM2ReadsTheSavedListByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PM2_HOME", home)

	_, _, err := importPM2(t, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pm2 save")

	require.NoError(t, os.WriteFile(filepath.Join(home, "dump.pm2"), []byte(pm2Dump), 0o600))
	stdout, stderr, err := importPM2(t, "")
	require.NoError(t, err)
	assert.Contains(t, stdout, "[services.my_api]")
	assert.Contains(t, stderr, "Reading "+filepath.Join(home, "dump.pm2"))
	assert.Contains(t, stderr, "pm2 delete 'my api' && pm2 save --force")
}

func TestImportPM2PipedListWins(t *testing.T) {
	t.Setenv("PM2_HOME", t.TempDir())
	for _, sources := range [][]string{nil, {"-"}} {
		stdout, _, err := importPM2(t, pm2Dump, sources...)
		require.NoError(t, err)
		assert.Contains(t, stdout, "node /srv/app.js")
	}
}

func TestImportPM2ExplainsAJavaScriptFile(t *testing.T) {
	for _, tc := range []struct {
		stdin   string
		sources []string
	}{{"", []string{"ecosystem.config.js"}}, {"module.exports = { apps: [] }", nil}} {
		stdout, _, err := importPM2(t, tc.stdin, tc.sources...)
		require.Error(t, err)
		assert.Empty(t, stdout)
		assert.Contains(t, err.Error(), "pm2 save && runwisp import pm2")
		assert.Contains(t, err.Error(), "pm2 jlist | runwisp import pm2")
	}
}

// An empty pipe means the command in front of it failed. Reading the saved list
// then would import something else than asked.
func TestImportFromAFailedPipeIsRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PM2_HOME", home)
	require.NoError(t, os.WriteFile(filepath.Join(home, "dump.pm2"), []byte(pm2Dump), 0o600))
	for _, run := range []func(io.Writer, io.Writer, *os.File, []string, Flags, importOpts) error{runImportPM2, runImportSupervisord} {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		require.NoError(t, w.Close())
		var out, errb bytes.Buffer
		err = run(&out, &errb, r, nil, Flags{}, importOpts{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nothing came in on stdin")
		assert.Empty(t, out.String())
	}
}

func TestImportSaysItWaitsForStdin(t *testing.T) {
	old := stdinHintAfter
	stdinHintAfter = 0
	t.Cleanup(func() { stdinHintAfter = old })
	r, w, err := os.Pipe()
	require.NoError(t, err)

	hint, hintW := io.Pipe()
	go func() {
		_, _ = hint.Read(make([]byte, 200)) // only then send the list
		_, _ = w.WriteString(pm2Dump)
		_ = w.Close()
	}()
	data, err := readPiped(hintW, r)
	require.NoError(t, err)
	assert.JSONEq(t, pm2Dump, string(data))
}

func TestImportPM2EnvFlagAndNextStep(t *testing.T) {
	target := filepath.Join(t.TempDir(), "my app.toml")
	var out, errb bytes.Buffer
	in := openTempFile(t, `{"name":"x","script":"a.js","env_production":{"NODE_ENV":"production"}}`)
	require.NoError(t, runImportPM2(&out, &errb, in, nil, Flags{}, importOpts{output: target, env: "production"}))
	written, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(written), `NODE_ENV = "production"`)
	assert.Contains(t, errb.String(), "`runwisp validate -c '"+target+"'`")
}

// The staged file can't hold [daemon], so the summary names the setting, until the
// root config has it.
func TestStagedImportNamesShutdownTimeout(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runwisp.toml")
	run := func() string {
		var out, errb bytes.Buffer
		in := openTempFile(t, `{"name":"x","script":"a.js","kill_timeout":20000}`)
		require.NoError(t, runImportPM2(&out, &errb, in, nil, Flags{CfgFile: root}, importOpts{write: true}))
		return errb.String()
	}
	assert.Contains(t, run(), `Set shutdown_timeout = "20s" under [daemon] in runwisp.toml`)

	content, err := os.ReadFile(root)
	require.NoError(t, err)
	content = bytes.Replace(content, []byte("[daemon]\n"), []byte("[daemon]\nshutdown_timeout = \"30s\"\n"), 1)
	require.NoError(t, os.WriteFile(root, content, 0o600))
	assert.NotContains(t, run(), "shutdown_timeout")
}
