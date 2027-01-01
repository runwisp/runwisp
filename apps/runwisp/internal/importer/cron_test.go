// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pelletier/go-toml/v2"

	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func parseCron(t *testing.T, in string, opts CronOptions) *Result {
	t.Helper()
	res, err := ParseCrontab(strings.NewReader(in), opts)
	if err != nil {
		t.Fatalf("ParseCrontab: %v", err)
	}
	return res
}

func mustContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Errorf("expected output to contain %q\n--- output ---\n%s", needle, haystack)
	}
}

func mustNotContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Errorf("expected output NOT to contain %q\n--- output ---\n%s", needle, haystack)
	}
}

// allNotes flattens the report — the file-level notes plus every row's own —
// for assertions that care that something was explained, not where it was said.
func allNotes(r *Result) []Note {
	notes := append([]Note(nil), r.Notes()...)
	for _, it := range r.Items() {
		notes = append(notes, it.Notes...)
	}
	return notes
}

// hasBlockingNote reports whether anything in the report says, in words
// containing substr, that a human is needed.
func hasBlockingNote(r *Result, substr string) bool {
	for _, n := range allNotes(r) {
		if n.Blocking() && strings.Contains(n.Message, substr) {
			return true
		}
	}
	return false
}

// hasNoteKind asserts on a note's identity rather than its prose, so rewording
// a message isn't a test edit.
func hasNoteKind(r *Result, kind NoteKind) bool {
	for _, n := range allNotes(r) {
		if n.Kind == kind {
			return true
		}
	}
	return false
}

// findNote returns the one note of a kind, for the cases where the note's prose
// is the deliverable — a paste-able config block, say — and not just a marker.
func findNote(t *testing.T, r *Result, kind NoteKind) Note {
	t.Helper()
	for _, n := range allNotes(r) {
		if n.Kind == kind {
			return n
		}
	}
	t.Fatalf("no note of kind %q in the report: %+v", kind.slug(), allNotes(r))
	return Note{}
}

// TestCronOwnerUnknownNote: a piped crontab doesn't say whose it is, so its
// jobs run as the daemon. The report says so once, unless the lines carry their
// own user column.
func TestCronOwnerUnknownNote(t *testing.T) {
	res := parseCron(t, "30 2 * * * /usr/local/bin/backup.sh\n", CronOptions{OwnerUnknown: true})
	if !hasNoteKind(res, NoteOwnerUnknown) {
		t.Errorf("a piped per-user crontab should note its owner is unknown: %+v", allNotes(res))
	}
	res = parseCron(t, "30 2 * * * root /usr/local/bin/backup.sh\n", CronOptions{OwnerUnknown: true, System: true})
	if hasNoteKind(res, NoteOwnerUnknown) {
		t.Errorf("a system crontab names its users: %+v", allNotes(res))
	}
	res = parseCron(t, "30 2 * * * /usr/local/bin/backup.sh\n", CronOptions{})
	if hasNoteKind(res, NoteOwnerUnknown) {
		t.Errorf("a file with a known source gets no owner note: %+v", allNotes(res))
	}
}

// TestCronProgramNotOnJobPath: in php:* images php lives in /usr/local/bin,
// which cron's PATH (/usr/bin:/bin) leaves out, so the imported job fails every
// run with exit 127 and the usual >/dev/null 2>&1 hides why. The import says so.
func TestCronProgramNotOnJobPath(t *testing.T) {
	bins := map[string][]string{"/usr/local/bin": {"php"}, "/usr/bin": {"curl"}, "/opt/app/bin": {"tool"}}
	lookPath := func(name, pathList string) string {
		for _, dir := range filepath.SplitList(pathList) {
			if slices.Contains(bins[dir], name) {
				return dir + "/" + name
			}
		}
		return ""
	}
	opts := CronOptions{LookPath: lookPath, DaemonPATH: "/usr/local/bin:/usr/bin:/bin"}

	res := parseCron(t, "* * * * * cd /srv/app && php artisan schedule:run >/dev/null 2>&1\n", opts)
	n := findNote(t, res, NoteProgramNotOnPath)
	mustContain(t, n.Message, "/usr/local/bin")
	mustContain(t, res.TOML(), "# php is in /usr/local/bin")

	for name, crontab := range map[string]string{
		"on the job's PATH":       "* * * * * curl -s https://example.com\n",
		"PATH set in the crontab": "PATH=/usr/local/bin:/usr/bin:/bin\n* * * * * php artisan schedule:run\n",
		"an absolute path":        "* * * * * /usr/local/bin/php artisan schedule:run\n",
		"on neither PATH":         "* * * * * tool --run\n",
	} {
		if res := parseCron(t, crontab, opts); hasNoteKind(res, NoteProgramNotOnPath) {
			t.Errorf("%s: unexpected note %+v", name, allNotes(res))
		}
	}
	if res := parseCron(t, "* * * * * php artisan schedule:run\n", CronOptions{}); hasNoteKind(res, NoteProgramNotOnPath) {
		t.Error("without LookPath there is nothing to check")
	}
}

