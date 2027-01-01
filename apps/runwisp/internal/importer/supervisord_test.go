// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func parseSup(t *testing.T, in string) *Result {
	t.Helper()
	return parseSupWith(t, in, SupervisordOptions{})
}

func parseSupWith(t *testing.T, in string, opts SupervisordOptions) *Result {
	t.Helper()
	res, err := ParseSupervisordReader(strings.NewReader(in), opts)
	if err != nil {
		t.Fatalf("ParseSupervisordReader: %v", err)
	}
	return res
}

func TestSupervisordBasicProgram(t *testing.T) {
	in := `[program:web]
command=/usr/bin/gunicorn app:app
directory=/srv/app
user=www-data
`
	res := parseSup(t, in)
	out := res.TOML()
	mustContain(t, out, "[services.web]")
	mustContain(t, out, `run = "/usr/bin/gunicorn app:app"`)
	mustContain(t, out, `working_dir = "/srv/app"`)
	mustContain(t, out, `user = "www-data"`)

	if tally := res.Tally(); tally.Tasks != 0 || tally.Services != 1 {
		t.Fatalf("counts: got %+v, want 0 tasks / 1 service", tally)
	}
}

// TestSupervisordIncludeMergesSameProgram proves a [program] that reappears
// across included files is merged key-by-key, later value winning — the way
// supervisord's own ConfigParser assembles a base config plus a conf.d
// override — rather than being imported twice as `web` and `web-2`, which would
// start the same process on both.
func TestSupervisordIncludeMergesSameProgram(t *testing.T) {
	dir := t.TempDir()
	confd := filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(confd, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, content string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "supervisord.conf"), "[include]\nfiles=conf.d/*.conf\n")
	write(filepath.Join(confd, "10-base.conf"),
		"[program:web]\ncommand=/bin/old\nuser=www-data\nautorestart=true\n")
	// Loads after 10-base.conf (glob sorts), so its command wins and numprocs is added.
	write(filepath.Join(confd, "20-override.conf"),
		"[program:web]\ncommand=/bin/new\nnumprocs=3\n")

	res, err := ParseSupervisordFiles([]string{filepath.Join(dir, "supervisord.conf")}, SupervisordOptions{})
	if err != nil {
		t.Fatalf("ParseSupervisordFiles: %v", err)
	}

	out := res.TOML()
	mustContain(t, out, "[services.web]")
	mustNotContain(t, out, "web-2")          // one merged program, not a duplicate
	mustContain(t, out, `run = "/bin/new"`)  // later file wins on a shared key
	mustContain(t, out, `user = "www-data"`) // base-only key preserved
	mustContain(t, out, "instances = 3")     // key present only in the override

	if tally := res.Tally(); tally.Services != 1 {
		t.Fatalf("counts: got %+v, want exactly 1 service", tally)
	}
}

// TestSupervisordAutorestartOmittedNotedAsService is the regression test for
// the silent case: no autorestart= line at all — probably the single most
// common real-world supervisord config — imports as a service (supervisord's
// own default is "unexpected"), and must come with the same explanatory note an
// explicit autorestart=unexpected gets, not silence.
func TestSupervisordAutorestartOmittedNotedAsService(t *testing.T) {
	res := parseSup(t, "[program:x]\ncommand=/bin/x\n")
	out := res.TOML()
	mustContain(t, out, "[services.x]")
	if !hasNoteKind(res, NoteAutorestartUnexpected) {
		t.Fatalf("expected an autorestart-unexpected note when autorestart is omitted, got %+v", allNotes(res))
	}
}

func TestSupervisordAutorestartFalseIsTask(t *testing.T) {
	res := parseSup(t, "[program:x]\ncommand=/bin/x\nautorestart=false\n")
	out := res.TOML()
	mustContain(t, out, "[tasks.x]")
	mustContain(t, out, "run_on_start = true")
	if tally := res.Tally(); tally.Tasks != 1 || tally.Services != 0 {
		t.Fatalf("counts %+v, want 1 task / 0 services", tally)
	}
}

func TestSupervisordNumprocs(t *testing.T) {
	res := parseSup(t, "[program:worker]\ncommand=/bin/worker\nnumprocs=4\n")
	out := res.TOML()
	mustContain(t, out, "instances = 4")
	if !hasNoteKind(res, NoteInstances) {
		t.Fatalf("expected instance-index note, got %+v", allNotes(res))
	}
}

