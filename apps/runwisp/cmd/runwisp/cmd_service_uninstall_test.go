// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// `service uninstall` said nothing about the tasks and services only RunWisp
// ran, and left promoted crontab lines commented out, so a nightly backup never
// ran again. It now lists them, and hands the promoted lines back to cron.
func TestUninstallImpact_ListsWhatStopsAndRestoresPromotedLines(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "crontabs"), 0o755))
	crontab := filepath.Join(dir, "crontabs", "root")
	require.NoError(t, os.WriteFile(crontab, []byte(
		"# runwisp: this job was promoted to "+filepath.Join(dir, "runwisp.toml")+"\n"+
			"#15 3 * * * /srv/app/backup.sh\n"+
			"*/5 * * * * /usr/bin/curl -fsS http://127.0.0.1:8080/health\n"), 0o644))
	cfgPath := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`[daemon]
include_cron = ["crontabs/*"]

[tasks.backup]
run = "/srv/app/backup.sh"
cron = "15 3 * * *"

[services.web]
run = "/srv/app/web"
`), 0o644))

	imp := computeUninstallImpact(cfgPath)
	var out bytes.Buffer
	imp.print(&out)
	assert.Contains(t, out.String(), "services: web")
	assert.Contains(t, out.String(), "tasks:    backup")
	assert.NotContains(t, out.String(), "curl", "cron runs its own jobs again")
	assert.Contains(t, out.String(), crontab+":1  15 3 * * * /srv/app/backup.sh")

	imp.restoreCron(&out)
	got, err := os.ReadFile(crontab)
	require.NoError(t, err)
	assert.Equal(t, "15 3 * * * /srv/app/backup.sh\n*/5 * * * * /usr/bin/curl -fsS http://127.0.0.1:8080/health\n", string(got))
	assert.Contains(t, out.String(), "Restored 1 promoted crontab line.")
}

// Only the unit knows which config it ran, and an unreadable one is no reason to
// say nothing about the crontab lines promoted into it.
func TestUninstall_ReadsTheUnitsOwnConfig(t *testing.T) {
	t.Setenv("RUNWISP_CONFIG", "")
	t.Setenv("RUNWISP_DATA", "")
	cmd := &cobra.Command{}
	cmd.Flags().String("config", "", "")
	cmd.Flags().String("data", "", "")
	unit := autostart.InstallOptions{Config: "/opt/app/rw.toml", DataDir: "/opt/app/data"}

	f := withUnitPaths(cmd, Flags{CfgFile: "/etc/runwisp/runwisp.toml", DataDir: "/var/lib/runwisp"}, unit)
	assert.Equal(t, "/opt/app/rw.toml", f.CfgFile)
	assert.Equal(t, "/opt/app/data", f.DataDir)

	require.NoError(t, cmd.Flags().Set("data", "/named"))
	assert.Equal(t, "/named", withUnitPaths(cmd, Flags{DataDir: "/named"}, unit).DataDir)

	var out bytes.Buffer
	computeUninstallImpact(filepath.Join(t.TempDir(), "gone.toml")).print(&out)
	assert.Contains(t, out.String(), "uncomment them by hand")
}

// Uninstall keeps the config and data dir on purpose, and says so, so an operator
// who wants them gone knows what to delete.
func TestPrintLeftInPlace_NamesConfigAndDataUnlessPurged(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.WriteFile(cfg, []byte("[daemon]\n"), 0o600))
	data := filepath.Join(dir, "data")
	require.NoError(t, os.Mkdir(data, 0o700))

	var out bytes.Buffer
	printLeftInPlace(&out, cfg, data, false)
	assert.Contains(t, out.String(), cfg)
	assert.Contains(t, out.String(), data)

	out.Reset()
	printLeftInPlace(&out, cfg, data, true)
	assert.Contains(t, out.String(), cfg)
	assert.NotContains(t, out.String(), data, "--purge already removed the data dir")

	out.Reset()
	printLeftInPlace(&out, filepath.Join(dir, "missing.toml"), filepath.Join(dir, "missing"), false)
	assert.Empty(t, out.String())
}
