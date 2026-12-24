// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronprobe"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadTree loads the conventional root config out of a staged file tree.
func loadTree(t *testing.T, dir string) *Config {
	t.Helper()
	cfg, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.NoError(t, err)
	return cfg
}

// stubCronUsers replaces the machine's account database with the given names for
// the duration of one test, so a system crontab naming `postgres` or `deploy`
// loads the same on a laptop as on the box it was written for.
func stubCronUsers(t *testing.T, names ...string) {
	t.Helper()
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	prev := cronUserExists
	cronUserExists = func(name string) bool { return set[name] }
	t.Cleanup(func() { cronUserExists = prev })
}

func TestIncludeCron_TasksBecomeLive(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/backup": "0 3 * * * /usr/local/bin/backup.sh --full\n",
	})

	cfg := loadTree(t, dir)
	task := findTask(t, cfg, "backup")
	assert.Equal(t, "0 3 * * *", task.Cron)
	assert.Equal(t, "/usr/local/bin/backup.sh --full", task.Run)

	// Provenance, so the UI can badge it and `promote` can offer a path out.
	assert.Equal(t, model.SourceCron, task.Source)
	assert.Equal(t, filepath.Join(dir, "crontabs", "backup"), task.SourceFile)
	assert.Equal(t, []string{filepath.Join(dir, "crontabs", "backup")}, cfg.CronFiles())
	assert.Empty(t, cfg.CronFindings)
}

// TestIncludeCron_CronSourceLineIsCaptured is the snapshot `runwisp promote`
// verifies against before it deletes a crontab line: the exact file, 1-based
// line, and text a live task's definition came from.
func TestIncludeCron_CronSourceLineIsCaptured(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/backup": "# a lead comment that describes the job\n0 3 * * * /usr/local/bin/backup.sh --full\n",
	})

	cfg := loadTree(t, dir)
	file, line, text, ok := cfg.CronSourceLine("backup")
	require.True(t, ok)
	assert.Equal(t, filepath.Join(dir, "crontabs", "backup"), file)
	assert.Equal(t, 2, line, "the job's own line, not its lead comment")
	assert.Equal(t, "0 3 * * * /usr/local/bin/backup.sh --full", text)

	_, _, _, ok = cfg.CronSourceLine("no-such-task")
	assert.False(t, ok)
}

// TestIncludeCron_NativeWinsSameJob is the decision that makes `promote` work: a
// job already in the operator's TOML, verbatim, must not also load from the
// crontab it was promoted out of.
func TestIncludeCron_NativeWinsSameJob(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.backup]
cron = "0 4 * * *"
run = "/usr/local/bin/backup.sh"
description = "promoted, and retimed since"
`,
		"crontabs/backup": "0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"backup"}, taskNames(cfg), "the cron copy must not come back as backup-*")

	task := findTask(t, cfg, "backup")
	assert.Equal(t, "0 4 * * *", task.Cron, "the operator's schedule wins, not the crontab's")
	assert.Equal(t, model.SourceNative, task.Source)
}

// TestIncludeCron_NativeWinsJobAnOlderReleaseImported: a task `import cron` wrote
// before the cd lift and the PHP subcommand names (named `php`, cd kept in run)
// is still that crontab line, so an upgrade does not schedule the job twice.
func TestIncludeCron_NativeWinsJobAnOlderReleaseImported(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.php]
cron = "* * * * *"
run = "cd /var/www/parcel && php artisan payments:reconcile"
`,
		"crontabs/app": "* * * * * cd /var/www/parcel && php artisan payments:reconcile\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"php"}, taskNames(cfg), "the cron copy must not come back as payments-reconcile")
}

// TestIncludeCron_NativeWinsJobA110ReleaseNamed: a job promoted under the name
// RunWisp 1.10 gave it (bare, or with the file's name after a clash, and before
// the look past a piped echo) is still that crontab line after an upgrade, so it
// runs once rather than coming back under its new name.
func TestIncludeCron_NativeWinsJobA110ReleaseNamed(t *testing.T) {
	stubCronUsers(t, "ops", "www")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]

[tasks.echo]
cron = "15 8 * * 1-5"
run = 'echo "weekday standup" | logger -t standup'
user = "ops"

[tasks.payments-reconcile]
cron = "* * * * *"
run = "php artisan payments:reconcile"
working_dir = "/var/www"
user = "www"

[tasks.backup-ops]
cron = "0 6 * * *"
run = "/usr/local/bin/backup.sh --ops"
user = "ops"
`,
		"cron.d/ops": `15 8 * * 1-5 ops echo "weekday standup" | logger -t standup` + "\n" +
			"0 6 * * * ops /usr/local/bin/backup.sh --ops\n",
		"cron.d/app": "* * * * * www cd /var/www && php artisan payments:reconcile\n",
	})

	cfg := loadTree(t, dir)
	assert.ElementsMatch(t, []string{"echo", "payments-reconcile", "backup-ops"}, taskNames(cfg))
}

// TestIncludeCron_RenamesDifferentJob is the other half: cron names are derived
// from the command, so collisions are routine. Dropping on a name match alone
// would silently retire a live job — a rename keeps both running.
func TestIncludeCron_RenamesDifferentJob(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.backup]
cron = "0 4 * * *"
run = "pg_dump mydb"
`,
		"crontabs/db": "0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	require.Len(t, cfg.Tasks, 2, "both jobs run; got %v", taskNames(cfg))
	assert.Equal(t, "pg_dump mydb", findTask(t, cfg, "backup").Run)

	renamed := findTask(t, cfg, "backup-db")
	assert.Equal(t, "/usr/local/bin/backup.sh", renamed.Run)
	assert.Equal(t, model.SourceCron, renamed.Source)
}

// TestIncludeCron_CollisionSuffixNamesTheSourceFile is the decision-3 guard.
// Cron task names are derived from the command, so two crontabs routinely derive
// the same one. The suffix that resolves the clash must be a function of the
// *source file*, never of the position the file happened to occupy in the glob:
// with positional -2/-3 suffixes, dropping one more colliding crontab onto the
// box renumbers the tasks already running, detaching their run history and
// breaking every notification route that names them.
func TestIncludeCron_CollisionSuffixNamesTheSourceFile(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/alpha": "0 3 * * * /usr/local/bin/backup.sh --alpha\n",
		"crontabs/zeta":  "0 4 * * * /usr/local/bin/backup.sh --zeta\n",
	})
	before := taskNames(loadTree(t, dir))
	assert.ElementsMatch(t, []string{"backup", "backup-zeta"}, before)

	// A third colliding crontab, sorting between the two. Under positional
	// suffixes zeta would slide from backup-2 to backup-3.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "crontabs", "mu"),
		[]byte("0 5 * * * /usr/local/bin/backup.sh --mu\n"), 0o600))
	after := taskNames(loadTree(t, dir))

	assert.Subset(t, after, before,
		"adding crontabs/mu renamed a task that was already running: had %v, now %v", before, after)
	assert.ElementsMatch(t, []string{"backup", "backup-mu", "backup-zeta"}, after)
}

// TestIncludeCron_RenameIsReported covers the residual: the *base* name belongs to
// whichever colliding file sorts first, so a newly-added crontab can take it and
// push the incumbent to a suffixed name. That is still better than retiring a live
// job, but an operator who wrote `backup` and finds `backup-zeta` in the UI has to
// be told why — otherwise the name looks like something RunWisp invented.
func TestIncludeCron_RenameIsReported(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/alpha": "0 3 * * * /usr/local/bin/backup.sh --alpha\n",
		"crontabs/zeta":  "0 4 * * * /usr/local/bin/backup.sh --zeta\n",
	})

	cfg := loadTree(t, dir)
	assert.ElementsMatch(t, []string{"backup", "backup-zeta"}, taskNames(cfg))
	assert.Empty(t, cfg.CronFindings, "a rename is not a warning")
	assert.NotContains(t, strings.Join(Warnings(cfg), "\n"), "backup-zeta")
}