func TestSupervisordDurationsAndRetries(t *testing.T) {
	in := `[program:api]
command=/bin/api
startsecs=10
startretries=5
stopwaitsecs=30
stopsignal=INT
`
	out := parseSup(t, in).TOML()
	mustContain(t, out, `healthy_after = "10s"`)
	mustContain(t, out, "restart_attempts = 5")
	mustContain(t, out, `graceful_stop = "30s"`)
	mustContain(t, out, `stop_signal = "SIGINT"`)
}

// TestSupervisordStopSignalOutOfAllowlistIsNoted proves that a stopsignal=
// naming a signal outside model.StopSignals (RunWisp's 7-signal allowlist)
// either gets flagged with a note or isn't written as an unvalidated
// stop_signal value — never both silent and invalid, since config.Load's
// validateStopSignal would reject it anyway.
func TestSupervisordStopSignalOutOfAllowlistIsNoted(t *testing.T) {
	res := parseSup(t, "[program:x]\ncommand=/bin/x\nstopsignal=CONT\n")
	out := res.TOML()
	if strings.Contains(out, `stop_signal = "SIGCONT"`) && !hasNoteKind(res, NoteKeyUnreadable) {
		t.Fatalf("stopsignal=CONT written as %q with no note, got notes %+v", "SIGCONT", allNotes(res))
	}
}

// TestSupervisordExitCodesDropped pins that supervisord's exitcodes= has no
// RunWisp equivalent: RunWisp maps exit 0 → success and any non-zero → failed,
// so a success-code allowlist is dropped with a note rather than translated.
func TestSupervisordExitCodesDropped(t *testing.T) {
	res := parseSup(t, "[program:x]\ncommand=/bin/x\nexitcodes=0,2\n")
	mustNotContain(t, res.TOML(), "exit_codes")
	if !hasNoteKind(res, NoteKeysUnsupported) {
		t.Fatalf("expected exitcodes to be noted as dropped, got %+v", allNotes(res))
	}
}

func TestSupervisordEnvironment(t *testing.T) {
	in := `[program:x]
command=/bin/x
environment=KEY1="value one",KEY2=plain,PARTS="a,b,c"
`
	out := parseSup(t, in).TOML()
	mustContain(t, out, "[services.x.env]")
	mustContain(t, out, `KEY1 = "value one"`)
	mustContain(t, out, `KEY2 = "plain"`)
	mustContain(t, out, `PARTS = "a,b,c"`)
}

func TestSupervisordProgramName(t *testing.T) {
	out := parseSup(t, "[program:web]\ncommand=/bin/run --name %(program_name)s\n").TOML()
	mustContain(t, out, `run = "/bin/run --name web"`)
}

// TestSupervisordEscapedPercent: supervisord runs command=, environment= and
// directory= through Python's % interpolation, so a literal percent must be
// written %%, and the process sees a single %. Importing %% verbatim ran
// `date +%%F` (printing "%F") instead of `date +%F`.
func TestSupervisordEscapedPercent(t *testing.T) {
	res := parseSup(t, "[program:web]\ncommand=/bin/sh -c 'date +%%F; echo 100%%'\n"+
		"environment=FMT=\"%%Y\"\n")
	out := res.TOML()
	mustContain(t, out, `run = "/bin/sh -c 'date +%F; echo 100%'"`)
	mustContain(t, out, `FMT = "%Y"`)
	if hasNoteKind(res, NoteCommandExpansion) {
		t.Fatalf("%%%% flagged as an unresolved expansion: %+v", allNotes(res))
	}
}

func TestSupervisordUnresolvedExpansion(t *testing.T) {
	res := parseSup(t, "[program:web]\ncommand=/bin/run --idx %(process_num)s\n")
	if !hasBlockingNote(res, "%(...)s") {
		t.Fatalf("expected unresolved-expansion note, got %+v", allNotes(res))
	}
	// The run line is syntactically fine, so the config loads — and then runs the
	// wrong command. That's scarier than a refusal, so the row still reads blocked.
	if got := res.Items()[0].Status(); got != StatusBlocked {
		t.Fatalf("status = %v, want blocked", got)
	}
}

func TestSupervisordGroup(t *testing.T) {
	in := `[group:site]
programs=web,worker

[program:web]
command=/bin/web

[program:worker]
command=/bin/worker
`
	out := parseSup(t, in).TOML()
	mustContain(t, out, `group = "site"`)
}

