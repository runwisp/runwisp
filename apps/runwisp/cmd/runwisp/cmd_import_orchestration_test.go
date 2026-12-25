// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
)

// tempFile writes content to a new file in t.TempDir() and returns its path.
func tempFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// openTempFile creates a regular file holding content and returns it positioned
// at the start. A regular file is never a TTY, so it stands in for piped stdin.
func openTempFile(t *testing.T, content string) *os.File {
	t.Helper()
	path := tempFile(t, "stdin", content)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestRunImportCronStdout(t *testing.T) {
	src := tempFile(t, "crontab", "# nightly backup\n0 0 * * * /usr/bin/backup.sh\n")
	var stdout, stderr bytes.Buffer
	err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, importOpts{})
	if err != nil {
		t.Fatalf("runImportCron: %v", err)
	}
	if !strings.Contains(stdout.String(), "[tasks.nightly-backup]") {
		t.Errorf("stdout missing task block:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Imported crontab") {
		t.Errorf("stderr missing summary:\n%s", stderr.String())
	}
}

func TestRunImportCronOpenError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportCron(&stdout, &stderr, openTempFile(t, ""),
		filepath.Join(t.TempDir(), "nope.crontab"), importer.CronOptions{}, Flags{}, importOpts{})
	if err == nil {
		t.Fatal("expected an error opening a missing file")
	}
	if _, ok := isUserFacing(err); !ok {
		t.Errorf("expected a userFacingError, got %T: %v", err, err)
	}
}

func TestRunImportCronWriteAndForce(t *testing.T) {
	src := tempFile(t, "crontab", "0 0 * * * /usr/bin/backup.sh\n")
	target := filepath.Join(t.TempDir(), "out.toml")
	opts := importOpts{output: target}

	var stdout, stderr bytes.Buffer
	if err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, opts); err != nil {
		t.Fatalf("first write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "[tasks.backup]") {
		t.Errorf("target file missing task block:\n%s", got)
	}
	if !strings.Contains(stderr.String(), "Wrote "+target) {
		t.Errorf("summary should report the written path:\n%s", stderr.String())
	}

	// Re-writing an existing target without --force on a non-terminal must error
	// rather than clobber silently.
	stdout.Reset()
	stderr.Reset()
	err = runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, opts)
	if err == nil {
		t.Fatal("expected an error overwriting without --force")
	}
	if u, _ := isUserFacing(err); u == nil || !strings.Contains(u.title, "already exists") {
		t.Errorf("expected an 'already exists' userFacingError, got %v", err)
	}

	// With --force it overwrites.
	opts.force = true
	if err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, opts); err != nil {
		t.Fatalf("forced overwrite: %v", err)
	}
}

// TestRunImportCronForcedOverwriteIsAtomic: --force used to truncate and
// rewrite the target in place, so a crash mid-write could leave it empty. It
// now goes through configedit's temp+rename, which installs a new inode.
func TestRunImportCronForcedOverwriteIsAtomic(t *testing.T) {
	src := tempFile(t, "crontab", "0 0 * * * /usr/bin/backup.sh\n")
	target := tempFile(t, "out.toml", "# old\n")
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, importOpts{output: target, force: true}); err != nil {
		t.Fatalf("forced overwrite: %v", err)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("forced overwrite rewrote the target in place instead of replacing it atomically")
	}
	if after.Mode().Perm() != 0o600 {
		t.Errorf("overwrite must keep the target's mode 0600, got %o", after.Mode().Perm())
	}
}

func TestRunImportCronWriteToConfigPath(t *testing.T) {
	// --write installs the two-tier layout: the config path is created and wired,
	// and the task itself lands in the machine-owned runwisp.d staging file.
	src := tempFile(t, "crontab", "0 0 * * * /usr/bin/backup.sh\n")
	dir := t.TempDir()
	cfg := filepath.Join(dir, "runwisp.toml")
	var stdout, stderr bytes.Buffer
	err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{CfgFile: cfg}, importOpts{write: true})
	if err != nil {
		t.Fatalf("runImportCron --write: %v", err)
	}
	rootBytes, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatalf("--write should have created the config path: %v", err)
	}
	if !strings.Contains(string(rootBytes), `include = ["runwisp.d/*.toml"]`) {
		t.Errorf("root config should be wired to load runwisp.d:\n%s", rootBytes)
	}
	staging := filepath.Join(dir, "runwisp.d", "imported.toml")
	stagingBytes, err := os.ReadFile(staging)
	if err != nil {
		t.Fatalf("--write should have written the staging file: %v", err)
	}
	if !strings.Contains(string(stagingBytes), "[tasks.backup]") {
		t.Errorf("staging file missing task block:\n%s", stagingBytes)
	}
}