// TestIncludeCron_AddedCronDFileRenamesNothing is field report #1: a new file in
// /etc/cron.d whose job derives the same name, sorting first, must leave every
// existing name where it was.
func TestIncludeCron_AddedCronDFileRenamesNothing(t *testing.T) {
	stubCronUsers(t, "root", "ops", "www-data")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*", "crontab"]
`,
		"crontab": "* * * * * echo hi > /tmp/root.txt\n",
		"cron.d/ops": `15 8 * * 1-5 ops echo "weekday standup" | logger -t standup` + "\n" +
			"* * * * * ops echo hi > /tmp/ops.txt\n",
	})
	before := taskNames(loadTree(t, dir))
	assert.ElementsMatch(t, []string{"echo", "logger-ops", "echo-ops"}, before)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "cron.d", "aaa"),
		[]byte("* * * * * www-data cd / && echo hi > /tmp/www2.txt\n"), 0o600))
	after := taskNames(loadTree(t, dir))
	assert.ElementsMatch(t, []string{"echo", "logger-ops", "echo-ops", "echo-aaa"}, after)
}

// TestIncludeCron_SameCommandInTwoCrontabsBothRun: one command in two crontabs is
// two crond jobs, whatever their schedules. A later file must not match the
// earlier one on the command alone and drop its job with no finding.
func TestIncludeCron_SameCommandInTwoCrontabsBothRun(t *testing.T) {
	stubCronUsers(t, "root", "deploy")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		"cron.d/alpha": "0 3 * * * root /usr/local/bin/backup.sh\n",
		"cron.d/mu":    "0 3 * * * root /usr/local/bin/backup.sh\n",
		"cron.d/zeta":  "30 4 * * * deploy /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.ElementsMatch(t, []string{"backup-alpha", "backup-mu", "backup-zeta"}, taskNames(cfg))
	assert.Equal(t, "30 4 * * *", findTask(t, cfg, "backup-zeta").Cron)
	assert.Equal(t, "deploy", findTask(t, cfg, "backup-zeta").RunUser)
	for _, f := range cfg.CronFindings {
		assert.False(t, f.Skipped, "no job may be dropped: %s", f)
	}

	scan := ScanCronSources([]string{"cron.d/*"}, filepath.Join(dir, "runwisp.toml"))
	assert.Equal(t, 3, scan.Live, "the takeover scan must agree that all three run")
	assert.Empty(t, scan.Skipped)
}

// TestIncludeCron_NativeTaskOfAnotherUserDoesNotClaimCronJob: a TOML task only
// stands in for a crontab line that runs as the same account. Bob's job is not
// the one promoted out of Alice's crontab.
func TestIncludeCron_NativeTaskOfAnotherUserDoesNotClaimCronJob(t *testing.T) {
	stubCronUsers(t, "alice", "bob")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]

[tasks.backup]
cron = "0 3 * * *"
run = "/usr/local/bin/backup.sh"
user = "alice"
`,
		"cron.d/bob": "0 3 * * * bob /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	require.ElementsMatch(t, []string{"backup", "backup-bob"}, taskNames(cfg))
	assert.Equal(t, "bob", findTask(t, cfg, "backup-bob").RunUser)
}

// TestIncludeCron_SymlinkInCronDIsRead: packages and config management install
// root-owned symlinks into /etc/cron.d, and cron runs them. Refusing them blocked
// every takeover on such a host.
func TestIncludeCron_SymlinkInCronDIsRead(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		"cron.d/live":   "0 3 * * * root /usr/local/bin/live.sh\n",
		"elsewhere/job": "0 4 * * * root /usr/local/bin/linked.sh\n",
	})
	stubCronUsers(t, "root")
	require.NoError(t, os.Symlink("../elsewhere/job", filepath.Join(dir, "cron.d", "linked")))

	cfg := loadTree(t, dir)
	assert.ElementsMatch(t, []string{"linked", "live"}, taskNames(cfg))

	scan := ScanCronSources([]string{"cron.d/*"}, filepath.Join(dir, "runwisp.toml"))
	assert.Empty(t, scan.Skipped)
	assert.Equal(t, 2, scan.Jobs)
}

// TestScanCronSources_WhatCronIgnoresDoesNotBlock: cron ignores a group-writable
// file and a line whose user doesn't exist, so leaving them out loses nothing. A
// takeover reports them and goes on.
func TestScanCronSources_WhatCronIgnoresDoesNotBlock(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		"cron.d/live":  "0 3 * * * root /usr/local/bin/live.sh\n",
		"cron.d/loose": "0 4 * * * root /usr/local/bin/loose.sh\n",
		"cron.d/gone":  "0 5 * * * departed /usr/local/bin/gone.sh\n",
	})
	stubCronUsers(t, "root")
	stubCronFlavor(t, importer.CronFlavorUnknown)
	require.NoError(t, os.Chmod(filepath.Join(dir, "cron.d", "loose"), 0o666))

	scan := ScanCronSources([]string{"cron.d/*"}, filepath.Join(dir, "runwisp.toml"))
	assert.Empty(t, scan.Blocked)
	assert.Empty(t, scan.Skipped)
	assert.Equal(t, 1, scan.Jobs)
	require.Len(t, scan.CronRefuses, 2)
	refuses := strings.Join(scan.CronRefuses, "\n")
	assert.Contains(t, refuses, "loose")
	assert.Contains(t, refuses, "departed")

	assert.Equal(t, []string{"live"}, taskNames(loadTree(t, dir)))
}

// dcron and systemd-cron run what other crons ignore, so a takeover has to stop:
// leaving these jobs out would end them.
func TestScanCronSources_LenientCronRunsWhatWeRefuse(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"cron.d/live":   "0 3 * * * root /usr/local/bin/live.sh\n",
		"cron.d/loose":  "0 4 * * * root /usr/local/bin/loose.sh\n",
		"cron.d/nouser": "30 4 * * * /usr/bin/backup --all\n",
	})
	stubCronUsers(t, "root")
	stubCronFlavor(t, importer.CronFlavorLenient)
	require.NoError(t, os.Chmod(filepath.Join(dir, "cron.d", "loose"), 0o664))

	scan := ScanCronSources([]string{"cron.d/*"}, filepath.Join(dir, "runwisp.toml"))
	assert.Empty(t, scan.CronRefuses)
	require.Len(t, scan.Blocked, 1)
	assert.Contains(t, scan.Blocked[0], "loose")
	require.Len(t, scan.Skipped, 1)
	assert.Contains(t, scan.Skipped[0], "nouser")
	assert.NotContains(t, scan.Blocked[0]+scan.Skipped[0], "cron ignores")
}

// Debian's cron drops a whole file for one unknown user. Taking it over would
// start jobs that haven't run in years, so an operator has to look first.
func TestScanCronSources_DebianDropsTheWholeFile(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"cron.d/app": "0 3 * * * root /usr/local/bin/live.sh\n0 5 * * * departed /usr/local/bin/gone.sh\n",
	})
	stubCronUsers(t, "root")
	stubCronFlavor(t, importer.CronFlavorDebian)

	scan := ScanCronSources([]string{"cron.d/*"}, filepath.Join(dir, "runwisp.toml"))
	assert.Empty(t, scan.CronRefuses)
	require.Len(t, scan.Skipped, 1)
	assert.Contains(t, scan.Skipped[0], "none of its jobs run today")
}

// TestMergeCronSources_OnlyFilesCronIgnores: a glob whose only match cron ignores
// too is a config that loads with nothing in it, not one that can't.
func TestMergeCronSources_OnlyFilesCronIgnores(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		"cron.d/loose": "0 4 * * * root /usr/local/bin/loose.sh\n",
	})
	require.NoError(t, os.Chmod(filepath.Join(dir, "cron.d", "loose"), 0o666))

	cfg := loadTree(t, dir)
	require.Len(t, cfg.CronFindings, 1)
	assert.Contains(t, cfg.CronFindings[0].Reason, "cron ignores this file")
}

// TestIncludeCron_FindingLineMatchesCrontabList: Debian's crontab writes a
// three-line header atop the spool file that `crontab -l` and `crontab -e` hide,
// so a finding counts lines the way the operator sees them.
func TestIncludeCron_FindingLineMatchesCrontabList(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/mixed": "# DO NOT EDIT THIS FILE - edit the master and reinstall.\n" +
			"# (- installed on Fri Oct 16 10:00:00 2026)\n" +
			"# (Cron version -- $Id: crontab.c,v 2.13 1994/01/17 03:20:37 vixie Exp $)\n" +
			"0 3 * * * /usr/local/bin/good.sh\n99 99 * * * /usr/local/bin/bad.sh\n",
	})

	cfg := loadTree(t, dir)
	require.Len(t, cfg.CronFindings, 1)
	assert.Equal(t, 2, cfg.CronFindings[0].Line)
}