func TestSupervisordLogFilesDropped(t *testing.T) {
	// autorestart=true keeps this fixture scoped to the log-note dedup this
	// test is about; an omitted autorestart would also add an unrelated
	// autorestart-unexpected note and throw off the note count below.
	in := `[program:x]
command=/bin/x
autorestart=true
stdout_logfile=/var/log/x.log
stderr_logfile=/var/log/x.err
`
	res := parseSup(t, in)
	mustNotContain(t, res.TOML(), "/var/log/x.log")
	if !hasNoteKind(res, NoteLogsDropped) {
		t.Fatalf("expected log-dropped note, got %+v", allNotes(res))
	}
	// One note however many log keys appeared, and the row reads "changed" —
	// dropping the operator's log config is a difference, not a clean import.
	if got := len(res.Items()[0].Notes); got != 1 {
		t.Fatalf("expected exactly one log note, got %d", got)
	}
	if got := res.Items()[0].Status(); got != StatusChanged {
		t.Fatalf("status = %v, want changed", got)
	}
}

func TestSupervisordSkipsDaemonSections(t *testing.T) {
	in := `[unix_http_server]
file=/tmp/supervisor.sock

[supervisord]
logfile=/tmp/supervisord.log

[program:x]
command=/bin/x
`
	res := parseSup(t, in)
	if tally := res.Tally(); tally.Tasks != 0 || tally.Services != 1 {
		t.Fatalf("counts: got %+v, want 0 tasks / 1 service", tally)
	}
}

// TestUnsupportedProgramIsBlockedNotSkipped pins that blocking outranks skipped.
// An [eventlistener] emits no TOML, exactly like a program the live config
// already owns — but the operator's work is "go reimplement this", not "nothing
// to do". Collapsing the two would file the case that needs a human under the
// mark that means it doesn't.
func TestUnsupportedProgramIsBlockedNotSkipped(t *testing.T) {
	res := parseSup(t, "[eventlistener:memmon]\ncommand=memmon -a 200MB\n")
	if !hasBlockingNote(res, "isn't supported") {
		t.Fatalf("expected eventlistener note, got %+v", allNotes(res))
	}
	items := res.Items()
	if len(items) != 1 {
		t.Fatalf("an eventlistener is a process the operator runs, so it gets a row: %+v", items)
	}
	if items[0].Status() != StatusBlocked {
		t.Fatalf("status = %v, want blocked", items[0].Status())
	}
	if items[0].Source != "eventlistener:memmon" || items[0].Name != "" {
		t.Fatalf("row should name the section and emit nothing: %+v", items[0])
	}
}

func TestSupervisordIncludeFromStdinNoted(t *testing.T) {
	res := parseSup(t, "[include]\nfiles=conf.d/*.conf\n")
	if !hasBlockingNote(res, "stdin") {
		t.Fatalf("expected stdin-include note, got %+v", allNotes(res))
	}
}

func TestSupervisordContinuationLines(t *testing.T) {
	in := "[program:x]\ncommand=/bin/x\nenvironment=A=\"1\",\n    B=\"2\"\n"
	out := parseSup(t, in).TOML()
	mustContain(t, out, `A = "1"`)
	mustContain(t, out, `B = "2"`)
}

// A comment line inside a multi-line value is skipped, as ConfigParser does; it
// used to end the value and drop everything after it.
func TestSupervisordCommentInsideContinuation(t *testing.T) {
	in := "[program:x]\ncommand=/bin/x\nenvironment=A=\"1\",\n    ; note\n    B=\"2\"\n"
	out := parseSup(t, in).TOML()
	mustContain(t, out, `A = "1"`)
	mustContain(t, out, `B = "2"`)
}

// A blank line inside a multi-line value is kept, as ConfigParser does; it used
// to end the value and drop the rest of the command.
func TestSupervisordBlankLineInsideContinuation(t *testing.T) {
	in := "[program:x]\ncommand=/bin/sh -c \"\n  echo a\n\n  echo b\"\n\nautostart=true\n"
	mustContain(t, parseSup(t, in).TOML(), "/bin/sh -c \"\necho a\n\necho b\"")
}

func TestSupervisordExistingSkipsSameProgram(t *testing.T) {
	// A program already promoted into the root TOML — same name, same kind, same
	// command — is skipped on re-import rather than emitted a second time, which
	// would fail the merged load. The cron path has always done this; supervisord
	// must too, or `import supervisord --write` breaks after a promote.
	opts := SupervisordOptions{Existing: Owned{"web": {Kind: model.KindService, Run: "/usr/bin/web --serve"}}}
	res := parseSupWith(t, "[program:web]\ncommand=/usr/bin/web --serve\n", opts)
	if services := res.Tally().Services; services != 0 {
		t.Fatalf("expected the matching program to be skipped, got %d services", services)
	}
	mustNotContain(t, res.TOML(), "[services.web]")
	if !hasNoteKind(res, NoteAlreadyDefined) {
		t.Fatalf("expected a skip note, got %+v", allNotes(res))
	}
	// A skipped program still gets a row — it used to disappear from the report.
	items := res.Items()
	if len(items) != 1 || items[0].Status() != StatusSkipped {
		t.Fatalf("expected one skipped row, got %+v", items)
	}
}