func TestCronBasicFiveField(t *testing.T) {
	res := parseCron(t, "30 2 * * * /usr/local/bin/backup.sh --full\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, "[tasks.backup]")
	mustContain(t, out, `cron = "30 2 * * *"`)
	mustContain(t, out, `run = "/usr/local/bin/backup.sh --full"`)

	if tally := res.Tally(); tally.Tasks != 1 || tally.Services != 0 {
		t.Fatalf("counts: got %+v, want 1 task / 0 services", tally)
	}
	items := res.Items()
	if len(items) != 1 || items[0].Name != "backup" || items[0].Schedule != "30 2 * * *" {
		t.Fatalf("unexpected items: %+v", items)
	}
}

func TestCronReboot(t *testing.T) {
	res := parseCron(t, "@reboot /opt/app/warmup\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, "[tasks.warmup]")
	mustContain(t, out, `run_on_start = "boot"`)
	mustNotContain(t, out, "cron =")
	if res.Items()[0].Schedule != "@reboot" {
		t.Fatalf("schedule: got %q", res.Items()[0].Schedule)
	}
}

// An @reboot script that execs a server became a task that sat "running"
// forever and raced the real service for its port. The import says it belongs
// in [services.*], both in the report and above the table.
func TestCronRebootSuggestsAService(t *testing.T) {
	res := parseCron(t, "@reboot /srv/shop/start-shop.sh\n", CronOptions{})
	n := findNote(t, res, NoteRebootLongRunning)
	mustContain(t, n.Message, "[services.<name>]")
	if n.Blocking() {
		t.Error("most @reboot jobs are one-shots; the note is advice")
	}
	mustContain(t, res.TOML(), "# If this command never exits")
}

// TestCronBareDescriptorNoCommandIsUnparseable: a per-user crontab line that is
// just a descriptor with no trailing command (`@daily` with nothing after it) is
// not a job crond would ever run — it must become an unparseable-line note, not
// a task with an empty `run`. A valid job elsewhere in the file must still
// import.
func TestCronBareDescriptorNoCommandIsUnparseable(t *testing.T) {
	res := parseCron(t, "@daily\n0 3 * * * /bin/good\n", CronOptions{})
	out := res.TOML()
	mustNotContain(t, out, `run = ""`)
	mustContain(t, out, "[tasks.good]")
	mustContain(t, out, `run = "/bin/good"`)

	items := res.Items()
	if len(items) != 2 {
		t.Fatalf("expected two report rows, got %+v", items)
	}
	if got := items[0].Status(); got != StatusBlocked {
		t.Errorf("status of the bare descriptor = %v, want blocked", got)
	}
	if got := items[0].Source; got != "@daily" {
		t.Errorf("Source = %q, want the line verbatim", got)
	}
	findNote(t, res, NoteLineUnparseable)
}

func TestCronDescriptors(t *testing.T) {
	res := parseCron(t, "@daily /bin/rotate\n@midnight /bin/nightly\n@annually /bin/yearly\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, `cron = "@daily"`)
	mustContain(t, out, `cron = "@daily"`)  // @midnight normalized
	mustContain(t, out, `cron = "@yearly"`) // @annually normalized
}

func TestCronMailto(t *testing.T) {
	res := parseCron(t, "MAILTO=ops@example.com\n0 * * * * /bin/hourly\n", CronOptions{})
	if !hasBlockingNote(res, "MAILTO") {
		t.Fatalf("expected MAILTO note, got %+v", allNotes(res))
	}
	mustNotContain(t, res.TOML(), "MAILTO")
}

func TestCronShellAndEnv(t *testing.T) {
	in := "SHELL=/bin/bash\nPATH=/usr/local/bin:/usr/bin\nHOME=/home/deploy\n0 1 * * * /bin/job\n"
	res := parseCron(t, in, CronOptions{})
	out := res.TOML()
	// SHELL / env fold onto the task, not daemon-wide singletons, so the output
	// is safe to live in an included staging file.
	mustNotContain(t, out, "[defaults]")
	mustContain(t, out, "[tasks.job]")
	mustContain(t, out, `shell = "/bin/bash"`)
	mustContain(t, out, "[tasks.job.env]")
	mustContain(t, out, `PATH = "/usr/local/bin:/usr/bin"`)
	mustContain(t, out, `HOME = "/home/deploy"`)
}

func TestCronRelativeShellNoted(t *testing.T) {
	res := parseCron(t, "SHELL=bash\n0 1 * * * /bin/job\n", CronOptions{})
	if !hasBlockingNote(res, "absolute path") {
		t.Fatalf("expected relative-shell note, got %+v", allNotes(res))
	}
	mustNotContain(t, res.TOML(), "shell =")
}

func TestCronTimezone(t *testing.T) {
	res := parseCron(t, "CRON_TZ=Europe/Bratislava\n0 4 * * * /bin/job\n", CronOptions{})
	out := res.TOML()
	// CRON_TZ folds onto each task's timezone, not the [daemon] singleton.
	mustNotContain(t, out, "[daemon]")
	mustContain(t, out, "[tasks.job]")
	mustContain(t, out, `timezone = "Europe/Bratislava"`)
	// cronie and Debian both still export it to the job.
	mustContain(t, out, `CRON_TZ = "Europe/Bratislava"`)
}

// TestCronTZIsJobEnvNotSchedule is the bug: a crontab TZ= was read as the
// schedule zone and dropped from the job's environment. No cron schedules by TZ
// (Debian's crontab(5): it "will affect only the commands executed"; cronie
// schedules by CRON_TZ alone), so the job fired at a different time and saw a
// different TZ than it did under crond.
func TestCronTZIsJobEnvNotSchedule(t *testing.T) {
	out := parseCron(t, "TZ=America/New_York\n0 4 * * * /bin/job\n", CronOptions{}).TOML()
	mustNotContain(t, out, "timezone =")
	mustContain(t, out, `TZ = "America/New_York"`)
}

func TestCronExistingSkipsSameCommand(t *testing.T) {
	// A job whose derived name AND command already exist in the live config
	// (typically promoted into the root TOML) is skipped on re-import, with an
	// info note so the skip is never silent.
	opts := CronOptions{Existing: Owned{"backup": {Kind: model.KindTask, Run: "/usr/bin/backup.sh --full"}}}
	res := parseCron(t, "30 2 * * * /usr/bin/backup.sh --full\n", opts)
	if tasks := res.Tally().Tasks; tasks != 0 {
		t.Fatalf("expected the matching job to be skipped, got %d tasks", tasks)
	}
	mustNotContain(t, res.TOML(), "[tasks.backup]")
	if !hasNoteKind(res, NoteAlreadyDefined) {
		t.Fatalf("expected a skip note, got %+v", allNotes(res))
	}
	// The skip still gets a row: a job that vanishes from the report is a job
	// that was silently dropped, which is the whole point of the report.
	items := res.Items()
	if len(items) != 1 || items[0].Status() != StatusSkipped || items[0].Source != "backup" {
		t.Fatalf("expected one skipped row named backup, got %+v", items)
	}
}

func TestCronExistingRenamesDifferentCommand(t *testing.T) {
	// Same derived name but a DIFFERENT command is a genuine clash: the job is
	// preserved under name-2 rather than colliding with the existing task.
	opts := CronOptions{Existing: Owned{"backup": {Kind: model.KindTask, Run: "/opt/something-else"}}}
	res := parseCron(t, "30 2 * * * /usr/bin/backup.sh --full\n", opts)
	out := res.TOML()
	mustNotContain(t, out, "[tasks.backup]")
	mustContain(t, out, "[tasks.backup-2]")
	mustContain(t, out, `run = "/usr/bin/backup.sh --full"`)
	if !hasNoteKind(res, NoteRenamedOwned) {
		t.Fatalf("expected a rename note, got %+v", allNotes(res))
	}
	// Renamed is not the same as imported-as-written, so the row can't read clean.
	if got := res.Items()[0].Status(); got != StatusChanged {
		t.Fatalf("a renamed job is a difference, got %v", got)
	}
}

func TestCronExistingCronSourcedJobMatchesOnlyItsOwnLine(t *testing.T) {
	// A task the live config reads from a crontab is one exact line. The same
	// command on another schedule or for another user is a different crond job,
	// and used to be skipped as "already defined", dropping it from the import.
	cronSourced := OwnedFrom([]model.Task{{
		Name: "backup", Kind: model.KindTask, Run: "/usr/bin/backup.sh",
		Cron: "0 3 * * *", RunUser: "root", Source: model.SourceCron,
	}})
	for _, line := range []string{
		"30 2 * * * root /usr/bin/backup.sh\n",
		"0 3 * * * deploy /usr/bin/backup.sh\n",
	} {
		res := parseCron(t, line, CronOptions{System: true, Existing: cronSourced})
		mustContain(t, res.TOML(), "[tasks.backup-2]")
	}

	res := parseCron(t, "0 3 * * * root /usr/bin/backup.sh\n", CronOptions{System: true, Existing: cronSourced})
	if !hasNoteKind(res, NoteAlreadyDefined) {
		t.Fatalf("the very line include_cron already runs must be skipped, got %+v", allNotes(res))
	}
}

func TestCronExistingServiceForcesRename(t *testing.T) {
	// A clash against a service always renames, never skips — a service and a
	// task are different things even at the same name with the same command.
	opts := CronOptions{Existing: Owned{"worker": {Kind: model.KindService, Run: "/usr/bin/worker"}}}
	res := parseCron(t, "* * * * * /usr/bin/worker\n", opts)
	out := res.TOML()
	mustNotContain(t, out, "[tasks.worker]")
	mustContain(t, out, "[tasks.worker-2]")
}

func TestCronExistingCommandlessEntryForcesRename(t *testing.T) {
	// A compose-backed task has no comparable one-shot command. Two entries that
	// merely both lack a command are not the same job, so this renames.
	opts := CronOptions{Existing: Owned{"worker": {Kind: model.KindTask, Run: ""}}}
	res := parseCron(t, "* * * * * \n", opts)
	mustNotContain(t, res.TOML(), "[tasks.worker]")
}

func TestCronNameDedupe(t *testing.T) {
	in := "0 1 * * * /bin/job\n0 2 * * * /bin/job\n0 3 * * * /bin/job\n"
	res := parseCron(t, in, CronOptions{})
	out := res.TOML()
	mustContain(t, out, "[tasks.job]")
	mustContain(t, out, "[tasks.job-2]")
	mustContain(t, out, "[tasks.job-3]")
	// An in-import collision renamed two of the three jobs, and a rename is a
	// difference the operator has to know about — it used to happen in silence.
	var got []ItemStatus
	for _, it := range res.Items() {
		got = append(got, it.Status())
	}
	want := []ItemStatus{StatusClean, StatusChanged, StatusChanged}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("statuses: got %v, want %v", got, want)
	}
	if !hasNoteKind(res, NoteRenamedCollision) {
		t.Fatalf("expected an in-import collision note, got %+v", allNotes(res))
	}
}

// TestCronImportsCronsEnvironment: a job that worked under crond was written
// against crond's near-empty environment. Importing it without saying so hands
// it the daemon's instead, which is how a `✓ clean` import starts behaving
// differently the first time the daemon is launched from a different shell.
func TestCronImportsCronsEnvironment(t *testing.T) {
	res := parseCron(t, "0 4 * * * /bin/rollup\n", CronOptions{})
	mustContain(t, res.TOML(), `env_base = "clean"`)
	// It is fidelity, not a compromise, so it must not make the row read as a
	// difference the operator has to review.
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Fatalf("status = %v, want clean", got)
	}
}

// TestCronPathLayersOverTheCleanBase is the pair to it: a crontab's own PATH is
// imported as task env, which the executor layers over the clean base. If the
// importer ever stopped emitting one, jobs would silently drop to /usr/bin:/bin.
func TestCronPathLayersOverTheCleanBase(t *testing.T) {
	res := parseCron(t, "PATH=/opt/bin:/usr/bin\n0 4 * * * /bin/rollup\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, `env_base = "clean"`)
	mustContain(t, out, `PATH = "/opt/bin:/usr/bin"`)
}

// TestCronRunsInTheHomeDirectory: crond runs a job in the invoking user's home,
// RunWisp defaults to the daemon's working directory. A per-user crontab emits
// no `user`, so the task runs as the daemon's account and `~` is that same
// account's home — the rule holds without knowing who either of them is.
func TestCronRunsInTheHomeDirectory(t *testing.T) {
	res := parseCron(t, "0 4 * * * ./maintenance.sh\n", CronOptions{})
	mustContain(t, res.TOML(), `working_dir = "~"`)
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Fatalf("status = %v, want clean", got)
	}
}

// TestCronHomeLineSetsTheWorkingDir: crond starts a job in the HOME it hands it,
// so a crontab's own HOME= moves the job's working directory, not just its env.
// The line only reaches the jobs below it, and a relative HOME changes nothing.
func TestCronHomeLineSetsTheWorkingDir(t *testing.T) {
	in := "0 1 * * * /bin/before\nHOME=/srv/app\n0 2 * * * ./after.sh\nHOME=rel\n0 3 * * * ./rel.sh\n"
	res := parseCron(t, in, CronOptions{})
	out := res.TOML()
	before, rest, _ := strings.Cut(out, "[tasks.after]")
	after, rel, _ := strings.Cut(rest, "[tasks.rel]")
	mustContain(t, before, `working_dir = "~"`)
	mustContain(t, after, `working_dir = "/srv/app"`)
	mustContain(t, rel, `working_dir = "~"`)
}

// TestCronSystemWorkingDirIsTheUsersHome is the half that used to be left out.
// A system crontab's job runs as its user column, and crond runs it in that
// user's home — so `~` is the right answer for both crontab formats. It only
// became expressible once the executor resolved `~` from the credential it looks
// up per run, instead of the config loader resolving it once against the daemon's
// own home.
func TestCronSystemWorkingDirIsTheUsersHome(t *testing.T) {
	res := parseCron(t, "0 5 * * * deploy ./cleanup.sh\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `user = "deploy"`)
	mustContain(t, out, `working_dir = "~"`)
	// Reproducing crond exactly is fidelity, not a compromise, so it must not
	// make the row read as a difference the operator has to review.
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Fatalf("status = %v, want clean", got)
	}
}

// TestCronMailtoHandsOverTheNotifier: "wire a notifier instead" reads as
// complete advice and isn't — a notifier needs a type, an id, a from, and a
// route, and the operator finds that out only after their cron mail has been
// off for a week. The note carries the block to paste.
func TestCronMailtoHandsOverTheNotifier(t *testing.T) {
	res := parseCron(t, "MAILTO=ops@example.com\n0 4 * * * /bin/rollup\n", CronOptions{})
	note := findNote(t, res, NoteMailto)

	for _, want := range []string{
		`type = "sendmail"`,          // the type that reuses the MTA cron already used
		`to   = ["ops@example.com"]`, // their address, not a placeholder
		"notify",                     // the half that actually routes it
	} {
		if !strings.Contains(note.Message, want) {
			t.Errorf("MAILTO note is missing %q:\n%s", want, note.Message)
		}
	}
	// cron mailed any output; RunWisp mails an event. Handing over a config
	// without saying that is how the difference gets discovered in production.
	if !strings.Contains(note.Message, "failures") {
		t.Errorf("MAILTO note doesn't name the behaviour difference:\n%s", note.Message)
	}
}

// TestCronEmptyMailtoIsNotAGapToFill: MAILTO= means "mail nobody", which is what
// RunWisp does anyway, so there is nothing to say about it.
func TestCronEmptyMailtoIsNotAGapToFill(t *testing.T) {
	for _, in := range []string{"MAILTO=\"\"\n0 4 * * * /bin/rollup\n", "MAILTO=\n0 4 * * * /bin/rollup\n"} {
		if res := parseCron(t, in, CronOptions{}); hasNoteKind(res, NoteMailto) {
			t.Errorf("an empty MAILTO got a note: %+v", allNotes(res))
		}
	}
}

// TestCronMails pins when a job runs under a MAILTO. The takeover plan reads it
// to say that mail stops, so a false "no" would silence it again.
func TestCronMails(t *testing.T) {
	for _, tc := range []struct {
		name, crontab string
		want          bool
	}{
		{"explicit MAILTO", "MAILTO=ops@example.com\n0 4 * * * /bin/rollup\n", true},
		{"no MAILTO", "0 4 * * * /bin/rollup\n", false},
		{"empty MAILTO mails nobody", "MAILTO=\"\"\n0 4 * * * /bin/rollup\n", false},
		{"bare MAILTO= mails nobody", "MAILTO=\n0 4 * * * /bin/rollup\n", false},
		{"a job before MAILTO= still mails", "MAILTO=ops@example.com\n0 4 * * * /bin/a\nMAILTO=\n0 5 * * * /bin/b\n", true},
		{"MAILTO= after the last job", "0 4 * * * /bin/a\nMAILTO=ops@example.com\n", false},
		{"MAILTO with no jobs", "MAILTO=ops@example.com\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseCron(t, tc.crontab, CronOptions{}).CronMails(); got != tc.want {
				t.Errorf("CronMails() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Bun.cron(path, schedule, title) writes its jobs under a "# bun-cron: <title>" marker.
func TestCronBunCronTitleNamesTheTask(t *testing.T) {
	res := parseCron(t, "# bun-cron: weekly-report\n"+
		"30 2 * * 1 '/usr/local/bin/bun' run --cron-title=weekly-report --cron-period='30 2 * * 1' '/srv/app/worker.ts'\n",
		CronOptions{})
	out := res.TOML()
	mustContain(t, out, "[tasks.weekly-report]")
	mustNotContain(t, out, "description")
}

func TestCronCommentBecomesDescription(t *testing.T) {
	in := "# Rotate the nginx logs\n0 0 * * * /usr/sbin/logrotate\n"
	res := parseCron(t, in, CronOptions{})
	mustContain(t, res.TOML(), `description = "Rotate the nginx logs"`)
}

func TestCronInvalidExpression(t *testing.T) {
	res := parseCron(t, "99 99 * * * /bin/bad\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, "TODO:")
	if !hasBlockingNote(res, "didn't parse") {
		t.Fatalf("expected parse-failure note, got %+v", allNotes(res))
	}
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Fatalf("expected the row blocked, got %v", got)
	}
}

// TestCronBadTimezoneBlocksTheJob is the timezone-blind-validation bug: the cron
// expression was validated with an empty timezone even when the crontab set
// CRON_TZ, so a zone RunWisp can't load imported as a clean ✓ and then failed
// config.Load. The report must not call a job clean when it cannot run.
func TestCronBadTimezoneBlocksTheJob(t *testing.T) {
	res := parseCron(t, "CRON_TZ=Mars/Olympus\n0 4 * * * /bin/rollup\n", CronOptions{})
	out := res.TOML()
	// The TODO goes on the timezone line, not the cron line: the expression is
	// fine, the zone isn't, and two problems deserve two fixes.
	mustContain(t, out, `timezone = "Mars/Olympus"  # TODO`)
	mustContain(t, out, `cron = "0 4 * * *"`)
	mustNotContain(t, out, `cron = "0 4 * * *"  # TODO`)
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Fatalf("status = %v, want blocked", got)
	}
	if !hasNoteKind(res, NoteTimezoneInvalid) {
		t.Fatalf("expected a timezone note, got %+v", allNotes(res))
	}
}

// TestCronBadTimezoneBlocksARebootJob is the half a one-line fix would miss.
// @reboot consults no cron grammar, so validating the expression with the
// timezone attached would never look at the zone — but the job still runs under
// it.
func TestCronBadTimezoneBlocksARebootJob(t *testing.T) {
	res := parseCron(t, "CRON_TZ=Mars/Olympus\n@reboot /bin/warmup\n", CronOptions{})
	mustContain(t, res.TOML(), `timezone = "Mars/Olympus"  # TODO`)
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Fatalf("status = %v, want blocked", got)
	}
}

// TestCronGoodTimezoneStaysClean is the other side of the same fix: a valid zone
// must not start reading as a problem.
func TestCronGoodTimezoneStaysClean(t *testing.T) {
	res := parseCron(t, "CRON_TZ=Europe/Bratislava\n0 4 * * * /bin/rollup\n", CronOptions{})
	mustNotContain(t, res.TOML(), "TODO")
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Fatalf("status = %v, want clean", got)
	}
}

func TestCronSystemUserColumn(t *testing.T) {
	res := parseCron(t, "0 5 * * * deploy /usr/bin/cleanup\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `cron = "0 5 * * *"`)
	mustContain(t, out, `user = "deploy"`)
	mustContain(t, out, `run = "/usr/bin/cleanup"`)
}

// TestCronStockDebianWeeklyLine is the line the `cron` package's own
// /etc/crontab ships on every Debian and Ubuntu box. Its day-of-week is 7,
// which traditional cron reads as Sunday — and which RunWisp used to refuse,
// dropping the box's cron.weekly housekeeping on every import and every
// include_cron load.
func TestCronStockDebianWeeklyLine(t *testing.T) {
	in := "47 6 * * 7 root test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.weekly )\n"
	res := parseCron(t, in, CronOptions{System: true})

	out := res.TOML()
	mustContain(t, out, `cron = "47 6 * * 7"`)
	mustContain(t, out, `user = "root"`)
	mustNotContain(t, out, "TODO")
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Fatalf("status = %v, want clean: %+v", got, allNotes(res))
	}
	if !res.Items()[0].LiveEligible() {
		t.Fatalf("the stock weekly job must be schedulable live: %+v", allNotes(res))
	}
}

func TestCronSystemUserColumnOnDescriptorLine(t *testing.T) {
	// Vixie cron allows `@reboot root /usr/bin/foo` in /etc/crontab. The user
	// column has to come off the descriptor form too, or it rides into `run`.
	res := parseCron(t, "@reboot root /usr/bin/warmup\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `run_on_start = "boot"`)
	mustContain(t, out, `user = "root"`)
	mustContain(t, out, `run = "/usr/bin/warmup"`)
	mustNotContain(t, out, `run = "root /usr/bin/warmup"`)
}

func TestCronSystemUserColumnOnLongDescriptorLine(t *testing.T) {
	// The other half of the same bug: the user used to be recovered by a second
	// six-field split of the line, so a descriptor job with enough arguments
	// handed a command argument to `user =` instead of dropping it.
	res := parseCron(t, "@reboot deploy /usr/bin/warmup --a --b --c --d\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `user = "deploy"`)
	mustContain(t, out, `run = "/usr/bin/warmup --a --b --c --d"`)
	mustNotContain(t, out, `user = "--b"`)
}

func TestCronDescriptorLinePerUserInventsNoUser(t *testing.T) {
	// Per-user mode has no user column, so the same line keeps every token in
	// run — peeling one off here would invent a user the crontab never named.
	res := parseCron(t, "@reboot root /usr/bin/warmup\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, `run = "root /usr/bin/warmup"`)
	mustNotContain(t, out, `user =`)
}

func TestCronWrapperNameSkip(t *testing.T) {
	res := parseCron(t, "0 1 * * * /usr/bin/nice -n 19 /opt/sync.sh\n", CronOptions{})
	mustContain(t, res.TOML(), "[tasks.sync]")
}

func TestCronSkipsBlankAndComments(t *testing.T) {
	res := parseCron(t, "\n# a header comment\n\n0 1 * * * /bin/job\n", CronOptions{})
	tasks := res.Tally().Tasks
	if tasks != 1 {
		t.Fatalf("expected 1 task, got %d", tasks)
	}
	// The detached comment (blank line between it and the job) is not a description.
	mustNotContain(t, res.TOML(), "a header comment")
}

func TestCronDetectHeaderLegendSwitchesToSystem(t *testing.T) {
	// The classic /etc/crontab legend turns on system parsing, so the user
	// column is split out rather than folded into the command.
	in := "# m h dom mon dow user  command\n0 5 * * * deploy /usr/bin/cleanup\n"
	res := parseCron(t, in, CronOptions{Detect: true})
	out := res.TOML()
	mustContain(t, out, `user = "deploy"`)
	mustContain(t, out, `run = "/usr/bin/cleanup"`)
	mustNotContain(t, out, `run = "deploy /usr/bin/cleanup"`)
	// The legend line is not kept as a description.
	mustNotContain(t, out, "dom mon dow")
}

// TestCronStockDebianNamesAndLegend covers the default, un-edited cron content
// every Debian/Ubuntu box ships. The old deriver named these after the first
// slash-bearing token — a redirect target, a `cd /`, or a `test -e` argument —
// yielding `job`, `null`, `system`; and Debian's real `* * * * * user-name …`
// legend, which the field-word matcher missed, rode onto the first job as its
// description. Every job here must be named after its actual program instead.
func TestCronStockDebianNamesAndLegend(t *testing.T) {
	const in = "# .---------------- minute (0 - 59)\n" +
		"# |  |  |  |  |\n" +
		"# *  *  *  *  * user-name command to be executed\n" +
		"17 *	* * *	root    cd / && run-parts --report /etc/cron.hourly\n" +
		"30 3 * * 0 root test -e /run/systemd/system || SERVICE_MODE=1 /sbin/e2scrub_all -A -r\n" +
		"5-55/10 * * * * root command -v debian-sa1 > /dev/null && debian-sa1 1 1\n" +
		"25 6	* * *	root	test -x /usr/sbin/anacron || { cd / && run-parts --report /etc/cron.daily; }\n" +
		"30 7-23 * * *   root	if [ -x /etc/init.d/anacron ] && ! [ -d /run/systemd/system ]; then exec /usr/sbin/invoke-rc.d anacron start >/dev/null; fi\n"
	res := parseCron(t, in, CronOptions{System: true})
	out := res.TOML()

	// run-parts is named after the directory it runs.
	mustContain(t, out, "[tasks.cron-hourly]")
	mustContain(t, out, "[tasks.cron-daily]")
	// `if`/`!`/`then` are keywords, and invoke-rc.d is named after the service.
	mustContain(t, out, "[tasks.anacron]")
	mustNotContain(t, out, "[tasks.if]")
	mustContain(t, out, "[tasks.e2scrub_all]")
	mustContain(t, out, "[tasks.debian-sa1]")
	// None of the garbage identities the old heuristic produced.
	mustNotContain(t, out, "[tasks.job]")
	mustNotContain(t, out, "[tasks.null]")
	mustNotContain(t, out, "[tasks.system]")
	mustNotContain(t, out, "[tasks.run-parts")
	// The column legend never becomes a job's description.
	mustNotContain(t, out, "user-name command to be executed")
}

// TestCronSpoolHeaderIsNotADescription: a crontab installed with `crontab -` on
// Debian opens with cron's own header, directly above the first job.
func TestCronSpoolHeaderIsNotADescription(t *testing.T) {
	const in = "# DO NOT EDIT THIS FILE - edit the master and reinstall.\n" +
		"# (- installed on Fri Oct 16 10:00:00 2026)\n" +
		"# (Cron version -- $Id: crontab.c,v 2.13 1994/01/17 03:20:37 vixie Exp $)\n" +
		"0 5 * * * /usr/bin/cleanup\n" +
		"# (rotate logs)\n" +
		"0 6 * * * /usr/bin/rotate\n"
	out := parseCron(t, in, CronOptions{Detect: true}).TOML()
	mustNotContain(t, out, "Cron version")
	mustNotContain(t, out, "DO NOT EDIT")
	mustNotContain(t, out, "installed on")
	// An ordinary parenthesized comment still describes its job.
	mustContain(t, out, `description = "(rotate logs)"`)
}

func TestCronDetectAmbiguousUserColumnWarns(t *testing.T) {
	// No header legend, but the sixth token looks like a username. We must not
	// silently fold it into run; instead flag it (inline banner + note).
	res := parseCron(t, "0 5 * * * deploy /usr/bin/cleanup\n", detectOpts("deploy"))
	out := res.TOML()
	mustContain(t, out, "TODO")
	mustContain(t, out, "--system")
	// Per-user parsing is unchanged: the token stays in run, nothing invented.
	mustContain(t, out, `run = "deploy /usr/bin/cleanup"`)
	mustNotContain(t, out, `user =`)
	if !hasBlockingNote(res, "system crontab") {
		t.Fatalf("expected system-crontab note, got %+v", allNotes(res))
	}
}

// detectOpts sniffs per-user lines against a fake host whose only account is the
// given one and whose PATH holds common programs, so no test reads the real
// /etc/passwd or PATH.
func detectOpts(account string) CronOptions {
	progs := map[string]bool{"find": true, "date": true, "rsync": true, "tar": true, "certbot": true}
	return CronOptions{
		Detect:     true,
		UserExists: func(n string) bool { return n == account || progs[n] },
		OnPath:     func(n string) bool { return progs[n] },
	}
}

// TestCronDetectDoesNotWarnOnProgramCommands: the sixth token of an ordinary
// per-user job is often a program, and programs are valid login names by shape
// (and sometimes real accounts). None of these is a user column.
func TestCronDetectDoesNotWarnOnProgramCommands(t *testing.T) {
	for _, in := range []string{
		"0 5 * * * find /tmp -mtime +7 -delete\n",
		"0 5 * * * date >> /tmp/d\n",
		"0 5 * * * rsync -a /a /b\n",
		"0 5 * * * tar czf /b.tgz /a\n",
		"0 5 * * * certbot renew\n",
		"0 5 * * * pg_dump db\n", // not an account here at all
	} {
		res := parseCron(t, in, detectOpts("deploy"))
		mustNotContain(t, res.TOML(), "TODO")
		if hasBlockingNote(res, "system crontab") {
			t.Errorf("%q: did not expect a system-crontab note, got %+v", in, allNotes(res))
		}
	}
}

// TestCronCommentedOutJobIsNotADescription: a disabled job above a live one
// (and promote's own marker) used to ride onto the live job as its description.
func TestCronCommentedOutJobIsNotADescription(t *testing.T) {
	const in = "# nightly backup\n" +
		"# runwisp: this job was promoted to /etc/runwisp/runwisp.toml\n" +
		"#15 3 * * * /srv/app/backup.sh >> /var/log/app/backup.log 2>&1\n" +
		"*/5 * * * * curl -fsS http://127.0.0.1:8080/health\n" +
		"#@daily /srv/app/old.sh\n" +
		"0 6 * * * /usr/bin/rotate\n" +
		"# 5 minutes after boot\n" +
		"0 7 * * * /usr/bin/prose\n"
	out := parseCron(t, in, CronOptions{}).TOML()
	mustNotContain(t, out, "backup.sh")
	mustNotContain(t, out, "runwisp:")
	mustNotContain(t, out, "old.sh\"")
	mustNotContain(t, out, "nightly backup")
	// Prose that merely starts with a number still describes its job.
	mustContain(t, out, `description = "5 minutes after boot"`)
	if strings.Count(out, "description =") != 1 {
		t.Errorf("expected exactly one description, got:\n%s", out)
	}
}

func TestCronDetectDoesNotWarnOnInterpreterCommand(t *testing.T) {
	// `python /app/x.py` is an ordinary per-user job — the sixth token is an
	// interpreter, not a username, so detection must stay quiet.
	res := parseCron(t, "0 5 * * * python /app/x.py\n", CronOptions{Detect: true})
	out := res.TOML()
	mustNotContain(t, out, "TODO")
	mustNotContain(t, out, "--system")
	if hasBlockingNote(res, "system crontab") {
		t.Fatalf("did not expect a system-crontab note, got %+v", allNotes(res))
	}
}

func TestCronForcedPerUserSilencesDetection(t *testing.T) {
	// System=false with detection off (the --system=false path) must parse
	// per-user and never warn, even on a username-shaped token.
	res := parseCron(t, "0 5 * * * deploy /usr/bin/cleanup\n", CronOptions{System: false, Detect: false})
	out := res.TOML()
	mustContain(t, out, `run = "deploy /usr/bin/cleanup"`)
	mustNotContain(t, out, "TODO")
	if hasBlockingNote(res, "system crontab") {
		t.Fatalf("did not expect a note when detection is off, got %+v", allNotes(res))
	}
}

// TestCronEscapesSubstitutionSyntaxEverywhereButRun is the bug: config.Load runs
// ${...} substitution over every string field except `run`, and cron does no
// substitution at all. A `${DB}` in a crontab comment therefore used to import as
// `description = "nightly ${DB} dump"`, which either failed the load outright or
// — with DB set in whatever shell the daemon was launched from — quietly
// substituted a value crond would never have produced.
//
// Every position the importer can put crontab text in is checked, because the
// escaping has to be a property of the formatter and not of the six call sites
// that happened to remember.
func TestCronEscapesSubstitutionSyntaxEverywhereButRun(t *testing.T) {
	in := "SHELL=/bin/${SH}sh\n" +
		"FOO=${BAR}\n" +
		"CRON_TZ=${ZONE}\n" +
		"# nightly ${DB} dump\n" +
		"0 3 * * * /bin/dump --to ${DEST}\n"
	out := parseCron(t, in, CronOptions{}).TOML()

	mustContain(t, out, `description = "nightly $${DB} dump"`)
	mustContain(t, out, `shell = "/bin/$${SH}sh"`)
	mustContain(t, out, `FOO = "$${BAR}"`)
	mustContain(t, out, `timezone = "$${ZONE}"`)

	// `run` is expand:"-", so escaping it would send a literal `$${DEST}` to the
	// shell — the same class of bug pointing the other way.
	mustContain(t, out, `run = "/bin/dump --to ${DEST}"`)
}

// The system crontab's `user` column is the one position no ${} can reach:
// isLikelyUsername only admits [a-z0-9_-], so a column carrying a substitution
// is refused outright — see TestCronSystemLineMissingItsUserColumnIsNotImported.

// TestCronLeavesNoUnescapedSubstitutionOutsideRun is the structural form of the
// two tests above: it does not name the fields, so a field added later is covered
// without anyone extending a list.
func TestCronLeavesNoUnescapedSubstitutionOutsideRun(t *testing.T) {
	in := "SHELL=/bin/${SH}sh\nFOO=${BAR}\nCRON_TZ=${ZONE}\n# ${DB} dump\n0 3 * * * /bin/dump ${DEST}\n"
	for _, line := range strings.Split(parseCron(t, in, CronOptions{}).TOML(), "\n") {
		key, value, ok := strings.Cut(line, " = ")
		if !ok || key == "run" {
			continue
		}
		// An escaped `$${` still contains `${`, so look for a `${` whose preceding
		// byte is not a `$`.
		for i := strings.Index(value, "${"); i >= 0; {
			if i == 0 || value[i-1] != '$' {
				t.Errorf("%s carries an unescaped ${ that config.Load would substitute: %s", key, line)
				break
			}
			next := strings.Index(value[i+2:], "${")
			if next < 0 {
				break
			}
			i += 2 + next
		}
	}
}

// TestCronSystemLineMissingItsUserColumnIsNotImported is the bug: a /etc/cron.d
// line written without its user column split six ways anyway, so `/usr/bin/foo`
// became `user =` and the rest of the line became `run =`. Both halves were
// wrong, model.ParseRunUserSpec accepts any string, config.Load passed, and the
// row read clean — the job then failed once per firing, forever, as
// `unknown user "/usr/bin/foo"`.
func TestCronSystemLineMissingItsUserColumnIsNotImported(t *testing.T) {
	res := parseCron(t, "0 3 * * * /usr/bin/foo --flag\n", CronOptions{System: true})
	out := res.TOML()
	mustNotContain(t, out, "[tasks.")
	mustNotContain(t, out, "user =")

	items := res.Items()
	if len(items) != 1 {
		t.Fatalf("expected the line to still get a row, got %+v", items)
	}
	if got := items[0].Status(); got != StatusBlocked {
		t.Errorf("status = %v, want blocked", got)
	}
	if got := items[0].Source; got != "0 3 * * * /usr/bin/foo --flag" {
		t.Errorf("Source = %q, want the line verbatim", got)
	}
	note := findNote(t, res, NoteUserColumnSuspect)
	mustContain(t, note.Message, "/usr/bin/foo")
}

// TestCronSystemLineWithARealUserColumnStillImports is the other side: the sniff
// must not start rejecting the ordinary case it was added to protect.
func TestCronSystemLineWithARealUserColumnStillImports(t *testing.T) {
	res := parseCron(t, "0 3 * * * postgres /usr/bin/vacuumdb --all\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `user = "postgres"`)
	mustContain(t, out, `run = "/usr/bin/vacuumdb --all"`)
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Errorf("status = %v, want clean", got)
	}
}

// TestCronSystemUserColumnAcceptsUppercase: POSIX login names may contain
// uppercase letters (RHEL/cronie/openSUSE useradd all permit them), so a real
// account like "Deploy" must not be declined as an unlikely username.
func TestCronSystemUserColumnAcceptsUppercase(t *testing.T) {
	res := parseCron(t, "0 3 * * * Deploy /usr/bin/backup.sh --now\n", CronOptions{System: true})
	out := res.TOML()
	mustContain(t, out, `user = "Deploy"`)
	mustContain(t, out, `run = "/usr/bin/backup.sh --now"`)
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Errorf("status = %v, want clean", got)
	}
}

// TestCronSystemUserColumnMustNameARealAccount closes the half of the missing
// user column the shape sniff cannot see: `echo` is a flawless login name by
// shape, so `* * * * * echo "hi"` in /etc/cron.d imported as user `echo` running
// `"hi"` — a job the crontab never described, under an identity that doesn't
// exist. With an account database to ask, the line is declined the way crond
// declines it.
func TestCronSystemUserColumnMustNameARealAccount(t *testing.T) {
	exists := func(name string) bool { return name == "deploy" }
	res := parseCron(t, "* * * * * echo \"hi\"\n", CronOptions{System: true, UserExists: exists})

	mustNotContain(t, res.TOML(), "[tasks.")
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Errorf("status = %v, want blocked", got)
	}
	note := findNote(t, res, NoteUserColumnSuspect)
	mustContain(t, note.Message, "echo")
	mustContain(t, note.Message, "no account on this machine")
}

// An account database can hold names the shape sniff refuses, such as a
// directory account with a dot. Being an account settles it.
func TestCronSystemUserColumnAccountWithADot(t *testing.T) {
	exists := func(name string) bool { return name == "jane.doe" }
	res := parseCron(t, "0 3 * * * jane.doe /usr/local/bin/backup.sh\n", CronOptions{System: true, UserExists: exists})
	mustContain(t, res.TOML(), `user = "jane.doe"`)
}

// openSUSE's stock /etc/crontab starts its job line with `-`, cronie's "don't
// log this job".
func TestCronLeadingDashIsNotPartOfTheSchedule(t *testing.T) {
	res := parseCron(t, "-*/15 * * * *   root  test -x /usr/lib/cron/run-crons && /usr/lib/cron/run-crons >/dev/null 2>&1\n",
		CronOptions{System: true})
	mustContain(t, res.TOML(), `cron = "*/15 * * * *"`)
	mustContain(t, res.TOML(), `user = "root"`)
	if blocked := res.Tally().Blocked; blocked != 0 {
		t.Errorf("blocked = %d, want 0", blocked)
	}
}

// cronie and Debian 13's cron take a random time from a `~` range. RunWisp has
// to pick one that stays put across reloads and differs between hosts.
func TestCronRandomRangePicksOneStableTime(t *testing.T) {
	const line = "0~59 3 * * * /usr/local/bin/renew\n"
	cronOf := func(seed string) string {
		res := parseCron(t, line, CronOptions{Seed: seed})
		findNote(t, res, NoteRandomTimePicked)
		if !res.Items()[0].LiveEligible() {
			t.Fatalf("job is not live: %+v", res.Items()[0])
		}
		return res.Items()[0].Schedule
	}
	if a, b := cronOf("web-1"), cronOf("web-1"); a != b {
		t.Errorf("the same host picked %q, then %q", a, b)
	}
	seen := map[string]bool{}
	for _, host := range []string{"web-1", "web-2", "web-3", "web-4", "web-5"} {
		seen[cronOf(host)] = true
	}
	if len(seen) < 2 {
		t.Errorf("five hosts all picked %v", seen)
	}
}

func TestPickRandomTimesStaysInRange(t *testing.T) {
	for i := range 500 {
		got := pickRandomTimes("5~7 ~ 1,30~ * 1-5", strconv.Itoa(i))
		if err := cronspec.Validate(got, ""); err != nil {
			t.Fatalf("%q: %v", got, err)
		}
		if minute := strings.Fields(got)[0]; minute < "5" || minute > "7" || len(minute) != 1 {
			t.Fatalf("minute %q is outside 5~7", minute)
		}
	}
	for _, bad := range []string{"7~5 * * * *", "a~b * * * *", "* * * * *"} {
		if got := pickRandomTimes(bad, "x"); got != bad {
			t.Errorf("pickRandomTimes(%q) = %q, want it unchanged", bad, got)
		}
	}
}

// `0 0 31 2 *` is how some crontabs switch a job off: cron takes it and never
// runs it, so on this host's own crontab it is nothing to fix.
func TestCronJobThatNeverFiresIsLeftOut(t *testing.T) {
	res := parseCron(t, "0 0 31 2 * /usr/local/bin/off\n", CronOptions{HostStat: hostStat(nil)})
	if why := res.Items()[0].NoopHere(); why == "" {
		t.Errorf("want the job left out, got %+v", res.Items()[0])
	}
}

// Fedora, RHEL, Amazon Linux and Arch start anacron from /etc/cron.hourly. With
// /etc/anacrontab read as well, running that script would run every daily job
// twice.
func TestCronHourlySkipsTheAnacronStarter(t *testing.T) {
	const line = "01 * * * * root run-parts /etc/cron.hourly\n"
	res := parseCron(t, line, CronOptions{System: true, SkipHourlyAnacron: true})
	mustContain(t, res.TOML(), "[tasks.cron-hourly]")
	mustContain(t, res.TOML(), "run-parts --test /etc/cron.hourly")
	mustContain(t, res.TOML(), HourlyAnacronPath)

	mustContain(t, parseCron(t, line, CronOptions{System: true}).TOML(), `run = "run-parts /etc/cron.hourly"`)
	other := parseCron(t, "1 1 * * * root run-parts /etc/cron.daily\n", CronOptions{System: true, SkipHourlyAnacron: true})
	mustContain(t, other.TOML(), `run = "run-parts /etc/cron.daily"`)
}

// The rewritten command, against a run-parts that lists its scripts, runs the
// others and reports a failure among them.
func TestWithoutHourlyAnacronCommandRuns(t *testing.T) {
	dir := t.TempDir()
	runParts, ran := filepath.Join(dir, "run-parts"), filepath.Join(dir, "ran")
	job := filepath.Join(dir, "job")
	script := func(path, body string) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script(job, "echo x >> "+ran+"; exit 3")
	script(runParts, "echo "+HourlyAnacronPath+"; echo "+job+"; echo "+job)

	cmd, ok := withoutHourlyAnacron(runParts + " --report /etc/cron.hourly")
	if !ok {
		t.Fatal("not recognized")
	}
	err := exec.Command("/bin/sh", "-c", cmd).Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 3 {
		t.Errorf("exit = %v, want the failing job's 3", err)
	}
	if got, _ := os.ReadFile(ran); string(got) != "x\nx\n" {
		t.Errorf("ran %q, want the job twice and no anacron", got)
	}
}

// TestCronSystemUserColumnAccountCheckAcceptsRealUsers is the other side: a line
// naming an account that does exist is an ordinary system crontab line.
func TestCronSystemUserColumnAccountCheckAcceptsRealUsers(t *testing.T) {
	exists := func(name string) bool { return name == "deploy" }
	res := parseCron(t, "0 3 * * * deploy /usr/local/bin/backup.sh\n",
		CronOptions{System: true, UserExists: exists})

	mustContain(t, res.TOML(), `user = "deploy"`)
	if got := res.Items()[0].Status(); got != StatusClean {
		t.Errorf("status = %v, want clean", got)
	}
}

// TestCronSystemUserColumnUncheckedWithoutAnAccountDatabase: a crontab piped in
// from another host names accounts that are legitimately absent here, so with no
// UserExists the shape sniff stands alone rather than rejecting every job.
func TestCronSystemUserColumnUncheckedWithoutAnAccountDatabase(t *testing.T) {
	res := parseCron(t, "0 3 * * * someoneelse /usr/local/bin/backup.sh\n", CronOptions{System: true})
	mustContain(t, res.TOML(), `user = "someoneelse"`)
}

// TestCronSystemUserColumnSniffCoversTheDescriptorForm: @reboot carries a user
// column in /etc/crontab too, so the same line can be malformed the same way.
func TestCronSystemUserColumnSniffCoversTheDescriptorForm(t *testing.T) {
	res := parseCron(t, "@reboot /usr/bin/warmup --now\n", CronOptions{System: true})
	mustNotContain(t, res.TOML(), "[tasks.")
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Errorf("status = %v, want blocked", got)
	}
	findNote(t, res, NoteUserColumnSuspect)
}

// TestCronTZFollowsHostFlavor is the takeover promise for CRON_TZ: a job keeps
// firing when the host's cron fired it. cronie schedules by CRON_TZ; Debian cron
// has no CRON_TZ support and fires in the system zone, so on Debian it must not
// become the task timezone, and the report has to say why.
func TestCronTZFollowsHostFlavor(t *testing.T) {
	in := "CRON_TZ=Europe/Bratislava\n0 4 * * * /bin/job\n1 4 * * * /bin/other\nCRON_TZ=UTC\n"
	tests := []struct {
		name   string
		flavor CronFlavor
	}{
		{name: "cronie or unknown", flavor: CronFlavorUnknown},
		{name: "debian", flavor: CronFlavorDebian},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			debian := tt.flavor == CronFlavorDebian
			res := parseCron(t, in, CronOptions{Flavor: tt.flavor})
			out := res.TOML()
			mustContain(t, out, `CRON_TZ = "Europe/Bratislava"`)
			if debian {
				mustNotContain(t, out, "timezone =")
			} else {
				mustContain(t, out, `timezone = "Europe/Bratislava"`)
			}
			ignored := 0
			for _, n := range res.Notes() {
				if n.Kind == NoteCronTZIgnored {
					ignored++
				}
			}
			// One note per crontab on Debian, however many CRON_TZ lines it has.
			want := 0
			if debian {
				want = 1
			}
			if ignored != want {
				t.Fatalf("CRON_TZ-ignored notes = %d, want %d: %+v", ignored, want, allNotes(res))
			}
		})
	}
}