// TestIncludeCron_BlockedJobSkippedRestKept is the parity decision: crond drops a
// malformed entry and keeps the file, so RunWisp does too — loudly.
func TestIncludeCron_BlockedJobSkippedRestKept(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/mixed": "0 3 * * * /usr/local/bin/good.sh\n99 99 * * * /usr/local/bin/bad.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"good"}, taskNames(cfg))

	require.Len(t, cfg.CronFindings, 1)
	skip := cfg.CronFindings[0]
	assert.True(t, skip.Skipped)
	assert.Empty(t, skip.Task, "a job that isn't running has no task name")
	assert.Equal(t, filepath.Join(dir, "crontabs", "mixed"), skip.File)
	assert.Equal(t, 2, skip.Line, "the operator needs file:line, not a name they've never seen")
	assert.NotEmpty(t, skip.Source)
	assert.Contains(t, skip.Reason, "didn't parse")

	// A skipped job has no run record, so Warnings is the only place it can
	// surface. If it isn't here, it is invisible.
	warnings := strings.Join(Warnings(cfg), "\n")
	assert.Contains(t, warnings, "crontabs/mixed")
	assert.Contains(t, warnings, "not running")
}

// TestIncludeCron_GlobIgnoresWhatCrondIgnores is the wrong-direction guard: every
// other skip in this file stops something from running, but reading a file crond
// passes over *starts* something running — jobs the operator believes are disabled,
// or a superseded copy of jobs that also run from the live file.
func TestIncludeCron_GlobIgnoresWhatCrondIgnores(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/live":          "0 3 * * * /usr/local/bin/live.sh\n",
		"crontabs/old.dpkg-old":  "0 4 * * * /usr/local/bin/superseded.sh\n",
		"crontabs/held.disabled": "0 5 * * * /usr/local/bin/switched-off.sh\n",
		"crontabs/README":        "notes for whoever maintains this directory\n",
		"crontabs/nested/deep":   "0 6 * * * /usr/local/bin/nested.sh\n",
		"crontabs/.placeholder":  "# Debian ships one of these in every cron directory\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"live"}, taskNames(cfg),
		"only files crond would read may contribute tasks")

	// README is dotless, so crond reads it too and complains about its contents —
	// which is exactly what happens here: it is opened as a crontab and its prose
	// becomes an ordinary unparseable-job finding. Parity, not an oversight.
	assert.Equal(t, []string{
		filepath.Join(dir, "crontabs", "README"),
		filepath.Join(dir, "crontabs", "live"),
	}, cfg.CronFiles())

	// The name rule accounts for the two dotted files.
	byBase := map[string]CronFinding{}
	for _, f := range cfg.CronFindings {
		byBase[filepath.Base(f.File)] = f
	}
	for base, want := range map[string]string{
		"old.dpkg-old":  "crond ignores this name",
		"held.disabled": "crond ignores this name",
	} {
		finding, ok := byBase[base]
		require.True(t, ok, "no finding for %s — it was passed over silently", base)
		assert.Contains(t, finding.Reason, want)
		assert.False(t, finding.Skipped,
			"nothing stopped running: crond wasn't running this either")
	}

	// A directory or a dotfile is never a crontab anyone dropped in, so reporting
	// it is only a warning on every boot (Debian's crontabs/ dir under
	// /var/spool/cron/*, its /etc/cron.d/.placeholder).
	for _, quiet := range []string{"nested", ".placeholder"} {
		assert.NotContains(t, byBase, quiet, "%s must not be reported", quiet)
	}

	// The operator who dropped in `held.disabled` and can't find its tasks has to be
	// able to learn that the name is the reason.
	warnings := strings.Join(Warnings(cfg), "\n")
	assert.Contains(t, warnings, "held.disabled")
}

// TestIncludeCron_MailtoIsReported is the quietest regression include_cron could
// have shipped: a crontab that had been mailing its output for years goes silent on
// the switch, and every job still reports success. The note existed the whole time —
// it just belonged to the file rather than to a job, and only the per-job notes were
// being read.
func TestIncludeCron_MailtoIsReported(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/nightly": "MAILTO=ops@example.com\n0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"backup"}, taskNames(cfg), "the job still runs; only the mail is missing")

	require.Len(t, cfg.CronFindings, 1)
	finding := cfg.CronFindings[0]
	assert.False(t, finding.Skipped, "nothing stopped running")
	assert.Equal(t, filepath.Join(dir, "crontabs", "nightly"), finding.File)
	assert.Zero(t, finding.Line, "a file-level finding has no line")
	assert.Contains(t, finding.Reason, "MAILTO")
	// One line and a link: the sendmail block belongs in the import report, not
	// in every reload and journal start (where it was flattened to \x0a).
	assert.NotContains(t, finding.Reason, "\n")
	assert.NotContains(t, finding.Reason, "[notifiers")
	assert.Contains(t, finding.Reason, "https://docs.runwisp.com/notifications/providers/sendmail/")

	warnings := strings.Join(Warnings(cfg), "\n")
	assert.Contains(t, warnings, "MAILTO")
}

// TestIncludeCron_MailtoIsSilentOnceANotifierExists: the finding names an unmet need, so
// it has to stop once the need is met. A warning that keeps firing after it's been
// dealt with is how an operator learns to stop reading warnings.
func TestIncludeCron_MailtoIsSilentOnceANotifierExists(t *testing.T) {
	mail := "from = \"runwisp@example.com\"\nto = [\"ops@example.com\"]\n"
	for notifierType, body := range map[string]string{
		"sendmail": mail,
		"smtp":     mail + "host = \"mail.example.com\"\nport = 587\n",
		// Any notifier answers it: the operator hears about failures.
		"webhook": "url = \"https://hooks.example.com/x\"\n",
	} {
		t.Run(notifierType, func(t *testing.T) {
			dir := writeFileTree(t, map[string]string{
				"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[notifiers.mail]
type = "` + notifierType + `"
` + body,
				"crontabs/nightly": "MAILTO=ops@example.com\n0 3 * * * /usr/local/bin/backup.sh\n",
			})

			cfg := loadTree(t, dir)
			assert.Empty(t, cfg.CronFindings,
				"a notifier is configured, so the crontab's MAILTO is no longer an open question")
		})
	}
}

// TestIncludeCron_NonAbsoluteShellIsReported: the other file-level note. crond's
// SHELL=bash is not honoured (RunWisp needs an absolute path), so a bash-ism in a
// job fails — visibly, in the run's output, but the operator should not have to
// diagnose it from there.
func TestIncludeCron_NonAbsoluteShellIsReported(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/nightly": "SHELL=bash\n0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	require.Len(t, cfg.CronFindings, 1)
	assert.Contains(t, cfg.CronFindings[0].Reason, "SHELL")
	assert.False(t, cfg.CronFindings[0].Skipped)
}

// TestIncludeCron_LiterallyNamedFileIsReadWhateverItsName: the name rule filters a
// glob's hits, never a path the operator typed. Declining to read a file that was
// asked for by name would be the daemon overruling an explicit instruction.
func TestIncludeCron_LiterallyNamedFileIsReadWhateverItsName(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/backup.cron"]
`,
		"crontabs/backup.cron": "0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"backup"}, taskNames(cfg))
	assert.Empty(t, cfg.CronFindings)
}

func TestIncludeCron_UnreadableFileIsHardError(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/missing"]
`,
	})
	// A glob that matches nothing is fine; a named file that doesn't exist is
	// also just a non-match. What must fail is a file that exists and can't be
	// read — otherwise a permissions slip silently unschedules a whole crontab.
	path := filepath.Join(dir, "crontabs", "missing")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o000))
	if os.Geteuid() == 0 {
		t.Skip("root can read a 0000 file")
	}

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "missing")
}

// TestIncludeCron_OneBadFileDoesNotTakeDownTheRest is the fail-open guard: one
// unreadable crontab (an account that got userdel'd, one file at the wrong
// mode) must not reject the whole config load and take every other task down
// with it.
func TestIncludeCron_OneBadFileDoesNotTakeDownTheRest(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a 0000 file")
	}
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.native]
run = "echo hi"
`,
		"crontabs/good": "0 3 * * * /usr/local/bin/good.sh\n",
	})
	bad := filepath.Join(dir, "crontabs", "bad")
	require.NoError(t, os.WriteFile(bad, []byte("0 4 * * * /usr/local/bin/bad.sh\n"), 0o000))

	cfg := loadTree(t, dir)
	assert.ElementsMatch(t, []string{"native", "good"}, taskNames(cfg),
		"the good source and the native task both still load")

	var badFinding *CronFinding
	for i, f := range cfg.CronFindings {
		if f.File == bad {
			badFinding = &cfg.CronFindings[i]
		}
	}
	require.NotNil(t, badFinding, "the unreadable file is reported, not silently dropped")
	assert.True(t, badFinding.Skipped)
}

// TestIncludeCron_EveryMatchedSourceFailingIsStillAHardError: unlike one bad
// file among several good ones, nothing at all parsing suggests the
// include_cron pattern itself is wrong rather than one crontab having gone
// bad, and that is worth surfacing as loudly as a config that fails to load.
func TestIncludeCron_EveryMatchedSourceFailingIsStillAHardError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a 0000 file")
	}
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
	})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "crontabs"), 0o755))
	for _, name := range []string{"one", "two"} {
		path := filepath.Join(dir, "crontabs", name)
		require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o000))
	}

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "none of the 2 matched cron source")
}