func TestSupervisordExistingRenamesDifferentCommand(t *testing.T) {
	opts := SupervisordOptions{Existing: Owned{"web": {Kind: model.KindService, Run: "/opt/other"}}}
	res := parseSupWith(t, "[program:web]\ncommand=/usr/bin/web --serve\n", opts)
	out := res.TOML()
	mustNotContain(t, out, "[services.web]")
	mustContain(t, out, "[services.web-2]")
	if !hasNoteKind(res, NoteRenamedOwned) {
		t.Fatalf("expected a rename note, got %+v", allNotes(res))
	}
}

func TestSupervisordExistingTaskDoesNotMatchService(t *testing.T) {
	// autorestart is unset, so this program imports as a service. An existing
	// *task* of the same name and command is a different thing — rename, not skip.
	opts := SupervisordOptions{Existing: Owned{"web": {Kind: model.KindTask, Run: "/usr/bin/web --serve"}}}
	res := parseSupWith(t, "[program:web]\ncommand=/usr/bin/web --serve\n", opts)
	mustContain(t, res.TOML(), "[services.web-2]")
}

// TestSupervisordSkipEmitsNoOtherNotes makes sure a skipped program doesn't leave
// behind commentary about a task that was never imported.
func TestSupervisordSkipEmitsNoOtherNotes(t *testing.T) {
	opts := SupervisordOptions{Existing: Owned{"web": {Kind: model.KindService, Run: "/usr/bin/web"}}}
	res := parseSupWith(t, "[program:web]\ncommand=/usr/bin/web\nautorestart=unexpected\n", opts)
	if hasNoteKind(res, NoteAutorestartUnexpected) {
		t.Fatalf("a skipped program must not explain a mapping that never happened: %+v", allNotes(res))
	}
}

// TestParseSupervisordEnvApostropheMidValue guards against a quote character
// appearing mid-value (an English contraction, an apostrophe-name) being
// mistaken for the start of a quoted value — which previously swallowed
// every subsequent KEY=value pair into the current one.
func TestParseSupervisordEnvApostropheMidValue(t *testing.T) {
	got := parseSupervisordEnv(`MSG=it's fine,DEBUG=1`)
	want := map[string]string{"MSG": "it's fine", "DEBUG": "1"}
	if len(got) != len(want) {
		t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
		}
	}
}

// TestParseSupervisordEnvQuotedValueStillHonored makes sure a genuinely
// quoted value (the documented syntax) still has its commas protected.
func TestParseSupervisordEnvQuotedValueStillHonored(t *testing.T) {
	got := parseSupervisordEnv(`GREETING="a,b",OTHER=x`)
	want := map[string]string{"GREETING": "a,b", "OTHER": "x"}
	if len(got) != len(want) {
		t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
		}
	}
}

// TestParseSupervisordEnvQuotedValueWithLeadingSpace guards against a space
// between the `=` and the opening quote (legal, common supervisord INI
// style) disqualifying the quote from being recognized — which previously
// left the quote characters in the value and, because commas were then no
// longer protected, split the quoted value's internal comma into a bogus
// extra key/value pair.
func TestParseSupervisordEnvQuotedValueWithLeadingSpace(t *testing.T) {
	got := parseSupervisordEnv(`FOO= "bar,baz",OTHER=x`)
	want := map[string]string{"FOO": "bar,baz", "OTHER": "x"}
	if len(got) != len(want) {
		t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("parseSupervisordEnv(...) = %#v, want %#v", got, want)
		}
	}
}

// TestSupervisordInlineCommentsAreStripped is the bug: supervisord's parser drops
// a `;` or `#` that follows whitespace, so `command=/bin/web ; the program` runs
// /bin/web; the importer kept the comment and the shell would run `the program`.
// A marker with no whitespace before it is part of the value, as in supervisord.
func TestSupervisordInlineCommentsAreStripped(t *testing.T) {
	res := parseSup(t, `[program:web] ; the web app
command=/usr/bin/web --port 80   ; the program
directory=/srv/app ; cwd
autostart=false # not at boot
stopsignal=INT ; polite
startsecs=5	; tab before it
environment=A="1;2",B=x ; env
`)
	out := res.TOML()
	mustContain(t, out, "[services.web]")
	mustContain(t, out, `run = "/usr/bin/web --port 80"`)
	mustContain(t, out, `working_dir = "/srv/app"`)
	mustContain(t, out, `autostart = false`)
	mustContain(t, out, `stop_signal = "SIGINT"`)
	mustContain(t, out, `healthy_after = "5s"`)
	mustContain(t, out, `A = "1;2"`)
	mustContain(t, out, `B = "x"`)
	if hasNoteKind(res, NoteKeyUnreadable) {
		t.Fatalf("unexpected unreadable-key notes: %+v", allNotes(res))
	}

	out = parseSup(t, "[program:x]\ncommand=/bin/x --a=b;c --d#e\n").TOML()
	mustContain(t, out, `run = "/bin/x '--a=b;c' '--d#e'"`)
}

