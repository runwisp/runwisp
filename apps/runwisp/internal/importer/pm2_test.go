// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package importer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func parsePM2(t *testing.T, in string, opts PM2Options) *Result {
	t.Helper()
	res, err := ParsePM2Reader(strings.NewReader(in), opts)
	if err != nil {
		t.Fatalf("ParsePM2Reader: %v", err)
	}
	return res
}

func TestPM2Command(t *testing.T) {
	cases := []struct{ name, app, want string }{
		{"node by extension", `"script":"app.js"`, `node app.js`},
		{"python by extension", `"script":"w.py"`, `python3 w.py`},
		{"interpreter and its args", `"script":"a.js","interpreter":"/opt/node","node_args":"--inspect -r x"`, `/opt/node --inspect -r x a.js`},
		{"args string honours quotes", `"script":"a.js","args":"--t 'my shop' --k=\"a b\""`, `node a.js --t 'my shop' '--k="a b"'`},
		{"shell characters stay literal", `"script":"a.js","args":["$HOME","a;b"]`, `node a.js '$HOME' 'a;b'`},
		{"a command from PATH", `"script":"npm","args":"start"`, `npm start`},
		{"a binary", `"script":"./api","interpreter":"none"`, `./api`},
		{"script with spaces goes to bash", `"script":"cd web && npm start","args":"ignored"`, `bash -c 'cd web && npm start'`},
		{"next without an extension", `"script":"node_modules/next/dist/bin/next","args":"start"`, `node node_modules/next/dist/bin/next start`},
		{"a node_modules/.bin shim", `"script":"node_modules/.bin/next"`, `node_modules/.bin/next`},
		{"cmd alias", `"cmd":"app.js"`, `node app.js`},
		{"camelCase option", `"script":"a.js","nodeArgs":["--inspect"]`, `node --inspect a.js`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := parsePM2(t, `{"apps":[{"name":"x",`+tc.app+`}]}`, PM2Options{})
			if got := res.Items()[0].Run; got != tc.want {
				t.Errorf("run = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestPM2Options(t *testing.T) {
	cases := []struct {
		name, app string
		want      []string
		notWant   string
	}{
		{"times", `"kill_timeout":1600,"min_uptime":"2m","restart_delay":"500"`,
			[]string{`graceful_stop = "1600ms"`, `healthy_after = "2m"`, `restart_delay = "500ms"`}, "PM2's default"},
		{"zero times mean the default", `"kill_timeout":0,"restart_delay":0`,
			[]string{`healthy_after = "1s"`}, "graceful_stop"},
		{"unreadable time", `"min_uptime":"soon"`, []string{"min_uptime = soon isn't a value"}, ""},
		{"backoff wins over delay", `"restart_delay":5000,"exp_backoff_restart_delay":100`,
			[]string{`restart_delay = "100ms"`, `restart_backoff = "exponential"`}, `"5s"`},
		{"other exit codes", `"stop_exit_codes":[0,3]`, []string{`restart = "on_failure"`, "stop_exit_codes 0, 3"}, ""},
		{"unmappable exit code", `"stop_exit_codes":[3]`, []string{"stop_exit_codes 3"}, "\nrestart = "},
		{"instances imply cluster", `"instances":2`, []string{"instances = 1  # TODO", "ran 2 copies", "reusePort: true", "set instances = 2."}, ""},
		{"fork instances", `"instances":2,"exec_mode":"fork"`, []string{"instances = 2\n"}, "TODO"},
		{"python can't cluster", `"instances":2,"exec_mode":"cluster","interpreter":"python3"`, []string{"instances = 2\n"}, "TODO"},
		{"one instance needs no key", `"instances":1,"exec_mode":"cluster"`, nil, "instances ="},
		{"cores minus one", `"instances":-1`, []string{"instances = 1  # TODO", "(instances = -1)"}, ""},
		{"fork on every core", `"instances":"max","exec_mode":"fork"`, []string{"instances = 1  # TODO", "instances = max counts CPU cores"}, "reusePort"},
		{"too many instances", `"instances":99,"exec_mode":"fork"`, []string{"instances = 64", "99 instances is over"}, ""},
		{"cron_restart 0 is off", `"cron_restart":0`, nil, "cron_restart"},
		{"bad cron", `"autorestart":false,"cron_restart":"soon"`, []string{"cron_restart = soon didn't parse"}, "\ncron ="},
		{"no script", `"script":""`, nil, "[services.x]"},
		{"times too long to hold", `"kill_timeout":"99999999999999999999","min_uptime":"999999999h"`,
			[]string{"kill_timeout = 99999999999999999999 isn't", "min_uptime = 999999999h isn't"}, "graceful_stop ="},
		{"a long stop raises the daemon's limit", `"kill_timeout":20000`,
			[]string{`shutdown_timeout = "20s"`, `graceful_stop = "20s"`}, ""},
		{"an unreadable user", `"uid":"a:b:c"`, []string{"uid = a:b:c isn't an account"}, "\nuser ="},
		{"run once and service keys", `"autorestart":false,"max_restarts":3`,
			[]string{"[tasks.x]", "run_on_start = true", "max_restarts only apply to a service"}, "restart_attempts"},
		{"user and group", `"uid":1000,"gid":"www-data"`, []string{`user = "1000:www-data"`}, ""},
		{"a node version", `"interpreter":"node@20.1.0"`, []string{`run = "node app.js"`, "node@20.1.0"}, ""},
		{"TypeScript", `"script":"a.ts"`, []string{`run = "bun a.ts"`, "or node when bun"}, ""},
		{"watch off says nothing", `"watch":false,"max_memory_restart":""`, nil, "watch"},
		{"memory limit", `"max_memory_restart":"1G"`, []string{`max_memory = "1gb"`}, "max_memory_restart"},
		{"memory limit in bytes", `"max_memory_restart":314572800`, []string{`max_memory = "300mb"`}, ""},
		{"memory limit too small", `"max_memory_restart":"500K"`, []string{"max_memory_restart = 500K isn't a value"}, "\nmax_memory ="},
		{"unknown keys are named", `"colour":"red","source_map_support":true`, []string{"no RunWisp equivalent for: colour, source_map_support"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := parsePM2(t, `{"name":"x","script":"app.js",`+tc.app+`}`, PM2Options{})
			if strings.Contains(tc.app, `"script"`) {
				res = parsePM2(t, `{"name":"x",`+tc.app+`}`, PM2Options{})
			}
			toml := res.TOML()
			for _, want := range tc.want {
				if !strings.Contains(toml, want) {
					t.Errorf("missing %q in\n%s", want, toml)
				}
			}
			if tc.notWant != "" && strings.Contains(toml, tc.notWant) {
				t.Errorf("unexpected %q in\n%s", tc.notWant, toml)
			}
		})
	}
}

// TestPM2DocumentShapes: a list, `apps`, package.json's `pm2` and one bare app.
func TestPM2DocumentShapes(t *testing.T) {
	const app = `{"name":"web","script":"app.js"}`
	for _, in := range []string{
		app, "[" + app + "]", `{"apps":[` + app + `]}`, `{"apps":` + app + `}`,
		`{"name":"pkg","scripts":{},"pm2":{"apps":[` + app + `]}}`, "script: app.js\nname: web\n",
	} {
		if items := parsePM2(t, in, PM2Options{}).Items(); len(items) != 1 || items[0].Name != "web" {
			t.Errorf("%s: got %+v", in, items)
		}
	}
	if res := parsePM2(t, "[]", PM2Options{}); len(res.Items()) != 0 {
		t.Errorf("an empty list should import nothing")
	}
}

func TestPM2RefusesJavaScript(t *testing.T) {
	// The file needn't exist: its name is enough, and it is never opened.
	for _, name := range []string{"ecosystem.config.js", "pm2.config.cjs", "ecosystem.config.TS"} {
		if _, err := ParsePM2Files([]string{name}, PM2Options{}); !errors.Is(err, ErrPM2JavaScript) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for _, in := range []string{"module.exports = {\n  apps: [{ script: 'app.js' }],\n};\n", "export default { apps: [] }", "module.exports = x"} {
		if _, err := ParsePM2Reader(strings.NewReader(in), PM2Options{}); !errors.Is(err, ErrPM2JavaScript) {
			t.Errorf("%q: err = %v", in, err)
		}
	}
	for _, in := range []string{`{"name":"pkg","scripts":{"start":"x"}}`, "just text", `["a"]`, "{ nope"} {
		if _, err := ParsePM2Reader(strings.NewReader(in), PM2Options{}); err == nil || errors.Is(err, ErrPM2JavaScript) {
			t.Errorf("%q: err = %v, want a plain error", in, err)
		}
	}
}

// TestPM2EcosystemPaths: PM2 starts a relative cwd where the file is, and finds a
// bare script name there before it looks in PATH.
func TestPM2EcosystemPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "ecosystem.json")
	if err := os.WriteFile(file, []byte(`{"apps":[{"script":"server"},{"name":"web","script":"a.js","cwd":"./web"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := ParsePM2Files([]string{file}, PM2Options{})
	if err != nil {
		t.Fatal(err)
	}
	toml := res.TOML()
	for _, want := range []string{
		`run = "./server"`, `working_dir = ` + tomlString(dir) + "\n", `working_dir = ` + tomlString(filepath.Join(dir, "web")),
	} {
		if !strings.Contains(toml, want) {
			t.Errorf("missing %q in\n%s", want, toml)
		}
	}
}

func pm2ListEntry(extra string) string {
	return `{"name":"api","pm_exec_path":"/srv/app.js","pm_cwd":"/srv","exec_interpreter":"node","username":"deploy","status":"online"` + extra + `}`
}

// TestPM2RootImportKeepsTheUser: a daemon that runs as root must not run the apps
// of an ordinary user as root. One that doesn't can't switch, so a note says so.
func TestPM2RootImportKeepsTheUser(t *testing.T) {
	list := "[" + pm2ListEntry("") + "]"
	if toml := parsePM2(t, list, PM2Options{Root: true}).TOML(); !strings.Contains(toml, `user = "deploy"`) {
		t.Errorf("imported as root, want user = deploy in\n%s", toml)
	}
	res := parsePM2(t, list, PM2Options{})
	if strings.Contains(res.TOML(), "user = ") {
		t.Errorf("imported as an ordinary user, want no user in\n%s", res.TOML())
	}
	if !strings.Contains(res.Notes()[0].Message, `user = "deploy"`) {
		t.Errorf("want a note naming the user, got %+v", res.Notes())
	}
}

// TestPM2InstancesMerge: a saved cluster is one entry per copy. Copies whose env
// differs (increment_var) are not the same service.
func TestPM2InstancesMerge(t *testing.T) {
	same := parsePM2(t, "["+pm2ListEntry(`,"env":{"PORT":1,"unique_id":"a"}`)+","+pm2ListEntry(`,"status":"stopped","env":{"PORT":1,"unique_id":"b"}`)+"]", PM2Options{})
	if len(same.Items()) != 1 || !strings.Contains(same.TOML(), "instances = 2") || strings.Contains(same.TOML(), "autostart = false") {
		t.Errorf("want one running service with 2 instances, got\n%s", same.TOML())
	}
	apart := parsePM2(t, "["+pm2ListEntry(`,"env":{"PORT":1}`)+","+pm2ListEntry(`,"env":{"PORT":2}`)+"]", PM2Options{})
	if len(apart.Items()) != 2 || apart.Items()[1].Name != "api-2" {
		t.Errorf("want api and api-2, got\n%s", apart.TOML())
	}
}

func TestPM2SessionEnvIsLeftOut(t *testing.T) {
	res := parsePM2(t, "["+pm2ListEntry(`,"env":{"api":"{}","HOME":"/home/deploy","SSH_TTY":"x","PM2_SERVE_PATH":"/www",`+
		`"HOSTNAME":"0.0.0.0","BASH_FUNC_which%%":"() { :; }","PATH":"/opt/node/bin"}`)+"]", PM2Options{})
	toml := res.TOML()
	want := "[services.api.env]\nHOSTNAME = \"0.0.0.0\"\nPATH = \"/opt/node/bin\"\nPM2_SERVE_PATH = \"/www\"\n"
	if !strings.Contains(toml, want) {
		t.Errorf("want\n%s\nin\n%s", want, toml)
	}
	if !strings.Contains(toml, "dropped: BASH_FUNC_which%%.") {
		t.Errorf("the variable config would reject must be named in\n%s", toml)
	}
}

func TestPM2SkipsAnAppTheConfigOwns(t *testing.T) {
	res := parsePM2(t, `{"name":"web","script":"app.js"}`, PM2Options{Existing: Owned{"web": {Kind: "service", Run: "node app.js"}}})
	if got := res.Items()[0].Status(); got != StatusSkipped {
		t.Errorf("status = %v, want skipped", got)
	}
}

const pm2EnvApp = `{"apps":[{"name":"x","script":"a.js","env":{"A":"1","NODE_ENV":"dev"},
	"env_production":{"NODE_ENV":"production"},"env_staging":{"NODE_ENV":"staging"}},{"name":"y","script":"b.js"}]}`

func TestPM2EnvBlock(t *testing.T) {
	out := parsePM2(t, pm2EnvApp, PM2Options{}).TOML()
	mustContain(t, out, `NODE_ENV = "dev"`)
	mustContain(t, out, "env_production, env_staging: PM2 uses these only with --env")
	mustContain(t, out, "--env production to include it")

	out = parsePM2(t, pm2EnvApp, PM2Options{Env: "production"}).TOML()
	mustContain(t, out, "A = \"1\"\nNODE_ENV = \"production\"")
	mustContain(t, out, "this app has no env_production, so only env was imported.")
	if strings.Contains(out, "env_staging") {
		t.Errorf("a note about blocks nobody asked for:\n%s", out)
	}

	// PM2's own list has the block merged into env already.
	res := parsePM2(t, `[`+pm2ListEntry(`,"env_production":{"NODE_ENV":"x"}`)+`]`, PM2Options{})
	if hasNoteKind(res, NotePM2Env) {
		t.Errorf("notes = %+v", allNotes(res))
	}
	if res = parsePM2(t, `[`+pm2ListEntry("")+`]`, PM2Options{Env: "production"}); !hasNoteKind(res, NotePM2Env) {
		t.Error("--env on a process list should say it changes nothing")
	}
}

func TestPM2MarkerIsNotAVariable(t *testing.T) {
	for _, marker := range []string{`{}`, `"{}"`} {
		res := parsePM2(t, `[{"name":"easy-1","pm_exec_path":"/a.js","exec_interpreter":"node","env":{"easy-1":`+marker+`,"A":"1"}}]`, PM2Options{})
		if hasNoteKind(res, NoteKeyUnreadable) || !strings.Contains(res.TOML(), `A = "1"`) {
			t.Errorf("%s: %+v", marker, allNotes(res))
		}
	}
}

func TestPM2JSONWithComments(t *testing.T) {
	res := parsePM2(t, `// apps
{ /* two */ "apps": [
	{ "name": "web", "script": "app.js", "env": { "URL": "http://x//y", "ID": 12345678901234567890, }, }, // main
	{ name: 'it', script: 'b.js', args: '/* kept */' },
] }`, PM2Options{})
	out := res.TOML()
	mustContain(t, out, `URL = "http://x//y"`)
	mustContain(t, out, `ID = "12345678901234567890"`)
	mustContain(t, out, "[services.it]")
	mustContain(t, out, `'/*' kept '*/'`)
}