// TestCrondGlobEligibleName is the guard on the divergence between two rules
// for "is this a crontab crond would read": the strict run-parts rule for a
// system crontab directory, and the much looser account-name rule for a
// per-user spool. A prior version applied the strict rule everywhere,
// including to spool globs, and silently dropped a spool crontab for any
// account whose name has a dot or a trailing $ — both legal, common
// characters in a real account name that importer.IsPlausibleAccountName
// already accepts.
func TestCrondGlobEligibleName(t *testing.T) {
	t.Run("a system crontab directory uses the strict run-parts rule", func(t *testing.T) {
		assert.True(t, crondGlobEligibleName("/etc/cron.d/backup"))
		assert.False(t, crondGlobEligibleName("/etc/cron.d/backup.dpkg-old"))
	})
	t.Run("a spool directory allows a dotted or $-suffixed account name", func(t *testing.T) {
		assert.True(t, crondGlobEligibleName("/var/spool/cron/crontabs/john.doe"))
		assert.True(t, crondGlobEligibleName("/var/spool/cron/crontabs/svc$"))
		assert.True(t, crondGlobEligibleName("/var/spool/cron/deploy"))
	})
	t.Run("a spool directory still excludes crontab -e's tmp file", func(t *testing.T) {
		assert.False(t, crondGlobEligibleName("/var/spool/cron/crontabs/tmp.12345"),
			"vixie cron writes tmp.<pid> here before its atomic rename; it is never a real crontab")
	})
	t.Run("a directory that merely happens to be named crontabs is not a spool", func(t *testing.T) {
		assert.False(t, crondGlobEligibleName("/home/alice/crontabs/john.doe"),
			"only the two canonical spool paths get the looser rule")
		assert.True(t, crondGlobEligibleName("/home/alice/crontabs/john-doe"))
	})
}

// Take-over retires cron, so a file RunWisp doesn't read but cron runs has to
// count as skipped, or its jobs stop without a word.
func TestIneligibleNameFinding_SaysWhenCronRunsTheFile(t *testing.T) {
	t.Cleanup(func() { cronFlavor = importer.HostCronFlavor })
	for _, tc := range []struct {
		flavor  importer.CronFlavor
		path    string
		skipped bool
	}{
		{importer.CronFlavorDebian, "/etc/cron.d/backup.job", false},
		{importer.CronFlavorUnknown, "/etc/cron.d/backup.job", true},
		{importer.CronFlavorUnknown, "/etc/cron.d/my@job", true},
		{importer.CronFlavorUnknown, "/etc/cron.d/job.rpmsave", false},
		{importer.CronFlavorUnknown, "/etc/cron.d/job~", false},
		{importer.CronFlavorLenient, "/etc/cron.d/backup.job", true},
		{importer.CronFlavorUnknown, "/home/alice/crontabs/backup.job", false},
		{importer.CronFlavorUnknown, "/var/spool/cron/tmp.123", false},
	} {
		cronFlavor = func() importer.CronFlavor { return tc.flavor }
		assert.Equal(t, tc.skipped, ineligibleNameFinding(tc.path).Skipped, "%s with flavor %d", tc.path, tc.flavor)
	}
}

// TestUnlistableDirFinding is the guard on the other direction of the same
// bug family: filepath.Glob ignores a readdir permission error by contract
// and returns zero matches, which is indistinguishable from a directory that
// is genuinely empty. /var/spool/cron/crontabs ships 1730 root:crontab on a
// real box, so a non-root daemon following the documented include_cron
// example would boot clean, schedule nothing, and say nothing at all.
func TestUnlistableDirFinding(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can list any directory")
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "crontabs")
	require.NoError(t, os.Mkdir(sub, 0o700))
	require.NoError(t, os.Chmod(sub, 0o300))
	t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })

	got := unlistableDirFinding(filepath.Join(sub, "*"))
	require.NotNil(t, got)
	assert.Equal(t, sub, got.File)
	assert.True(t, got.Skipped, "crond, running as root, could read this directory even if RunWisp can't")
	assert.Contains(t, got.Reason, "cannot list")
}

func TestUnlistableDirFinding_ReadableDirIsFine(t *testing.T) {
	dir := t.TempDir()
	assert.Nil(t, unlistableDirFinding(filepath.Join(dir, "*")))
}

func TestUnlistableDirFinding_MissingDirIsFine(t *testing.T) {
	assert.Nil(t, unlistableDirFinding(filepath.Join(t.TempDir(), "nope", "*")),
		"a directory that doesn't exist yet is a normal machine, not a finding")
}

// TestIncludeCron_UnlistableDirIsReportedNotSilent is the end-to-end version
// of TestUnlistableDirFinding: the finding has to actually reach
// Config.CronFindings through resolveCronIncludes, and the rest of the config
// must still load around it.
func TestIncludeCron_UnlistableDirIsReportedNotSilent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can list any directory")
	}
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.native]
run = "echo hi"
`,
	})
	sub := filepath.Join(dir, "crontabs")
	require.NoError(t, os.MkdirAll(sub, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "alice"), []byte("* * * * * echo hi\n"), 0o600))
	require.NoError(t, os.Chmod(sub, 0o300))
	t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"native"}, taskNames(cfg), "the rest of the config still loads")
	require.Len(t, cfg.CronFindings, 1)
	assert.True(t, cfg.CronFindings[0].Skipped)
	assert.Contains(t, cfg.CronFindings[0].Reason, "cannot list")
}

// TestIncludeCron_GlobMatchingNothingIsFine: an empty /etc/cron.d is a normal
// machine, and a glob that matches nothing today may match tomorrow.
func TestIncludeCron_GlobMatchingNothingIsFine(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]

[tasks.native]
run = "echo hi"
`,
	})
	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"native"}, taskNames(cfg))
	assert.Empty(t, cfg.CronFiles())
}