// TestSupervisordAutorestartMapsToRestartPolicy covers the restart key: true is
// RunWisp's default (no key), unexpected and an omitted value restart only after
// a failure, and every false spelling is a run-once task, not an always-on service.
func TestSupervisordAutorestartMapsToRestartPolicy(t *testing.T) {
	services := map[string]string{
		"true": "", "yes": "", "on": "", "1": "",
		"unexpected": `restart = "on_failure"`, "": `restart = "on_failure"`,
	}
	for value, want := range services {
		in := "[program:x]\ncommand=/bin/x\n"
		if value != "" {
			in += "autorestart=" + value + "\n"
		}
		res := parseSup(t, in)
		out := res.TOML()
		mustContain(t, out, "[services.x]")
		if want == "" {
			mustNotContain(t, out, "restart =")
		} else {
			mustContain(t, out, want)
			if !hasNoteKind(res, NoteAutorestartUnexpected) {
				t.Errorf("autorestart=%q: missing note, got %+v", value, allNotes(res))
			}
		}
	}
	for _, value := range []string{"false", "no", "off", "0", "FALSE"} {
		res := parseSup(t, "[program:x]\ncommand=/bin/x\nautorestart="+value+"\n")
		out := res.TOML()
		mustContain(t, out, "[tasks.x]")
		mustContain(t, out, "run_on_start = true")
		if hasNoteKind(res, NoteKeyUnreadable) {
			t.Errorf("autorestart=%s: unexpected unreadable note: %+v", value, allNotes(res))
		}
	}
	res := parseSup(t, "[program:x]\ncommand=/bin/x\nautorestart=sometimes\n")
	mustNotContain(t, res.TOML(), "restart =")
	if !hasNoteKind(res, NoteKeyUnreadable) {
		t.Errorf("autorestart=sometimes should be reported, got %+v", allNotes(res))
	}
}

// Keys indented by the same amount are separate keys, as in ConfigParser: only
// a line indented further than its key continues the value.
func TestSupervisordIndentedKeysAreNotContinuations(t *testing.T) {
	in := "[program:web]\n  command=/usr/bin/web\n  environment=A=\"1\",\n    B=\"2\"\n  autostart=false\n"
	out := parseSup(t, in).TOML()
	mustContain(t, out, `run = "/usr/bin/web"`)
	mustContain(t, out, `B = "2"`)
	mustContain(t, out, "autostart = false")
}

// TestSupervisordEnvAndDirectoryExpansions: supervisord runs %(...)s over
// environment= and directory= as well as command=. `%(program_name)s` is filled
// in, and `PATH="/opt/bin:%(ENV_PATH)s"` (the usual case) can't be, so it has to
// be flagged rather than land as a PATH holding the literal text.
func TestSupervisordEnvAndDirectoryExpansions(t *testing.T) {
	res := parseSup(t, "[program:web]\ncommand=/bin/web\n"+
		"directory=/srv/%(program_name)s\n"+
		`environment=PATH="/opt/bin:%(ENV_PATH)s",NAME="%(program_name)s"`+"\n")
	out := res.TOML()
	mustContain(t, out, `working_dir = "/srv/web"`)
	mustContain(t, out, `NAME = "web"`)
	mustContain(t, out, "export PATH=\"/opt/bin:${PATH?}\"\nexec /bin/web")
	if !hasNoteKind(res, NoteDaemonEnv) || hasNoteKind(res, NoteCommandExpansion) {
		t.Fatalf("notes = %+v", allNotes(res))
	}
}

// supervisord only strips the quotes: the spaces inside them are the value.
func TestSupervisordEnvironmentKeepsSpacesInsideQuotes(t *testing.T) {
	out := parseSup(t, `[program:web]
command=/usr/bin/app
environment=SEP=" | ",PROMPT="app> "
`).TOML()
	mustContain(t, out, `SEP = " | "`)
	mustContain(t, out, `PROMPT = "app> "`)
}
