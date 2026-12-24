// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// updateGolden regenerates the *.golden.toml fixtures from the current parser
// output instead of comparing against them. Run with:
//
//	go test ./internal/importer -run Golden -update
//
// then eyeball the diff before committing — the golden files are the contract
// the import command promises its users.
var updateGolden = flag.Bool("update", false, "rewrite the .golden.toml fixtures")

// cronGoldenCases pairs a real crontab fixture with the parse options it should
// be read under. Each case's expected TOML lives next to the input with the
// .crontab suffix replaced by .golden.toml.
var cronGoldenCases = []struct {
	name string
	file string
	opts CronOptions
	// expectNotes is the EXACT set of note kinds the fixture must produce — not a
	// subset. An import that starts saying something new about a fixture is a
	// change to what the operator reads, so it should have to be written down
	// here. Kinds rather than prose, so rewording a message isn't a test edit.
	expectNotes []NoteKind
}{
	// A per-user `crontab -l` dump: descriptors, wrappers, comments, env, TZ.
	{name: "user", file: "testdata/cron/user.crontab", expectNotes: []NoteKind{NoteRebootLongRunning}},
	// A system crontab (/etc/crontab) with the extra user column, including a
	// descriptor line that carries one. Every job gets `working_dir = "~"`, which
	// the executor resolves against the user column's home — so a system crontab
	// now imports with nothing left for a human.
	{name: "system", file: "testdata/cron/system.crontab", opts: CronOptions{System: true}, expectNotes: []NoteKind{NoteRebootLongRunning}},
	// Notes-only edge cases (MAILTO, relative SHELL, both '%' forms, dedupe, an
	// unparseable line) that must surface but still leave a valid config.
	{name: "messy", file: "testdata/cron/messy.crontab", expectNotes: []NoteKind{
		NoteMailto, NoteShellNotAbsolute, NotePercentStdin, NotePercentTranslated,
		NoteLineUnparseable, NoteRenamedCollision, NoteOutputRedirected,
	}},
	// An invalid cron expression becomes a `# TODO` and a non-loadable config —
	// the import still succeeds and tells the operator exactly what to fix.
	{name: "invalid", file: "testdata/cron/invalid.crontab", expectNotes: []NoteKind{
		NoteCronUnparseable,
	}},
	// A CRON_TZ RunWisp can't load: the expression is fine, the zone isn't, and
	// the config genuinely doesn't load — so the row must not read clean.
	{name: "badtz", file: "testdata/cron/badtz.crontab", expectNotes: []NoteKind{
		NoteTimezoneInvalid, NoteRebootLongRunning,
	}},
}

func TestCronGolden(t *testing.T) {
	for _, tc := range cronGoldenCases {
		t.Run(tc.name, func(t *testing.T) {
			in, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			res, err := ParseCrontab(strings.NewReader(string(in)), tc.opts)
			if err != nil {
				t.Fatalf("ParseCrontab: %v", err)
			}
			assertReportAccountsForTOML(t, res)
			checkGolden(t, goldenPath(tc.file), res.TOML())
			checkReportGolden(t, reportGoldenPath(tc.file), res)
			assertNotes(t, res, tc.expectNotes)
		})
	}
}