// TestIncludeCron_OverlapWithIncludeIsHardError: the two readings of one file
// produce different task sets, and silently picking one would make the config
// mean something nobody wrote.
//
// include_cron names the file literally rather than globbing it, because a glob
// cannot reach a `.toml` at all: crond's naming rule filters dotted names out of
// a glob's hits. A literal path is the one route by which the same file can
// arrive down both readings.
func TestIncludeCron_OverlapWithIncludeIsHardError(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include = ["conf.d/*"]
include_cron = ["conf.d/a.toml"]
`,
		"conf.d/a.toml": "[tasks.a]\nrun = \"echo a\"\n",
	})

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "both daemon.include and daemon.include_cron")
}

// TestIncludeCron_WorldWritableFileRefused: include_cron makes every matched path
// an author of daemon-privileged shell. A group- or world-writable crontab is
// then a privilege escalation for anyone who can write it.
func TestIncludeCron_WorldWritableFileRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the ownership half of the check is trivially satisfied as root")
	}
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/backup": "0 3 * * * /usr/local/bin/backup.sh\n",
	})
	require.NoError(t, os.Chmod(filepath.Join(dir, "crontabs", "backup"), 0o666))

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "world-writable")
}

// TestIncludeCron_WorldWritableDirRefused: a writable directory lets an attacker
// replace the file wholesale, which the file's own mode says nothing about.
func TestIncludeCron_WorldWritableDirRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the ownership half of the check is trivially satisfied as root")
	}
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/backup": "0 3 * * * /usr/local/bin/backup.sh\n",
	})
	require.NoError(t, os.Chmod(filepath.Join(dir, "crontabs"), 0o777))

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "world-writable")
}

// TestCronTrust_StickyGroupWritableDirAccepted is what made per-user crontabs
// readable at all. A cron spool is 1730 root:crontab on every Debian box — group
// writable so the setgid crontab(1) can drop a file in, sticky so a group member
// still cannot touch anyone else's. Refusing group-writable outright refused the
// exact configuration the OS ships, which is why the spool was a hard load error
// rather than merely unmapped.
func TestCronTrust_StickyGroupWritableDirAccepted(t *testing.T) {
	dir := t.TempDir()
	spool := filepath.Join(dir, "crontabs")
	require.NoError(t, os.Mkdir(spool, 0o700))
	path := filepath.Join(spool, "alice")
	require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o600))
	require.NoError(t, os.Chmod(spool, os.ModeSticky|0o730))

	require.NoError(t, assertCronFileTrusted(path, ""),
		"a sticky group-writable directory is what a real cron spool looks like")

	// Without the sticky bit the same mode is a genuine hole: a group member can
	// rename the file out of the way and put their own there.
	require.NoError(t, os.Chmod(spool, 0o730))
	err := assertCronFileTrusted(path, "")
	require.ErrorContains(t, err, "writable by its group")
}

// TestCronTrust_GroupWritableFileRefusedEvenIfSticky: the carve-out is for the
// directory only. A sticky bit on a regular file means something else entirely and
// buys no protection against whoever can write it.
func TestCronTrust_GroupWritableFileRefusedEvenIfSticky(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup")
	require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o600))
	require.NoError(t, os.Chmod(path, os.ModeSticky|0o660))

	err := assertCronFileTrusted(path, "")
	require.ErrorContains(t, err, "writable by its group")
}

// TestCronTrust_Symlink: every link on the way is checked like the file itself, so
// a link is only as good as the file and the directories it leads through.
func TestCronTrust_Symlink(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real")
	require.NoError(t, os.WriteFile(realPath, []byte("0 3 * * * /bin/true\n"), 0o600))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(realPath, link))
	require.NoError(t, assertCronFileTrusted(link, ""))

	require.NoError(t, os.Chmod(realPath, 0o666))
	require.ErrorContains(t, assertCronFileTrusted(link, ""), realPath)
	require.NoError(t, os.Chmod(realPath, 0o600))

	loose := filepath.Join(dir, "loose")
	require.NoError(t, os.Mkdir(loose, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(loose, "job"), nil, 0o600))
	require.NoError(t, os.Chmod(loose, 0o777))
	through := filepath.Join(dir, "through")
	require.NoError(t, os.Symlink("loose/job", through))
	require.ErrorContains(t, assertCronFileTrusted(through, ""), "world-writable")

	loop := filepath.Join(dir, "loop")
	require.NoError(t, os.Symlink("loop", loop))
	require.ErrorContains(t, assertCronFileTrusted(loop, ""), "too many symlinks")

	require.ErrorContains(t, assertCronLinksTrusted(link, -1, false), "symlink", "cron follows none in its spool")
}

// TestCronTrust_WorldWritableAncestorRefused: a writable directory anywhere on
// the path lets an attacker swap a component and redirect the file, so every
// ancestor is validated, not just the immediate parent.
func TestCronTrust_WorldWritableAncestorRefused(t *testing.T) {
	dir := t.TempDir()
	// grandparent is world-writable (non-sticky) — the hole. Chmod after Mkdir
	// so the umask doesn't quietly strip the write bits we are testing.
	loose := filepath.Join(dir, "loose")
	require.NoError(t, os.Mkdir(loose, 0o700))
	sub := filepath.Join(loose, "sub")
	require.NoError(t, os.Mkdir(sub, 0o700))
	path := filepath.Join(sub, "cronfile")
	require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o600))
	require.NoError(t, os.Chmod(loose, 0o777))

	err := assertCronFileTrusted(path, "")
	require.ErrorContains(t, err, "world-writable")
}

// TestCronTrust_SymlinkedAncestorJudgedByTarget is Alpine's layout:
// /var/spool/cron/crontabs is a symlink to /etc/crontabs. A symlink's own mode
// is always 0777 on Linux and says nothing, so a symlinked directory on the path
// is judged by the directory it points to.
func TestCronTrust_SymlinkedAncestorJudgedByTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "crontabs")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "root"), []byte("0 3 * * * /bin/true\n"), 0o600))
	link := filepath.Join(dir, "spool")
	require.NoError(t, os.Symlink(target, link))

	require.NoError(t, assertCronFileTrusted(filepath.Join(link, "root"), ""))

	// A symlink to a world-writable directory is still refused.
	require.NoError(t, os.Chmod(target, 0o777))
	err := assertCronFileTrusted(filepath.Join(link, "root"), "")
	require.ErrorContains(t, err, "world-writable")
}

// TestIncludeCron_SameFileThroughSymlinkReadOnce: on Alpine the default patterns
// reach /etc/crontabs/root both directly and through the
// /var/spool/cron/crontabs symlink. Reading it twice would schedule every job
// twice.
func TestIncludeCron_SameFileThroughSymlinkReadOnce(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "crontabs")
	require.NoError(t, os.Mkdir(target, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(target, "root"), []byte("0 3 * * * /bin/true\n"), 0o600))
	link := filepath.Join(dir, "spool")
	require.NoError(t, os.Symlink(target, link))

	_, matched, _, err := resolveCronIncludes([]string{link + "/*", target + "/*"}, dir, filepath.Join(dir, "runwisp.toml"))
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(link, "root")}, matched)
}

// TestAssertPrivilegedConfigTrust_NonContainerRefusesSymlinkedConfig: outside a
// container, a root daemon (faked here via euid) still runs the full trust
// check — proven with a symlinked config, since a real ownership mismatch
// can't be faked without actually running as root.
func TestAssertPrivilegedConfigTrust_NonContainerRefusesSymlinkedConfig(t *testing.T) {
	prev := RunningInContainer
	RunningInContainer = func() bool { return false }
	t.Cleanup(func() { RunningInContainer = prev })

	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.toml")
	require.NoError(t, os.WriteFile(realPath, []byte("[tasks.hello]\nrun = \"true\"\n"), 0o600))
	link := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.Symlink(realPath, link))

	loaded, err := Load(link)
	require.NoError(t, err)

	err = assertPrivilegedConfigTrust(loaded, link, 0)
	require.ErrorContains(t, err, "symlink")
}

// TestAssertPrivilegedConfigTrust_ContainerSkipsTrustCheck: the official Docker
// image runs as root by design and expects the operator's own bind mount
// (docker/Dockerfile, docs/getting-started/docker), whose host-side ownership
// the daemon has no way to corroborate. Inside a container, the whole trust
// check must be skipped even though the daemon is privileged (euid 0) — shown
// here with a symlinked config, which would otherwise be refused outright.
func TestAssertPrivilegedConfigTrust_ContainerSkipsTrustCheck(t *testing.T) {
	prev := RunningInContainer
	RunningInContainer = func() bool { return true }
	t.Cleanup(func() { RunningInContainer = prev })

	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.toml")
	require.NoError(t, os.WriteFile(realPath, []byte("[tasks.hello]\nrun = \"true\"\n"), 0o600))
	link := filepath.Join(dir, "runwisp.toml")
	require.NoError(t, os.Symlink(realPath, link))

	loaded, err := Load(link)
	require.NoError(t, err)

	require.NoError(t, assertPrivilegedConfigTrust(loaded, link, 0))
}

// TestCronTrust_UnresolvableRunAsRefused: the run-as account is what corroborates
// the ownership of a spool file, so an account this machine can't resolve leaves
// the one check standing between that file and daemon-privileged execution
// unmakeable. Refuse while there's still a place to say why.
func TestCronTrust_UnresolvableRunAsRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nobody-by-that-name")
	require.NoError(t, os.WriteFile(path, []byte("0 3 * * * /bin/true\n"), 0o600))

	err := assertCronFileTrusted(path, "runwisp-no-such-account-9f3a")
	require.ErrorContains(t, err, "cannot resolve that account")
}

// TestIncludeCron_NoExpansionOfCronText pairs with the importer's ${...}
// escaping: crond performs no substitution, so neither may we. Without the
// escape this load fails outright ("environment variable DB is not set"), which
// would take every other job in the crontab down with it.
func TestIncludeCron_NoExpansionOfCronText(t *testing.T) {
	t.Setenv("RUNWISP_TEST_CRON_CANARY", "LEAKED")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/dump": "CANARY=${RUNWISP_TEST_CRON_CANARY}\n" +
			"\n# nightly ${DB} dump\n" +
			"0 3 * * * /usr/local/bin/dump.sh ${DB}\n",
	})

	cfg := loadTree(t, dir)
	task := findTask(t, cfg, "nightly-db-dump")
	assert.Contains(t, task.Description, "${DB}")
	assert.Equal(t, "${RUNWISP_TEST_CRON_CANARY}", task.Env["CANARY"])
	assert.Contains(t, task.Run, "${DB}", "run reaches the shell verbatim")
	assert.NotContains(t, strings.Join([]string{task.Description, task.Env["CANARY"], task.Run}, "\n"), "LEAKED")
}

// TestIncludeCron_StaleAfterEdit: `crontab -e` must make `runwisp status` say
// "config changed on disk", which is what tells the operator to reload.
func TestIncludeCron_StaleAfterEdit(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/backup": "0 3 * * * /usr/local/bin/backup.sh\n",
	})
	root := filepath.Join(dir, "runwisp.toml")
	cfg := loadTree(t, dir)

	snap := NewSnapshot(root, cfg, time.Now())
	require.False(t, snap.Stale())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "crontabs", "backup"),
		[]byte("0 5 * * * /usr/local/bin/backup.sh\n"), 0o600))
	assert.True(t, snap.Stale(), "an edited crontab is a changed config")
}

// TestIncludeCron_InIncludedFileIsHardError: include_cron lives in [daemon],
// which may only appear in the root config, so this is really a check that the
// existing singleton rule covers the new key.
func TestIncludeCron_InIncludedFileIsHardError(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include = ["conf.d/*.toml"]
`,
		"conf.d/a.toml": `
[daemon]
include_cron = ["/etc/cron.d/*"]

[tasks.a]
run = "echo a"
`,
	})

	_, err := Load(filepath.Join(dir, "runwisp.toml"))
	require.ErrorContains(t, err, "[daemon]")
}

