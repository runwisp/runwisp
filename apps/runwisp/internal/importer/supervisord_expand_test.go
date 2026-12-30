// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSupervisordRunLine(t *testing.T) {
	cases := []struct{ name, program, want string }{
		{"plain stays as written", `command=/bin/x  --a "b c" 'd'`, `/bin/x  --a "b c" 'd'`},
		{"dollar is literal", `command=/bin/x --re=^a$ "$HOME"`, `/bin/x '--re=^a$' '$HOME'`},
		{"bash -c keeps its script", `command=bash -c "echo $PATH; ls *"`, `bash -c 'echo $PATH; ls *'`},
		{"no shell syntax", `command=/bin/x a|b > /tmp/log`, `/bin/x 'a|b' '>' /tmp/log`},
		{"lines are joined", "command=/bin/x\n  --a\n  --b=\"1\n  2\"", "/bin/x --a '--b=1\n2'"},
		{"daemon variable", `command=/opt/%(ENV_VER)s/x "%(ENV_ARG)s"`, `/opt/${VER?}/x "${ARG?}"`},
		{"group name", `command=/bin/x %(group_name)s`, `/bin/x web`},
		{"own fixed variable", "command=/bin/x %(ENV_P)s\nenvironment=P=80", `/bin/x 80`},
		{"own computed variable", "command=/bin/x \"%(ENV_P)s\"\nenvironment=P=\"%(ENV_BASE)s/p\"",
			"export P=\"${BASE?}/p\"\nexec /bin/x \"${P?}\""},
		// Set in the env table, B would already have hidden the daemon's B.
		{"a variable that is read and set", "command=/bin/x\nenvironment=A=\"%(ENV_B)s\",B=\"it's\"",
			"export A=\"${B?}\" B=\"it's\"\nexec /bin/x"},
		{"directory", "command=/bin/x\ndirectory=%(ENV_ROOT)s/$app", "cd \"${ROOT?}/\\$app\"\nexec /bin/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := parseSup(t, "[program:web]\n"+tc.program+"\n")
			if got := res.Items()[0].Run; got != tc.want {
				t.Errorf("run = %s\nwant  %s", got, tc.want)
			}
			if hasNoteKind(res, NoteCommandExpansion) {
				t.Errorf("notes = %+v", allNotes(res))
			}
			if reads := strings.Contains(tc.want, "?}"); hasNoteKind(res, NoteDaemonEnv) != reads {
				t.Errorf("daemon-env note = %v, want %v", !reads, reads)
			}
		})
	}
}

func TestSupervisordGlobalEnvironment(t *testing.T) {
	res := parseSup(t, "[supervisord]\nuser=app\nenvironment=A=\"1\",B=\"2\",bad-name=x\n"+
		"[program:web]\ncommand=/bin/web %(ENV_A)s\nenvironment=B=\"3\"\n[program:job]\ncommand=/bin/job\n")
	out := res.TOML()
	mustContain(t, out, `run = "/bin/web 1"`)
	mustContain(t, out, "[services.web.env]\nA = \"1\"\nB = \"3\"")
	mustContain(t, out, "[services.job.env]\nA = \"1\"\nB = \"2\"")
	var notes []string
	for _, n := range res.Notes() {
		notes = append(notes, n.Message)
	}
	all := strings.Join(notes, "\n")
	mustContain(t, all, "were dropped: bad-name.")
	mustContain(t, all, "added to every program")
	mustContain(t, all, "user=app applied to every program")
}

func TestSupervisordHereIsTheFilesDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.conf")
	if err := os.WriteFile(path, []byte("[include]\nfiles=%(here)s/x.ini\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.ini"), []byte("[program:x]\ncommand=%(here)s/run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := ParseSupervisordFiles([]string{path}, SupervisordOptions{})
	if err != nil || res.Items()[0].Run != dir+"/run" {
		t.Fatalf("items = %+v, err = %v", res.Items(), err)
	}
}

func TestSupervisordDefaultsAndLimits(t *testing.T) {
	cases := []struct {
		name, keys string
		want       []string
		notWant    string
	}{
		{"defaults", "", []string{`graceful_stop = "10s"  #`, `healthy_after = "1s"  #`, "restart_attempts = 3  #",
			`shutdown_timeout = "10s"`}, ""},
		{"long stop", "stopwaitsecs=20", []string{`graceful_stop = "20s"`, `shutdown_timeout = "20s"`}, ""},
		{"short stop", "stopwaitsecs=2", []string{`graceful_stop = "2s"`}, "[daemon]"},
		{"run-once task", "autorestart=false", []string{`graceful_stop = "10s"  #`}, "healthy_after"},
		{"many retries", "startretries=5000", []string{"restart_attempts = 100\n"}, ""},
		{"negative numbers", "startretries=-1\nstopwaitsecs=-5", []string{"restart_attempts = 3  #", `graceful_stop = "10s"  #`}, ""},
		{"many processes", "numprocs=500", []string{"instances = 64\n"}, ""},
		{"short umask", "umask=22", []string{`umask = "022"`}, ""},
		{"bad umask", "umask=9", nil, "umask ="},
		{"a value only supervisord knows", "numprocs=%(ENV_N)s", nil, "instances ="},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := parseSup(t, "[program:x]\ncommand=/bin/x\n"+tc.keys+"\n")
			out := res.TOML()
			for _, want := range tc.want {
				mustContain(t, out, want)
			}
			if tc.notWant != "" && strings.Contains(out, tc.notWant) {
				t.Errorf("unexpected %q in\n%s", tc.notWant, out)
			}
		})
	}
	if out := parseSup(t, "[program:x]\ncommand=/bin/x\n").StagedTOML(); strings.Contains(out, "[daemon]") {
		t.Errorf("a file the root config includes can't set [daemon]:\n%s", out)
	}
	if res := parseSup(t, "[program:x]\nnumprocs=2\n"); res.Items()[0].Status() != StatusBlocked || strings.Contains(res.TOML(), "[services") {
		t.Errorf("a program without a command: %+v\n%s", res.Items(), res.TOML())
	}
}