// supervisordGoldenCases pairs a supervisord config fixture (read as a single
// file via the reader path) with its expected TOML.
var supervisordGoldenCases = []struct {
	name        string
	file        string
	expectNotes []NoteKind
}{
	// Two services with the full knob set, plus skipped daemon sections and a
	// numprocs that fans out into instances. worker has no autorestart= line,
	// which is supervisord's own "unexpected" default and now gets noted, and an
	// exitcodes= that RunWisp has no equivalent for and drops.
	{name: "full", file: "testdata/supervisord/full.conf", expectNotes: []NoteKind{
		NoteSectionDaemon,         // [supervisord]/[unix_http_server]
		NoteLogsDropped,           // dropped log files
		NoteInstances,             // numprocs=3
		NoteAutorestartUnexpected, // worker's autorestart is omitted
		NoteKeysUnsupported,       // worker's exitcodes= is dropped
	}},
	// A group, an autorestart=unexpected service, a run-once task, and an
	// eventlistener RunWisp can't represent.
	{name: "mixed", file: "testdata/supervisord/mixed.conf", expectNotes: []NoteKind{
		NoteGroup,                 // [group:site]
		NoteAutorestartUnexpected, // autorestart=unexpected
		NoteRunOnce,               // autorestart=false → batch
		NoteSectionUnsupported,    // [eventlistener:memmon]
	}},
	// A config that exercises the quiet drops: an unmapped key, a value RunWisp
	// can't read, and a purely cosmetic key that must stay silent. Its program
	// also has no autorestart= line, so it gets the omitted-autorestart note too.
	{name: "lossy", file: "testdata/supervisord/lossy.conf", expectNotes: []NoteKind{
		NoteKeysUnsupported, NoteKeyUnreadable, NoteAutorestartUnexpected,
	}},
}

func TestSupervisordGolden(t *testing.T) {
	for _, tc := range supervisordGoldenCases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.Open(tc.file)
			if err != nil {
				t.Fatalf("open fixture: %v", err)
			}
			defer f.Close()
			res, err := ParseSupervisordReader(f, SupervisordOptions{})
			if err != nil {
				t.Fatalf("ParseSupervisordReader: %v", err)
			}
			assertReportAccountsForTOML(t, res)
			checkGolden(t, goldenPath(tc.file), res.TOML())
			checkReportGolden(t, reportGoldenPath(tc.file), res)
			assertNotes(t, res, tc.expectNotes)
		})
	}
}

// TestSupervisordIncludeGolden exercises the multi-file path: a top-level
// config whose [include] pulls in conf.d/*.conf, resolved relative to the file
// on disk. This can only be tested with real files, which is the whole point of
// fixture-based tests.
func TestSupervisordIncludeGolden(t *testing.T) {
	res, err := ParseSupervisordFiles([]string{"testdata/supervisord/include/supervisord.conf"}, SupervisordOptions{})
	if err != nil {
		t.Fatalf("ParseSupervisordFiles: %v", err)
	}
	assertReportAccountsForTOML(t, res)
	checkGolden(t, "testdata/supervisord/include/expected.golden.toml", res.TOML())
	checkReportGolden(t, "testdata/supervisord/include/expected.golden.report.txt", res)
}

// tableNames lists the top-level tables the emitted TOML defines — the
// [tasks.x] / [services.x] headers, without their .env children.
func tableNames(r *Result) []string {
	var out []string
	for _, b := range r.blocks {
		path := strings.Split(b.header, ".")
		if len(path) != 2 {
			continue // a .env child, or a table that names no job
		}
		out = append(out, path[1])
	}
	return out
}

// assertReportAccountsForTOML is this package's central invariant, checked
// against every fixture: the set of tables in the emitted TOML and the set of
// rows that claim to have emitted something are the same set.
//
// One direction catches the bug the report was split out to fix — a table in the
// file that no row accounts for, i.e. config appearing from nowhere. The other
// catches its mirror image, a row claiming a name that never made it into the
// file, which would have the operator looking for a task the daemon won't have.
// itemRef.emit is the only path to either, so this is really a check that no
// future code path routes around it.
func assertReportAccountsForTOML(t *testing.T, res *Result) {
	t.Helper()
	inTOML := map[string]bool{}
	for _, name := range tableNames(res) {
		if inTOML[name] {
			t.Errorf("the TOML defines %q twice", name)
		}
		inTOML[name] = true
	}
	inReport := map[string]bool{}
	for _, it := range res.Items() {
		if it.Name == "" {
			continue // a row that emitted nothing, which is the point of having rows
		}
		inReport[it.Name] = true
		if !inTOML[it.Name] {
			t.Errorf("the report lists %q but the TOML defines no table for it\n--- report ---\n%s",
				it.Name, formatReport(res))
		}
	}
	for name := range inTOML {
		if !inReport[name] {
			t.Errorf("the TOML defines %q but no report row accounts for it — a silently "+
				"imported job is exactly what this report exists to prevent\n--- report ---\n%s",
				name, formatReport(res))
		}
	}
}