// TestIncludeCron_SystemCrontabTakesItsUserColumn: a /etc/cron.d-shaped file
// carries a user column, and honoring it is privilege-*reducing* — the job runs
// as the account the crontab names rather than as the daemon.
func TestIncludeCron_SystemCrontabTakesItsUserColumn(t *testing.T) {
	stubCronUsers(t, "postgres")
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		// A path containing cron.d is what makes this the system format — the sixth
		// field is a username, not the first word of the command.
		"cron.d/backup": "0 3 * * * postgres /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	task := findTask(t, cfg, "backup")
	assert.Equal(t, "postgres", task.RunUser)
	assert.Equal(t, "/usr/local/bin/backup.sh", task.Run, "the user column is not part of the command")
	assert.Equal(t, "~", task.WorkingDir, "crond runs a system job in its own user's home")
}

// TestIncludeCron_SystemLineMissingItsUserColumnIsNotScheduled is the bug this
// check exists for: a /etc/cron.d line written without its user column reads as
// user `echo` running `"…"`, and `echo` is a perfectly well-shaped login name, so
// the shape sniff alone let it through — the daemon scheduled a task nobody wrote,
// which then failed as `user "echo" not found` once a minute, forever.
//
// crond declines the line because the sixth field is no account. So does RunWisp.
func TestIncludeCron_SystemLineMissingItsUserColumnIsNotScheduled(t *testing.T) {
	stubCronUsers(t, "root", "deploy")
	stubCronFlavor(t, importer.CronFlavorUnknown)
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["cron.d/*"]
`,
		"cron.d/broken": "* * * * * echo \"no user column, should never run\"\n" +
			"0 4 * * * deploy /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"backup-broken"}, taskNames(cfg),
		"the malformed line must not become a task, and must not take the good line with it")

	require.Len(t, cfg.CronFindings, 1)
	f := cfg.CronFindings[0]
	assert.False(t, f.Skipped, "cron wasn't running it either, so a takeover may go on")
	assert.Contains(t, f.Reason, "cron ignores this line")
	assert.Equal(t, 1, f.Line, "the operator needs file:line, not a derived task name")
	assert.Contains(t, f.Reason, "echo")

	// And it reaches the operator: this is the warning list boot and `runwisp
	// validate` both print.
	warnings := strings.Join(cronSourceWarnings(cfg), "\n")
	assert.Contains(t, warnings, "cron.d/broken")
}

// TestIncludeCron_PerUserFileRunsAsTheDaemon: nothing infers a run identity from
// a path. A per-user-shaped file's jobs run as the daemon's own account, which is
// documented rather than guessed — a filename deciding a uid would be a
// privilege escalation dressed as a convenience.
func TestIncludeCron_PerUserFileRunsAsTheDaemon(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["spool/*"]
`,
		"spool/alice": "0 3 * * * /usr/local/bin/backup.sh\n",
	})

	cfg := loadTree(t, dir)
	task := findTask(t, cfg, "backup")
	assert.Empty(t, task.RunUser, "no identity is inferred from the filename")

	// working_dir still resolves to a home, but the daemon's own — crond runs a
	// per-user job in that user's home, and here that user *is* the daemon.
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, home, task.WorkingDir)
}

// TestCronReadOrderPutsBareNamesFirst: who keeps a bare name is settled by the
// kind of source, not by where its path sorts.
func TestCronReadOrderPutsBareNamesFirst(t *testing.T) {
	paths := []string{
		"/etc/cron.d/aaa",
		"/opt/app/jobs.cron",
		"/etc/crontab",
		"/var/spool/cron/crontabs/ops",
		"/var/spool/cron/crontabs/root",
	}
	slices.SortFunc(paths, cronReadOrder)
	assert.Equal(t, []string{
		"/var/spool/cron/crontabs/root",
		"/etc/crontab",
		"/etc/cron.d/aaa",
		"/opt/app/jobs.cron",
		"/var/spool/cron/crontabs/ops",
	}, paths)
}

// TestIncludeCron_BareWordCommandStillRuns is the regression for the sniff that
// asks whether a line's sixth field looks like a username. On a per-user file it
// fires on any bare-word command — `echo ticked`, `psql -c …`, `borg create …` —
// and for a live source a suspect row is dropped, not annotated. So with the sniff
// on, ordinary crontabs silently ran nothing at all.
func TestIncludeCron_BareWordCommandStillRuns(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/jobs": "* * * * * echo ticked\n",
	})

	cfg := loadTree(t, dir)
	task := findTask(t, cfg, "echo")
	assert.Equal(t, "echo ticked", task.Run, "the whole command, with no field read as a username")
	assert.Empty(t, task.RunUser)
	assert.Empty(t, cfg.CronFindings, "and nothing to warn about")
}

// TestIncludeCron_BareDescriptorNoCommandIsSkippedNotEmptyRun guards the live
// include_cron path against a bare descriptor (`@daily` with nothing after it)
// becoming a task with `run = ""`. crond never runs a descriptor with no
// command — RunWisp must treat the line the same way it treats any other
// unparseable line: skipped and reported, with the rest of the file still
// loading.
func TestIncludeCron_BareDescriptorNoCommandIsSkippedNotEmptyRun(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["crontabs/*"]
`,
		"crontabs/jobs": "@daily\n0 3 * * * /usr/local/bin/good.sh\n",
	})

	cfg := loadTree(t, dir)
	assert.Equal(t, []string{"good"}, taskNames(cfg))
	for _, task := range cfg.Tasks {
		assert.NotEmpty(t, task.Run, "task %q must not have an empty run command", task.Name)
	}

	require.Len(t, cfg.CronFindings, 1)
	skip := cfg.CronFindings[0]
	assert.True(t, skip.Skipped)
	assert.Empty(t, skip.Task, "a job that isn't running has no task name")
	assert.Equal(t, 1, skip.Line)
	assert.Equal(t, "@daily", skip.Source)
}

// stubCronServiceProbe replaces the systemctl-backed liveness probe for the
// duration of one test, so a test can assert both branches (active/enabled
// via the init system, and the pid-file fallback when it's unavailable)
// without a real systemd on the machine running the suite.
func stubCronServiceProbe(t *testing.T, active, enabled, ok bool) {
	t.Helper()
	prev := cronprobe.ServiceProbe
	cronprobe.ServiceProbe = func([]string) (bool, bool, bool) { return active, enabled, ok }
	t.Cleanup(func() { cronprobe.ServiceProbe = prev })
}