func TestRunImportCronInvalidGeneratesNote(t *testing.T) {
	// An unparseable cron expression still imports, but the generated config
	// doesn't validate — the summary must say so instead of claiming success.
	src := tempFile(t, "crontab", "99 99 * * * /usr/bin/broken.sh\n")
	var stdout, stderr bytes.Buffer
	// The draft still goes out, but the exit status says it can't load, so a
	// script piping it somewhere notices.
	err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, importOpts{})
	if err == nil || !strings.Contains(err.Error(), "won't load") {
		t.Fatalf("runImportCron err = %v, want the won't-load error", err)
	}
	if !strings.Contains(stdout.String(), "[tasks.broken]") {
		t.Errorf("stdout should still carry the draft TOML:\n%s", stdout.String())
	}
	// The row itself carries the parser's own words for what's wrong, and the
	// verdict says the config won't load — so the epilogue points at the rows
	// rather than repeating config.Load's error underneath them.
	out := stderr.String()
	for _, want := range []string{
		"! broken",
		"didn't parse",
		"can't load until fixed",
		"Fix the items above",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary should contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "didn't validate yet") {
		t.Errorf("the raw config.Load dump adds nothing when the rows already explain it:\n%s", out)
	}
}

// TestRunImportCronQuietStillReportsBlocking is the --quiet regression: a broken
// crontab under --quiet used to print nothing and exit 0, so a script wrote a
// config that would not load and said so nowhere. --quiet silences the
// inventory, not the alarm — and naming the task is the difference between
// "something's wrong somewhere" and an actionable message.
func TestRunImportCronQuietStillReportsBlocking(t *testing.T) {
	src := tempFile(t, "crontab", "0 0 * * * /usr/bin/fine.sh\n99 99 * * * /usr/bin/broken.sh\n")
	var stdout, stderr bytes.Buffer
	if err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, importOpts{quiet: true}); err == nil {
		t.Fatal("runImportCron: want an error for a config that won't load")
	}
	out := stderr.String()
	for _, want := range []string{"broken", "didn't parse", "can't load until fixed"} {
		if !strings.Contains(out, want) {
			t.Errorf("quiet mode must still report %q:\n%s", want, out)
		}
	}
	// The inventory itself stays silent: no header, and no row for the job that
	// imported cleanly.
	for _, unwanted := range []string{"Imported crontab", "fine.sh"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("quiet mode should not print %q:\n%s", unwanted, out)
		}
	}
}

