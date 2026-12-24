// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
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