// stubCronPidFiles points the no-systemctl fallback at pid files a test wrote,
// rather than the real /run/crond.pid a CI image might actually have.
func stubCronPidFiles(t *testing.T, paths []string) {
	t.Helper()
	prev := cronprobe.PidFiles
	cronprobe.PidFiles = paths
	t.Cleanup(func() { cronprobe.PidFiles = prev })
}

// cronHoldConfig builds the Config shape the hold gate and its warning read: one
// cron-sourced task per file, then the real probe and the real stamping pass. It
// goes through markCronHold rather than setting HeldBy by hand so a test can't
// assert a hold the loader wouldn't actually produce.
func cronHoldConfig(t *testing.T, files, pidCandidates []string) *Config {
	t.Helper()
	stubCronPidFiles(t, pidCandidates)
	cfg := &Config{}
	for i, f := range files {
		cfg.Tasks = append(cfg.Tasks, model.Task{
			Name:       fmt.Sprintf("job%d", i),
			Cron:       "* * * * *",
			Run:        "true",
			Source:     model.SourceCron,
			SourceFile: f,
		})
	}
	cfg.cronFiles = files
	if len(files) > 0 {
		cfg.cronDaemon = cronprobe.Probe()
	}
	markCronHold(cfg)
	return cfg
}

// TestHeld is the guard on the most likely way an include_cron setup goes wrong:
// RunWisp and cron both owning the same crontabs. The gate stops the jobs from
// actually firing twice, so what the surfaces need from here is which tasks are
// held and in what sense cron is live.
func TestHeld(t *testing.T) {
	dir := t.TempDir()
	livePid := filepath.Join(dir, "crond.pid")
	require.NoError(t, os.WriteFile(livePid, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600))
	deadPid := filepath.Join(dir, "dead.pid")
	require.NoError(t, os.WriteFile(deadPid, []byte("999999999\n"), 0o600))
	missingPid := filepath.Join(dir, "nope.pid")

	t.Run("systemctl reports active holds the jobs", func(t *testing.T) {
		stubCronServiceProbe(t, true, false, true)
		held := Held(cronHoldConfig(t, []string{"/etc/cron.d/backup"}, []string{missingPid}))
		assert.True(t, held.Any())
		assert.Equal(t, []string{"job0"}, held.Tasks)
		assert.Contains(t, held.CronState, "is running")
	})

	t.Run("systemctl reports enabled but not active still holds", func(t *testing.T) {
		stubCronServiceProbe(t, false, true, true)
		held := Held(cronHoldConfig(t, []string{"/etc/crontab"}, []string{missingPid}))
		require.True(t, held.Any())
		assert.Contains(t, held.CronState, "next boot")
	})

	t.Run("systemctl reports neither active nor enabled, nothing held", func(t *testing.T) {
		stubCronServiceProbe(t, false, false, true)
		cfg := cronHoldConfig(t, []string{"/etc/crontab"}, []string{livePid})
		assert.False(t, Held(cfg).Any(),
			"the init system is the authority when it can answer at all")
		assert.Empty(t, cfg.Tasks[0].HeldBy)
	})

	// A live crond reads /var/spool/cron just as much as /etc/cron.d, so a
	// spool-only include has to be held too.
	t.Run("systemctl unavailable, live pidfile holds a spool-only include", func(t *testing.T) {
		stubCronServiceProbe(t, false, false, false)
		cfg := cronHoldConfig(t, []string{"/var/spool/cron/crontabs/alice"}, []string{missingPid, livePid})
		held := Held(cfg)
		require.True(t, held.Any())
		assert.Contains(t, held.CronState, "live pidfile")
		assert.Equal(t, model.HeldByCron, cfg.Tasks[0].HeldBy)
	})

	// A pidfile only counts when the pid inside it is a live process, so a
	// crond that crashed without cleaning up, or a stale file baked into an
	// image, holds nothing.
	t.Run("systemctl unavailable, stale pidfile holds nothing", func(t *testing.T) {
		stubCronServiceProbe(t, false, false, false)
		cfg := cronHoldConfig(t, []string{"/etc/crontab"}, []string{deadPid})
		assert.False(t, Held(cfg).Any())
		assert.Empty(t, cfg.Tasks[0].HeldBy)
	})

	t.Run("no cron files, nothing held even if crond is live", func(t *testing.T) {
		stubCronServiceProbe(t, true, true, true)
		assert.False(t, Held(cronHoldConfig(t, nil, []string{livePid})).Any())
	})

	t.Run("a nil config holds nothing", func(t *testing.T) {
		assert.False(t, Held(nil).Any())
	})

	t.Run("every held task is named, in config order", func(t *testing.T) {
		stubCronServiceProbe(t, true, false, true)
		cfg := cronHoldConfig(t,
			[]string{"/etc/cron.d/backup", "/etc/cron.d/vacuum"}, []string{missingPid})
		assert.Equal(t, []string{"job0", "job1"}, Held(cfg).Tasks)
	})
}

// TestUnownedCronFilesWarning covers the one live-crond case a hold cannot: the
// gate is per-file, so a crontab-format file cron never looks in is RunWisp's
// alone and must not be held — but if cron somehow does read it, that is a real
// double fire, and saying so is the only honest thing left.
func TestUnownedCronFilesWarning(t *testing.T) {
	missingPid := filepath.Join(t.TempDir(), "nope.pid")

	t.Run("a file cron does not own is not held and warns", func(t *testing.T) {
		stubCronServiceProbe(t, true, false, true)
		cfg := cronHoldConfig(t, []string{"/opt/myapp/jobs.cron"}, []string{missingPid})
		got := unownedCronFilesWarning(cfg)
		require.Len(t, got, 1)
		assert.Contains(t, got[0], "/opt/myapp/jobs.cron")
		assert.Contains(t, got[0], "twice")
		assert.Empty(t, cfg.Tasks[0].HeldBy)
		assert.False(t, Held(cfg).Any())
	})

	t.Run("a cron-owned file is held instead of warned about", func(t *testing.T) {
		stubCronServiceProbe(t, true, false, true)
		cfg := cronHoldConfig(t, []string{"/etc/cron.d/backup"}, []string{missingPid})
		assert.Empty(t, unownedCronFilesWarning(cfg),
			"the gate held it, so nothing is firing twice — warning about it would be false")
		assert.True(t, Held(cfg).Any())
	})

	t.Run("a mixed include splits into a hold and a warning", func(t *testing.T) {
		stubCronServiceProbe(t, true, false, true)
		cfg := cronHoldConfig(t,
			[]string{"/etc/cron.d/backup", "/opt/myapp/jobs.cron"}, []string{missingPid})
		got := unownedCronFilesWarning(cfg)
		require.Len(t, got, 1)
		assert.Contains(t, got[0], "/opt/myapp/jobs.cron")
		assert.NotContains(t, got[0], "/etc/cron.d/backup")
		assert.Equal(t, []string{"job0"}, Held(cfg).Tasks)
		assert.Empty(t, cfg.Tasks[1].HeldBy)
	})

	t.Run("a dead crond warns about nothing", func(t *testing.T) {
		stubCronServiceProbe(t, false, false, true)
		cfg := cronHoldConfig(t, []string{"/opt/myapp/jobs.cron"}, []string{missingPid})
		assert.Empty(t, unownedCronFilesWarning(cfg))
	})
}

// TestMarkCronHoldLeavesNonCronTasksAlone pins the gate to provenance: a task the
// operator wrote in their own TOML is theirs to schedule no matter what cron is
// doing, and one imported into TOML by `runwisp import cron` is deliberately out
// of scope for the gate.
func TestMarkCronHoldLeavesNonCronTasksAlone(t *testing.T) {
	stubCronServiceProbe(t, true, false, true)
	cfg := &Config{Tasks: []model.Task{
		{Name: "native", Cron: "* * * * *", Run: "true"},
		{Name: "staged", Cron: "* * * * *", Run: "true",
			Source: model.SourceStaged, SourceFile: "/etc/runwisp/runwisp.d/imported.toml"},
	}}
	cfg.cronFiles = []string{"/etc/crontab"}
	cfg.cronDaemon = cronprobe.Probe()
	markCronHold(cfg)

	require.True(t, cfg.cronDaemon.Live, "the probe has to be reporting live for this to prove anything")
	assert.Empty(t, cfg.Tasks[0].HeldBy)
	assert.Empty(t, cfg.Tasks[1].HeldBy)
}