func TestRunImportCronQuiet(t *testing.T) {
	src := tempFile(t, "crontab", "0 0 * * * /usr/bin/backup.sh\n")
	var stdout, stderr bytes.Buffer
	if err := runImportCron(&stdout, &stderr, openTempFile(t, ""), src,
		importer.CronOptions{}, Flags{}, importOpts{quiet: true}); err != nil {
		t.Fatalf("runImportCron: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("quiet mode should suppress the summary, got:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "[tasks.backup]") {
		t.Errorf("stdout should still carry the TOML:\n%s", stdout.String())
	}
}

func TestRunImportSupervisordFile(t *testing.T) {
	conf := tempFile(t, "supervisord.conf",
		"[program:web]\ncommand=/usr/bin/web --serve\nautostart=true\n")
	var stdout, stderr bytes.Buffer
	if err := runImportSupervisord(&stdout, &stderr, openTempFile(t, ""),
		[]string{conf}, Flags{}, importOpts{}); err != nil {
		t.Fatalf("runImportSupervisord: %v", err)
	}
	if !strings.Contains(stdout.String(), "[services.web]") {
		t.Errorf("stdout missing service block:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Imported supervisord config") {
		t.Errorf("stderr missing summary:\n%s", stderr.String())
	}
}

func TestRunImportSupervisordStdin(t *testing.T) {
	stdin := openTempFile(t, "[program:web]\ncommand=/usr/bin/web\n")
	var stdout, stderr bytes.Buffer
	if err := runImportSupervisord(&stdout, &stderr, stdin, nil, Flags{}, importOpts{}); err != nil {
		t.Fatalf("runImportSupervisord (stdin): %v", err)
	}
	if !strings.Contains(stdout.String(), "[services.web]") {
		t.Errorf("stdout missing service block:\n%s", stdout.String())
	}
}

func TestRunImportSupervisordDashStdin(t *testing.T) {
	stdin := openTempFile(t, "[program:web]\ncommand=/usr/bin/web\n")
	var stdout, stderr bytes.Buffer
	if err := runImportSupervisord(&stdout, &stderr, stdin, []string{"-"}, Flags{}, importOpts{}); err != nil {
		t.Fatalf("runImportSupervisord (-): %v", err)
	}
	if !strings.Contains(stdout.String(), "[services.web]") {
		t.Errorf("stdout missing service block:\n%s", stdout.String())
	}
}

func TestRunImportSupervisordDashRefusesEmptyStdin(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportSupervisord(&stdout, &stderr, openTempFile(t, "\n"), []string{"-"}, Flags{}, importOpts{})
	if u, _ := isUserFacing(err); u == nil || !strings.Contains(u.title, "nothing came in on stdin") {
		t.Errorf("expected an empty stdin userFacingError, got %v", err)
	}
}

func TestRunImportSupervisordMixStdinAndFiles(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportSupervisord(&stdout, &stderr, openTempFile(t, ""),
		[]string{"-", "other.conf"}, Flags{}, importOpts{})
	if err == nil {
		t.Fatal("mixing - with file paths should error")
	}
	if u, _ := isUserFacing(err); u == nil || !strings.Contains(u.title, "can't mix") {
		t.Errorf("expected a 'can't mix' userFacingError, got %v", err)
	}
}

func TestRunImportSupervisordReadError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportSupervisord(&stdout, &stderr, openTempFile(t, ""),
		[]string{filepath.Join(t.TempDir(), "missing.conf")}, Flags{}, importOpts{})
	if err == nil {
		t.Fatal("expected an error reading a missing supervisord file")
	}
	if u, _ := isUserFacing(err); u == nil || !strings.Contains(u.title, "failed to read") {
		t.Errorf("expected a 'failed to read' userFacingError, got %v", err)
	}
}

func TestOpenImportSourceStdin(t *testing.T) {
	stdin := openTempFile(t, "hello")
	r, closeFn, err := openImportSource("-", stdin)
	if err != nil {
		t.Fatalf("openImportSource(-): %v", err)
	}
	defer closeFn()
	if got, _ := io.ReadAll(r); string(got) != "hello" {
		t.Errorf("openImportSource(-) should read stdin, got %q", got)
	}
}

func TestValidateGeneratedTOML(t *testing.T) {
	if err := validateGeneratedTOML("this is not = valid toml ["); err == nil {
		t.Error("expected invalid TOML to fail validation")
	}
	good := "[tasks.backup]\ncron = \"0 0 * * *\"\nrun = \"/usr/bin/backup.sh\"\n"
	if err := validateGeneratedTOML(good); err != nil {
		t.Errorf("expected valid TOML to pass, got %v", err)
	}
}

func TestPluralizeCounts(t *testing.T) {
	cases := []struct {
		tasks, services int
		want            string
	}{
		{0, 0, "nothing"},
		{1, 0, "1 task"},
		{2, 0, "2 tasks"},
		{0, 1, "1 service"},
		{2, 3, "2 tasks, 3 services"},
	}
	for _, c := range cases {
		if got := pluralizeCounts(c.tasks, c.services); got != c.want {
			t.Errorf("pluralizeCounts(%d, %d) = %q, want %q", c.tasks, c.services, got, c.want)
		}
	}
}

// An empty pipe (no crontab, a non-interactive SSH session) used to import
// "nothing" with no hint. It now says nothing came in and what to run.
func TestRunImportCronEmptyStdinSaysWhatToRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportCron(&stdout, &stderr, openTempFile(t, "\n"), "-", importer.CronOptions{}, Flags{}, importOpts{})
	if err == nil || !strings.Contains(err.Error(), "nothing came in on stdin") || !strings.Contains(err.Error(), "crontab -l |") {
		t.Fatalf("want the empty-stdin hint, got %v", err)
	}
}