func TestDetectCronFlavor(t *testing.T) {
	status := func(cronStatus string) fstest.MapFS {
		return fstest.MapFS{dpkgStatusPath: {Data: []byte(
			"Package: bash\nStatus: install ok installed\n\n" +
				"Package: cron\nStatus: " + cronStatus + "\nPriority: important\n\n" +
				"Package: cron-daemon-common\nStatus: install ok installed\n")}}
	}
	tests := []struct {
		name string
		root fstest.MapFS
		want CronFlavor
	}{
		{name: "debian cron installed", root: status("install ok installed"), want: CronFlavorDebian},
		{name: "debian cron removed, config left", root: status("deinstall ok config-files"), want: CronFlavorUnknown},
		{name: "no dpkg", root: fstest.MapFS{}, want: CronFlavorUnknown},
		{name: "dpkg without cron", root: fstest.MapFS{dpkgStatusPath: {Data: []byte(
			"Package: cronie\nStatus: install ok installed\n")}}, want: CronFlavorUnknown},
		{name: "cronie", root: fstest.MapFS{"usr/lib/systemd/system/crond.service": {}}, want: CronFlavorUnknown},
		{name: "dcron", root: fstest.MapFS{"usr/lib/systemd/system/dcron.service": {}}, want: CronFlavorLenient},
		{name: "systemd-cron", root: fstest.MapFS{"lib/systemd/system/cron.target": {}}, want: CronFlavorLenient},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := detectCronFlavor(tt.root); got != tt.want {
				t.Fatalf("detectCronFlavor = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCronEnvLineStripsOneMatchedQuotePair is the bug: strings.Trim removed every
// leading and trailing quote, so `FOO=a "b"` became `a "b` and `BAZ='"x"'`
// became `x`. cron strips one matched pair, and only when both ends match.
func TestCronEnvLineStripsOneMatchedQuotePair(t *testing.T) {
	cases := map[string]string{
		`FOO=a "b"`:   `a "b"`,
		`BAZ='"x"'`:   `"x"`,
		`A="plain"`:   `plain`,
		`B='single'`:  `single`,
		`C="open`:     `"open`,
		`D="mixed'`:   `"mixed'`,
		`E=""`:        ``,
		`F="`:         `"`,
		`G=  "pad"  `: `pad`,
	}
	for line, want := range cases {
		_, got, ok := cronEnvLine(line)
		if !ok || got != want {
			t.Errorf("cronEnvLine(%q) = %q, %v; want %q", line, got, ok, want)
		}
	}
}

// TestCronCommandControlCharsAreValidTOML covers the end-to-end shape of the
// escape bug: a \v in a crontab command used to reach the TOML as \v.
func TestCronCommandControlCharsAreValidTOML(t *testing.T) {
	out := parseCron(t, "0 3 * * * printf 'a\vb'\x00\n", CronOptions{}).TOML()
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("generated TOML does not parse: %v\n%s", err, out)
	}
}

// TestCronExtendedDaySpecialsImportClean: L / W / # are part of RunWisp's cron
// grammar, so a crontab line using them imports as a plain cron task rather
// than a TODO.
func TestCronExtendedDaySpecialsImportClean(t *testing.T) {
	res := parseCron(t, "0 0 L * * /bin/month-end\n0 9 * * FRI#3 /bin/third-friday\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, `cron = "0 0 L * *"`)
	mustContain(t, out, `cron = "0 9 * * FRI#3"`)
	mustNotContain(t, out, "TODO")
}

// A job that writes its output to a file imported as-is, so a failing run
// showed an exit code and an empty log. The import now says where it went.
func TestCronOutputRedirectIsNoted(t *testing.T) {
	res := parseCron(t, "15 3 * * * /srv/app/backup.sh >> /var/log/app/backup.log 2>&1\n", CronOptions{})
	n := findNote(t, res, NoteOutputRedirected)
	mustContain(t, n.Message, "/var/log/app/backup.log")
	if n.Blocking() {
		t.Error("the job still runs; the note is advice")
	}

	for cmd, want := range map[string]string{
		"/bin/job 2>/tmp/err":       "/tmp/err",
		"/bin/job &>out.log":        "out.log",
		"/bin/job 2>/dev/null >> x": "x",
		"/bin/job2>x 2>err":         "x",
		`echo "((" > z`:             "z",
		"/bin/job > /dev/null 2>&1": "/dev/null",
		"/bin/job 2>&1":             "",
		"/bin/job < input.txt":      "",
		"/bin/job --level 2":        "",

		"/bin/job >> /var/log/e-$(date +%Y-%m-%d).log 2>&1": "/var/log/e-$(date +%Y-%m-%d).log",
		"/bin/job >> $HOME/log/`date +%F`.log":              "$HOME/log/`date +%F`.log",
		`/bin/job >> "/var/log/my app.log" 2>&1`:            "/var/log/my app.log",
		`/bin/job >> "$DIR"/my\ app.log`:                    `"$DIR"/my\ app.log`,
		`/bin/job>out.log;next`:                             "out.log",
		"(cd /srv && ./job >/var/log/job.log)":              "/var/log/job.log",
		`echo "a > b"`:                                      "",
		`echo 'a > b' "it's > $(x ")" > y)" && echo done`:   "",
		"n=$((a > b)); x=$(job > /tmp/inner); echo \\> $n":  "",
		"/bin/job # > old.log":                              "",
		"/bin/job > >(tee x)":                               "",
		"mysql <<SQL\nselect * from t where a > 5\nSQL":     "",
		`/bin/job "unclosed > x`:                            "",
	} {
		if got := OutputRedirect(cmd); got != want {
			t.Errorf("OutputRedirect(%q) = %q, want %q", cmd, got, want)
		}
	}
	if hasNoteKind(parseCron(t, "15 3 * * * /srv/app/backup.sh 2>&1\n", CronOptions{}), NoteOutputRedirected) {
		t.Error("2>&1 alone keeps the output in the run log")
	}
}

// Cron mails whatever a job prints, so crontabs end jobs in >/dev/null 2>&1 to
// keep quiet. RunWisp sends no mail, and a run whose output went to /dev/null
// shows nothing, so the import drops that redirect and says so. A redirect to a
// real file is a log someone keeps, and stdout alone to /dev/null still mails
// stderr: both stay as written.
func TestCronDropsTrailingDevNullRedirect(t *testing.T) {
	for in, want := range map[string]string{
		"/bin/job >/dev/null 2>&1":          "/bin/job",
		"/bin/job > /dev/null 2>&1":         "/bin/job",
		"/bin/job >> /dev/null 2>&1":        "/bin/job",
		"/bin/job 1>/dev/null 2>&1":         "/bin/job",
		"/bin/job &>/dev/null":              "/bin/job",
		"/bin/job >/dev/null 2>/dev/null":   "/bin/job",
		"/bin/job 2>/dev/null >/dev/null":   "/bin/job",
		"a && b | c > /dev/null  2>&1":      "a && b | c",
		"/bin/job >/dev/null":               "/bin/job >/dev/null",
		"/bin/job 2>&1 >/dev/null":          "/bin/job 2>&1 >/dev/null",
		"/bin/job >/dev/null 2>&1 &":        "/bin/job >/dev/null 2>&1 &",
		"/bin/job >> /var/log/job.log 2>&1": "/bin/job >> /var/log/job.log 2>&1",
		"sh -c 'job >/dev/null 2>&1'":       "sh -c 'job >/dev/null 2>&1'",
		">/dev/null 2>&1":                   ">/dev/null 2>&1",
	} {
		if got, _ := dropDevNullRedirect(in); got != want {
			t.Errorf("dropDevNullRedirect(%q) = %q, want %q", in, got, want)
		}
	}

	res := parseCron(t, "* * * * * cd /srv/app && php artisan schedule:run >> /dev/null 2>&1\n", CronOptions{})
	out := res.TOML()
	mustContain(t, out, `run = "php artisan schedule:run"`)
	mustContain(t, out, "# Dropped >> /dev/null 2>&1")
	if !hasNoteKind(res, NoteDevNullDropped) || hasNoteKind(res, NoteOutputRedirected) {
		t.Fatalf("expected only the dropped note, got %+v", allNotes(res))
	}
	if items := res.Items(); len(items) != 1 || !items[0].LiveEligible() {
		t.Fatal("the job still runs live")
	}
}

// The report note vanished after promote, leaving a failed run with an empty log
// and no cause. The comment above the table is what promote carries along.
func TestCronRedirectCommentAboveTheTask(t *testing.T) {
	res := parseCron(t, "15 3 * * * /srv/app/backup.sh >> /var/log/app/backup.log 2>&1\n", CronOptions{})
	mustContain(t, res.BlockTOML("backup"), "# Output goes to /var/log/app/backup.log")
}

// TestCronLeadingCdBecomesWorkingDir: a Laravel-style line cds itself, so the
// task starts there instead of in `~`, and is named after the artisan command.
func TestCronLeadingCdBecomesWorkingDir(t *testing.T) {
	in := "* * * * * cd /var/www/parcel && php artisan payments:reconcile >> storage/logs/cron.log 2>&1\n" +
		"0 * * * * cd /var/www/parcel && php artisan queue:prune\n"
	out := parseCron(t, in, CronOptions{}).TOML()
	mustContain(t, out, "[tasks.payments-reconcile]")
	mustContain(t, out, "[tasks.queue-prune]")
	mustContain(t, out, `working_dir = "/var/www/parcel"`)
	mustContain(t, out, `run = "php artisan payments:reconcile >> storage/logs/cron.log 2>&1"`)
	mustNotContain(t, out, `working_dir = "~"`)
	mustNotContain(t, out, "cd /var/www/parcel")
}

// TestCronExistingSkipsAJobAnOlderReleaseImported: before the cd lift and the PHP
// subcommand names, these lines were imported as `php` or with the cd still in
// run. Re-importing them after an upgrade must not add the job a second time.
func TestCronExistingSkipsAJobAnOlderReleaseImported(t *testing.T) {
	for _, tc := range []struct{ name, line, owned, run string }{
		{"cd and php", "* * * * * cd /var/www/parcel && php artisan payments:reconcile\n", "php", "cd /var/www/parcel && php artisan payments:reconcile"},
		{"php only", "0 * * * * php artisan queue:prune\n", "php", "php artisan queue:prune"},
		{"cd only", "30 2 * * * cd /srv && ./backup.sh\n", "backup", "cd /srv && ./backup.sh"},
		{"with its /dev/null", "30 2 * * * cd /srv && ./backup.sh >/dev/null 2>&1\n", "backup", "./backup.sh >/dev/null 2>&1"},
		{"cd and /dev/null", "30 2 * * * cd /srv && ./backup.sh >/dev/null 2>&1\n", "backup", "cd /srv && ./backup.sh >/dev/null 2>&1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := CronOptions{Existing: Owned{tc.owned: {Kind: model.KindTask, Run: tc.run}}}
			res := parseCron(t, tc.line, opts)
			if tasks := res.Tally().Tasks; tasks != 0 {
				t.Fatalf("expected the job to be skipped, got %d tasks:\n%s", tasks, res.TOML())
			}
			if !hasNoteKind(res, NoteAlreadyDefined) {
				t.Fatalf("expected a skip note, got %+v", allNotes(res))
			}
		})
	}
}

// TestCronExistingLegacyMatchNeedsTheSameJob: the old name alone is not enough.
// A different command, account or crontab schedule is a different job and is
// imported.
func TestCronExistingLegacyMatchNeedsTheSameJob(t *testing.T) {
	const line = "* * * * * cd /var/www/parcel && php artisan payments:reconcile\n"
	const raw = "cd /var/www/parcel && php artisan payments:reconcile"
	for name, owned := range map[string]OwnedEntry{
		"other command": {Kind: model.KindTask, Run: "cd /var/www/parcel && php artisan payments:refund"},
		"other user":    {Kind: model.KindTask, Run: raw, User: "deploy"},
		"other cron":    {Kind: model.KindTask, Run: raw, Schedule: "0 3 * * *"},
		"a service":     {Kind: model.KindService, Run: raw},
	} {
		t.Run(name, func(t *testing.T) {
			res := parseCron(t, line, CronOptions{Existing: Owned{"php": owned}})
			mustContain(t, res.TOML(), "[tasks.payments-reconcile]")
		})
	}
}

// TestCronPerUserLegendIsNotADescription: the legend `crontab -e` writes into
// every new per-user crontab, and Alpine's /etc/crontabs/root one, carry no user
// column. They must not ride onto the first job, nor switch on system parsing.
func TestCronPerUserLegendIsNotADescription(t *testing.T) {
	for _, legend := range []string{"m h  dom mon dow   command", "min\thour\tday\tmonth\tweekday\tcommand"} {
		out := parseCron(t, "# "+legend+"\n0 5 * * * /usr/bin/cleanup --all\n", CronOptions{Detect: true}).TOML()
		mustNotContain(t, out, "description")
		mustContain(t, out, `run = "/usr/bin/cleanup --all"`)
		mustNotContain(t, out, "user =")
	}
}

// TestCronEnvLineRejectsDigitFirstName: `0=Sun` is prose in a tutorial crontab,
// not a variable, and an env key starting with a digit fails the TOML load.
func TestCronEnvLineRejectsDigitFirstName(t *testing.T) {
	if name, _, ok := cronEnvLine("0=Sun"); ok {
		t.Fatalf("cronEnvLine(%q) accepted name %q", "0=Sun", name)
	}
	res := parseCron(t, "0=Sun\n0 5 * * * /usr/bin/cleanup\n", CronOptions{})
	mustNotContain(t, res.TOML(), `"0"`)
}

// TestCronNotACrontab: a README or script fed to import cron has no line shaped
// like a schedule followed by a command. Say so once instead of importing its
// prose as tasks whose cron is "Edit your crontab with crontab".
func TestCronNotACrontab(t *testing.T) {
	in := "# My app\n\nEdit your crontab with crontab -e and add:\n\nThen run the installer.\n"
	res := parseCron(t, in, CronOptions{})
	if n := len(res.Items()); n != 0 {
		t.Fatalf("expected no rows, got %d: %+v", n, res.Items())
	}
	mustNotContain(t, res.TOML(), "[tasks.")
	if !hasNoteKind(res, NoteNotACrontab) {
		t.Fatalf("expected a not-a-crontab note, got %+v", allNotes(res))
	}

	// One bad schedule in an otherwise cron-shaped file is still a crontab.
	res = parseCron(t, "61 * * * * /usr/bin/job\n", CronOptions{})
	if hasNoteKind(res, NoteNotACrontab) || len(res.Items()) != 1 {
		t.Fatalf("a cron-shaped line was taken for prose: %+v", allNotes(res))
	}
	res = parseCron(t, "59 23 * JAN/DEC * /usr/bin/job\n", CronOptions{})
	if hasNoteKind(res, NoteNotACrontab) {
		t.Fatalf("month names were taken for prose: %+v", allNotes(res))
	}
}