// TestMarkCronHoldClearsAStaleHold: markCronHold must clear a hold as well as
// stamp one, or a hold refreshed on a live config outlives the cron daemon and
// the jobs stop running entirely.
func TestMarkCronHoldClearsAStaleHold(t *testing.T) {
	cfg := &Config{Tasks: []model.Task{{
		Name: "backup", Cron: "* * * * *", Run: "true",
		Source: model.SourceCron, SourceFile: "/etc/cron.d/backup",
		HeldBy: model.HeldByCron,
	}}}
	cfg.cronFiles = []string{"/etc/cron.d/backup"}

	assert.Equal(t, []string{"backup"}, markCronHold(cfg), "clearing a hold is a change")
	assert.Empty(t, cfg.Tasks[0].HeldBy)
	assert.Empty(t, markCronHold(cfg), "and re-deriving the same answer is not")
}

// TestWithCronHold covers the entry point the runtime watcher calls once a minute.
func TestWithCronHold(t *testing.T) {
	cronOwned := model.Task{
		Name: "backup", Cron: "* * * * *", Run: "true",
		Source: model.SourceCron, SourceFile: "/etc/cron.d/backup",
	}
	live := cronprobe.State{Live: true, State: "is running"}

	t.Run("a live daemon takes the hold", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{cronOwned}}
		got, changed := WithCronHold(cfg, live)
		assert.Equal(t, []string{"backup"}, changed)
		assert.Equal(t, model.HeldByCron, got.Tasks[0].HeldBy)
		assert.True(t, Held(got).Any(), "and the surfaces read the new config, not the old one")
	})

	t.Run("a retired daemon releases it", func(t *testing.T) {
		held := cronOwned
		held.HeldBy = model.HeldByCron
		got, changed := WithCronHold(&Config{Tasks: []model.Task{held}}, cronprobe.State{})
		assert.Equal(t, []string{"backup"}, changed)
		assert.Empty(t, got.Tasks[0].HeldBy)
	})

	// The reconciler hands &cfg.Tasks[i] straight to the TaskRegistry, and the API,
	// TUI and Web UI read those same values concurrently. Flipping HeldBy in place
	// would be a data race with every one of them.
	t.Run("the input config and its task values are untouched", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{cronOwned}}
		before := &cfg.Tasks[0]
		got, _ := WithCronHold(cfg, live)

		require.NotSame(t, cfg, got)
		assert.Empty(t, before.HeldBy, "the pointer the registry holds must not have moved")
		assert.False(t, Held(cfg).Any())
	})

	t.Run("no change returns the config it was given", func(t *testing.T) {
		cfg := &Config{Tasks: []model.Task{cronOwned}}
		got, changed := WithCronHold(cfg, cronprobe.State{})
		assert.Empty(t, changed)
		assert.Same(t, cfg, got)
	})

	t.Run("a nil config is not a panic", func(t *testing.T) {
		got, changed := WithCronHold(nil, live)
		assert.Nil(t, got)
		assert.Empty(t, changed)
	})
}

// TestCronHold covers the guard the runtime watcher uses to stay off boxes it has
// nothing to say about: without include_cron, probing the machine every minute
// could not change a single scheduling decision.
func TestCronHold(t *testing.T) {
	assertReadsCron := func(t *testing.T, want bool, cfg *Config) {
		t.Helper()
		_, got := CronHold(cfg)
		assert.Equal(t, want, got)
	}
	assertReadsCron(t, false, nil)
	assertReadsCron(t, false, &Config{})
	assertReadsCron(t, true, &Config{cronMerge: cronMerge{cronFiles: []string{"/etc/crontab"}}})

	live := cronprobe.State{Live: true, State: "is running"}
	state, _ := CronHold(&Config{cronDaemon: live})
	assert.Equal(t, live, state, "the watcher starts from the answer the config was resolved with")
}

// stubCronFlavor pretends this box runs the given cron implementation.
func stubCronFlavor(t *testing.T, flavor importer.CronFlavor) {
	t.Helper()
	prev := cronFlavor
	cronFlavor = func() importer.CronFlavor { return flavor }
	t.Cleanup(func() { cronFlavor = prev })
}

// TestIncludeCron_CronTZFollowsHostFlavor: a taken-over job keeps firing when
// the host's cron fired it. cronie schedules by CRON_TZ; Debian cron ignores it
// and fires in the system zone. The host's answer only applies to a file its
// cron reads itself: a crontab only RunWisp reads was never fired by it.
func TestIncludeCron_CronTZFollowsHostFlavor(t *testing.T) {
	tests := []struct {
		name     string
		flavor   importer.CronFlavor
		file     string
		wantZone string
	}{
		{name: "cronie host", flavor: importer.CronFlavorUnknown, file: "cron.d/backup", wantZone: "Europe/Bratislava"},
		{name: "debian host", flavor: importer.CronFlavorDebian, file: "cron.d/backup"},
		{name: "debian host, file cron never read", flavor: importer.CronFlavorDebian, file: "crontabs/backup", wantZone: "Europe/Bratislava"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubCronUsers(t, "root")
			stubCronFlavor(t, tt.flavor)
			user := ""
			if strings.HasPrefix(tt.file, "cron.d/") {
				user = "root "
			}
			dir := writeFileTree(t, map[string]string{
				"runwisp.toml": "[daemon]\ninclude_cron = [\"" + filepath.Dir(tt.file) + "/*\"]\n",
				tt.file:        "CRON_TZ=Europe/Bratislava\n0 3 * * * " + user + "/usr/local/bin/backup.sh\n",
			})

			cfg := loadTree(t, dir)
			task := findTask(t, cfg, "backup")
			assert.Equal(t, tt.wantZone, task.Timezone)
			assert.Equal(t, "Europe/Bratislava", task.Env["CRON_TZ"], "both crons export it to the job")

			warnings := strings.Join(Warnings(cfg), "\n")
			scan := ScanCronSources([]string{filepath.Join(dir, filepath.Dir(tt.file), "*")}, filepath.Join(dir, "runwisp.toml"))
			if tt.wantZone == "" {
				assert.Contains(t, warnings, "CRON_TZ=Europe/Bratislava, which this host's Debian cron ignores")
				assert.Equal(t, []string{filepath.Join(dir, tt.file)}, scan.CronTZIgnored)
			} else {
				assert.NotContains(t, warnings, "CRON_TZ")
				assert.Empty(t, scan.CronTZIgnored)
			}
		})
	}
}

// TestIncludeCron_ReadsAnAnacrontab: on Debian, Ubuntu and Fedora anacron, not
// cron, runs cron.daily/weekly/monthly. A takeover that never read the
// anacrontab left those jobs out of RunWisp while anacron kept running them
// unseen. A user anacrontab (`anacron -t`) runs as the daemon's own account.
func TestIncludeCron_ReadsAnAnacrontab(t *testing.T) {
	dir := writeFileTree(t, map[string]string{
		"runwisp.toml": `
[daemon]
include_cron = ["anacrontab"]
`,
		"anacrontab": "SHELL=/bin/sh\n1	5	cron.daily	run-parts --report /etc/cron.daily\n",
	})
	cfg := loadTree(t, dir)
	require.Equal(t, []string{"cron-daily"}, taskNames(cfg))
	task := cfg.Tasks[0]
	assert.Equal(t, "5 7 * * *", task.Cron)
	assert.Equal(t, 1, task.CatchUpValue(), "anacron runs a missed job once")
	assert.Equal(t, "", task.RunUser)
	assert.Equal(t, model.SourceCron, task.Source)
}

// TestCronHold_AnacrontabFollowsAnacron: /etc/anacrontab jobs are held while
// anacron is live and released once it is retired, independently of cron.
func TestCronHold_AnacrontabFollowsAnacron(t *testing.T) {
	anacronOnly := cronprobe.State{AnacronLive: true, AnacronState: "(anacron) is running"}
	cronOnly := cronprobe.State{Live: true, State: "is running"}
	assert.True(t, heldByLiveCron(anacronOnly, "/etc/anacrontab"))
	assert.False(t, heldByLiveCron(anacronOnly, "/etc/crontab"))
	assert.False(t, heldByLiveCron(cronOnly, "/etc/anacrontab"))
	assert.True(t, heldByLiveCron(cronOnly, "/etc/crontab"))
	assert.False(t, heldByLiveCron(anacronOnly, "/opt/app/anacrontab"),
		"anacron never reads a file outside /etc/anacrontab")
}