// assertNotes checks that the fixture produced EXACTLY the expected set of note
// kinds — nothing missing and nothing new. The notes are the other half of an
// import's output, the human-facing "here's what needs your eyes", so a fixture
// that starts saying something else should fail until someone says it's intended.
func assertNotes(t *testing.T, res *Result, want []NoteKind) {
	t.Helper()
	got := map[NoteKind]bool{}
	for _, n := range res.Notes() {
		got[n.Kind] = true
	}
	for _, it := range res.Items() {
		for _, n := range it.Notes {
			got[n.Kind] = true
		}
	}
	wanted := map[NoteKind]bool{}
	for _, k := range want {
		wanted[k] = true
		if !got[k] {
			t.Errorf("expected a %s note\n--- report ---\n%s", k, formatReport(res))
		}
	}
	for k := range got {
		if !wanted[k] {
			t.Errorf("unexpected %s note — add it to expectNotes if intended\n--- report ---\n%s",
				k, formatReport(res))
		}
	}
}

// formatReport dumps the report as data: one line per row with its mark, name,
// schedule, and command, and its notes by slug underneath. It is deliberately
// NOT a rendering — the layout lives in the CLI, and duplicating it here would
// quietly re-implement the thing this package promises not to know about.
func formatReport(res *Result) string {
	var sb strings.Builder
	for _, it := range res.Items() {
		fmt.Fprintf(&sb, "%s\t%s\t%s\t%s\t%s\n", it.Status(), it.Source, it.Name, it.Schedule, it.Run)
		for _, n := range it.Notes {
			fmt.Fprintf(&sb, "\t%s\n", n.Kind)
		}
	}
	if notes := res.Notes(); len(notes) > 0 {
		sb.WriteString("file\n")
		for _, n := range notes {
			fmt.Fprintf(&sb, "\t%s\n", n.Kind)
		}
	}
	return sb.String()
}

// reportGoldenPath maps an input fixture to its report golden, the sibling of
// the TOML golden.
func reportGoldenPath(input string) string {
	ext := filepath.Ext(input)
	return strings.TrimSuffix(input, ext) + ".golden.report.txt"
}

// checkReportGolden pins the report itself, not just the TOML. The two are now
// separate outputs, and the report is the one that accounts for the jobs the
// TOML doesn't mention.
func checkReportGolden(t *testing.T, path string, res *Result) {
	t.Helper()
	checkGolden(t, path, formatReport(res))
}

// goldenPath maps an input fixture path to its sibling golden file by swapping
// the extension for .golden.toml.
func goldenPath(input string) string {
	ext := filepath.Ext(input)
	return strings.TrimSuffix(input, ext) + ".golden.toml"
}

// checkGolden compares got against the golden file at path, or rewrites it when
// -update is set.
//
// It deliberately does not round-trip through config.Load: this package's tests
// cannot import config (see load_test.go), and the round-trip now runs against
// the committed golden files in TestGoldenTOMLLoadBehaviour, which covers every
// fixture instead of the ones that opted in.
func checkGolden(t *testing.T, path, got string) {
	t.Helper()
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with -update to create it): %v", path, err)
	}
	if got != string(want) {
		t.Errorf("output does not match %s (run with -update to refresh)\n--- got ---\n%s\n--- want ---\n%s",
			path, got, want)
	}
}