// With no file and nothing piped, `import supervisord` reads the distro's own
// config instead of importing "nothing", and says where it looked otherwise.
func TestRunImportSupervisordFindsTheDefaultConfig(t *testing.T) {
	conf := tempFile(t, "supervisord.conf", "[program:web]\ncommand=/usr/bin/web\n")
	prev := supervisordConfigPaths
	t.Cleanup(func() { supervisordConfigPaths = prev })

	supervisordConfigPaths = []string{filepath.Join(t.TempDir(), "missing.conf"), conf}
	var stdout, stderr bytes.Buffer
	if err := runImportSupervisord(&stdout, &stderr, openTempFile(t, ""), nil, Flags{}, importOpts{}); err != nil {
		t.Fatalf("runImportSupervisord: %v", err)
	}
	if !strings.Contains(stdout.String(), "[services.web]") || !strings.Contains(stderr.String(), "Reading "+conf) {
		t.Errorf("want the default config imported\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}

	supervisordConfigPaths = []string{filepath.Join(t.TempDir(), "missing.conf")}
	err := runImportSupervisord(&stdout, &stderr, openTempFile(t, ""), nil, Flags{}, importOpts{})
	if err == nil || !strings.Contains(err.Error(), "Looked in "+supervisordConfigPaths[0]) {
		t.Fatalf("want the searched paths named, got %v", err)
	}
}

// `import systemd shop-digest.timer` used to fail with "no such file": only a
// full path worked. A bare name is looked up where systemd keeps units, and the
// timer's service is then found next to it.
func TestRunImportSystemdResolvesABareUnitName(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		"digest.timer":   "[Timer]\nOnCalendar=daily\n",
		"digest.service": "[Service]\nType=oneshot\nExecStart=/usr/bin/digest\n",
	} {
		if err := os.WriteFile(filepath.Join(second, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prev := systemdUnitDirs
	t.Cleanup(func() { systemdUnitDirs = prev })
	systemdUnitDirs = []string{first, second}
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	if err := runImportSystemd(&stdout, &stderr, openTempFile(t, ""), []string{"digest.timer"}, Flags{}, importOpts{}); err != nil {
		t.Fatalf("runImportSystemd: %v", err)
	}
	if !strings.Contains(stdout.String(), "[tasks.digest]") || !strings.Contains(stderr.String(), "Reading "+filepath.Join(second, "digest.timer")) {
		t.Errorf("want the unit found by name\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestRunImportSystemdUnknownNameSaysWhereItLooked(t *testing.T) {
	prev := systemdUnitDirs
	t.Cleanup(func() { systemdUnitDirs = prev })
	systemdUnitDirs = []string{t.TempDir()}
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	err := runImportSystemd(&stdout, &stderr, openTempFile(t, ""), []string{"nope.timer"}, Flags{}, importOpts{})
	if err == nil || !strings.Contains(err.Error(), "no unit named nope.timer") || !strings.Contains(err.Error(), "Looked in "+systemdUnitDirs[0]) {
		t.Fatalf("want the searched dirs named, got %v", err)
	}
}

// A bare `import systemd` over an empty pipe emitted `[services.service] run = ""`.
func TestRunImportSystemdEmptyStdinSaysWhatToRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runImportSystemd(&stdout, &stderr, openTempFile(t, "\n"), nil, Flags{}, importOpts{})
	if err == nil || !strings.Contains(err.Error(), "nothing came in on stdin") {
		t.Fatalf("want the empty-stdin hint, got %v", err)
	}
	if strings.Contains(stdout.String(), "[services.") {
		t.Errorf("nothing should be emitted, got:\n%s", stdout.String())
	}
}