// ofeliaGoldenCases pairs an Ofelia source with the notes it must produce: an
// INI config (a container exec, a docker run, a local job, a Swarm job RunWisp
// can't run, and a schedule that doesn't parse) and a compose file whose labels
// define the jobs (a service without ofelia.enabled is left out, with a note).
var ofeliaGoldenCases = []struct {
	name        string
	file        string
	expectNotes []NoteKind
}{
	{name: "ini", file: "testdata/ofelia/config.ini", expectNotes: []NoteKind{
		NoteSectionDaemon,      // [global]
		NoteKeysUnsupported,    // tty = true
		NoteSectionUnsupported, // job-service-run
	}},
	{name: "broken", file: "testdata/ofelia/broken.ini", expectNotes: []NoteKind{
		NoteCronUnparseable, // "every now and then"
		NoteNoCommand,       // the second job has no command
	}},
	{name: "compose", file: "testdata/ofelia/compose.yml", expectNotes: []NoteKind{
		NoteSectionDaemon,       // ofelia.slack-webhook
		NoteSectionUnrecognized, // service "disabled"
		NoteKeysUnsupported,     // report's user
	}},
}

func TestOfeliaGolden(t *testing.T) {
	for _, tc := range ofeliaGoldenCases {
		t.Run(tc.name, func(t *testing.T) {
			// A compose file is imported by absolute path; read it from a temp dir
			// and write that dir as /srv/shop so the golden is the same everywhere.
			file, dir := tc.file, ""
			if filepath.Ext(file) == ".yml" {
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				dir = t.TempDir()
				file = filepath.Join(dir, "compose.yml")
				if err := os.WriteFile(file, body, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			res, err := ParseOfeliaFiles([]string{file}, OfeliaOptions{})
			if err != nil {
				t.Fatalf("ParseOfeliaFiles: %v", err)
			}
			assertReportAccountsForTOML(t, res)
			toml := res.TOML()
			if dir != "" {
				toml = strings.ReplaceAll(toml, dir, "/srv/shop")
			}
			checkGolden(t, goldenPath(tc.file), toml)
			checkReportGolden(t, reportGoldenPath(tc.file), res)
			assertNotes(t, res, tc.expectNotes)
		})
	}
}

// pm2GoldenCases cover both shapes: a real `pm2 save` dump and `pm2 jlist` (one
// entry per instance, the whole shell in env) and ecosystem files.
var pm2GoldenCases = []struct {
	name        string
	file        string
	expectNotes []NoteKind
}{
	{name: "dump", file: "testdata/pm2/dump.pm2", expectNotes: []NoteKind{
		NotePM2Instances, NotePM2Ready, NotePM2ShellEnv, NoteOwnerUnknown,
		NoteKeysUnsupported, // watch, max_memory_restart, cron_restart, env_staging
		NoteLogsDropped,     // web's log_date_format
		NoteRunOnce,
	}},
	{name: "jlist", file: "testdata/pm2/jlist.json", expectNotes: []NoteKind{
		NotePM2Instances, NotePM2Ready, NotePM2ShellEnv, NoteOwnerUnknown, NoteKeysUnsupported,
		NoteSectionDaemon, // pm2-logrotate
	}},
	{name: "ecosystem", file: "testdata/pm2/ecosystem.json", expectNotes: []NoteKind{
		NotePM2Instances, NotePM2Ready, NoteOwnerUnknown, NoteKeysUnsupported, NoteLogsDropped,
		NoteRunOnce,
		NoteSectionDaemon, // deploy
	}},
	{name: "yaml", file: "testdata/pm2/workers.yaml", expectNotes: []NoteKind{
		NoteSignalScope, NoteKeysUnsupported, NoteKeyUnreadable, NoteOwnerUnknown,
	}},
}

func TestPM2Golden(t *testing.T) {
	for _, tc := range pm2GoldenCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := ParsePM2Files([]string{tc.file}, PM2Options{})
			if err != nil {
				t.Fatalf("ParsePM2Files: %v", err)
			}
			assertReportAccountsForTOML(t, res)
			checkGolden(t, goldenPath(tc.file), res.TOML())
			checkReportGolden(t, reportGoldenPath(tc.file), res)
			assertNotes(t, res, tc.expectNotes)
		})
	}
}
