// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// This file is package importer_test, not package importer, and that is
// load-bearing rather than stylistic: internal/config imports internal/importer
// (the cron loader reads crontabs through it), so an in-package test that
// imported config would make `go test ./internal/importer` fail to build with
// "import cycle not allowed in test". Every config.Load assertion about the
// importer's output lives here.
package importer_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/importer"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// goldensThatMustNotLoad names the golden files whose whole point is that the
// operator has something to fix. Everything else under testdata must load.
//
// Stated as an exception list rather than an opt-in `validate: true` flag,
// because the flag made the check silently skippable: a fixture added with
// validate off was simply never round-tripped, and "the emitted TOML loads" is
// the import command's central promise. Inverted, a new fixture is checked by
// default and a genuinely-unloadable one has to be written down here.
var goldensThatMustNotLoad = map[string]string{
	"testdata/cron/invalid.golden.toml":  "an unparseable cron expression becomes a # TODO",
	"testdata/cron/badtz.golden.toml":    "CRON_TZ names a zone RunWisp cannot load",
	"testdata/ofelia/broken.golden.toml": "an unparseable schedule and a missing command become # TODOs",
}

// TestGoldenTOMLLoadBehaviour round-trips every committed golden through
// config.Load — the same round-trip the CLI performs after an import.
//
// It reads the golden files rather than freshly-generated output on purpose: the
// golden file is what a reviewer approved and what the command promises, so it
// is the artifact whose loadability matters.
func TestGoldenTOMLLoadBehaviour(t *testing.T) {
	goldens := findGoldenTOML(t)
	if len(goldens) == 0 {
		t.Fatal("no *.golden.toml fixtures found — this test would pass by vacuum")
	}
	for _, path := range goldens {
		t.Run(path, func(t *testing.T) {
			toml, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden: %v", err)
			}
			reason, mustFail := goldensThatMustNotLoad[path]
			if mustFail {
				assertConfigDoesNotLoad(t, string(toml), reason)
				return
			}
			assertConfigLoads(t, string(toml))
		})
	}
}

// findGoldenTOML walks testdata for *.golden.toml so a new fixture is covered
// without anyone remembering to list it.
func findGoldenTOML(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".golden.toml") {
			out = append(out, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk testdata: %v", err)
	}
	return out
}

// TestExpectedFailuresStillExist guards the exception list against rot: a golden
// that gets renamed or fixed would otherwise leave a stale entry behind, and the
// next fixture to land under that name would be exempted from the load check by
// accident.
func TestExpectedFailuresStillExist(t *testing.T) {
	found := map[string]bool{}
	for _, path := range findGoldenTOML(t) {
		found[path] = true
	}
	for path := range goldensThatMustNotLoad {
		if !found[path] {
			t.Errorf("goldensThatMustNotLoad names %q, which no longer exists — drop the entry", path)
		}
	}
}

// assertConfigLoads writes the TOML where config.Load can read it and requires
// it to parse and validate.
func assertConfigLoads(t *testing.T, toml string) {
	t.Helper()
	if _, err := loadTOML(t, toml); err != nil {
		t.Fatalf("generated TOML failed to validate via config.Load: %v\n--- toml ---\n%s", err, toml)
	}
}

// assertConfigDoesNotLoad is the inverse: it proves the import flagged a real
// load failure rather than a hypothetical one. reason is echoed on failure so a
// golden that starts loading says why it was ever expected not to.
func assertConfigDoesNotLoad(t *testing.T, toml, reason string) {
	t.Helper()
	if _, err := loadTOML(t, toml); err == nil {
		t.Fatalf("expected this config NOT to load (%s)\n--- toml ---\n%s", reason, toml)
	}
}

func loadTOML(t *testing.T, toml string) (*config.Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runwisp.toml")
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}
	return config.Load(path)
}

// TestCronSubstitutionSyntaxSurvivesTheRoundTrip is the other half of the
// escaping fix, and the half only this package can assert: it proves the escape
// the importer writes is the escape config.Load unescapes, so a `${...}` in a
// crontab arrives at the daemon as the same bytes cron would have handed the
// shell.
//
// The variables are deliberately *set* to a canary. Leaving them unset would
// make an unescaped `${DB}` fail the load, which the test would notice — but it
// would notice for the wrong reason, and it would say nothing about the far worse
// case where the variable happens to exist in whatever shell launched the daemon
// and the value silently changes.
func TestCronSubstitutionSyntaxSurvivesTheRoundTrip(t *testing.T) {
	t.Setenv("DB", "LEAKED")
	t.Setenv("BAR", "LEAKED")
	t.Setenv("DEST", "LEAKED")

	const in = "FOO=${BAR}\n# nightly ${DB} dump\n0 3 * * * /bin/dump --to ${DEST}\n"
	res, err := importer.ParseCrontab(strings.NewReader(in), importer.CronOptions{})
	if err != nil {
		t.Fatalf("ParseCrontab: %v", err)
	}
	cfg, err := loadTOML(t, res.TOML())
	if err != nil {
		t.Fatalf("load: %v\n--- toml ---\n%s", err, res.TOML())
	}
	if len(cfg.Tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(cfg.Tasks))
	}
	task := cfg.Tasks[0]
	for _, tc := range []struct{ field, got, want string }{
		{"description", task.Description, "nightly ${DB} dump"},
		{"env[FOO]", task.Env["FOO"], "${BAR}"},
		{"run", task.Run, "/bin/dump --to ${DEST}"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q — cron does no ${} substitution, so neither may the import",
				tc.field, tc.got, tc.want)
		}
	}
}

// cronFixtures lists every crontab fixture with the options it should be read
// under, so a new fixture is covered by TestLiveTOMLAlwaysLoads without anyone
// remembering to add it. Discovered rather than enumerated, with the
// system-format ones named because that fact isn't in the filename.
func cronFixtures(t *testing.T) map[string]importer.CronOptions {
	t.Helper()
	system := map[string]bool{"testdata/cron/system.crontab": true}
	paths, err := filepath.Glob("testdata/cron/*.crontab")
	if err != nil {
		t.Fatalf("glob fixtures: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no crontab fixtures found — this test would pass by vacuum")
	}
	out := make(map[string]importer.CronOptions, len(paths))
	for _, p := range paths {
		p = filepath.ToSlash(p)
		out[p] = importer.CronOptions{System: system[p]}
	}
	return out
}

// skippedLive lists the rows LiveTOML left out, for failure messages that say
// which jobs aren't running and why.
func skippedLive(res *importer.Result) []importer.Item {
	var out []importer.Item
	for _, it := range res.Items() {
		if !it.LiveEligible() {
			out = append(out, it)
		}
	}
	return out
}

// TestLiveTOMLAlwaysLoads is the guard the daemon's boot depends on. `include_cron`
// renders LiveTOML and hands it to the config loader, so a crontab that produces
// TOML the loader rejects doesn't degrade one task — it takes down the whole
// reload, including every task the file has nothing to do with.
//
// It runs over *every* fixture, including `invalid` and `badtz` whose full TOML
// deliberately does not load: filtering out the jobs that can't run is exactly
// what has to make the difference.
func TestLiveTOMLAlwaysLoads(t *testing.T) {
	for path, opts := range cronFixtures(t) {
		t.Run(path, func(t *testing.T) {
			in, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			res, err := importer.ParseCrontab(strings.NewReader(string(in)), opts)
			if err != nil {
				t.Fatalf("ParseCrontab: %v", err)
			}
			live := res.LiveTOML()
			if _, err := loadTOML(t, live); err != nil {
				t.Fatalf("LiveTOML does not load: %v\n--- live toml ---\n%s\n--- skipped ---\n%+v",
					err, live, skippedLive(res))
			}
		})
	}
}

// TestImportedJobsKeepCrondFiringSemantics asserts the two firing policies where
// RunWisp's defaults differ from crond's, on every fixture and after a real load.
//
// Asserted post-load rather than against the emitted text on purpose: what matters
// is the policy the scheduler ends up with, and that is a function of both what the
// importer writes and what applyDefaults fills in. A test that only grepped the
// TOML would keep passing if `catch_up = 0` stopped surviving the round trip,
// and would say nothing if RunWisp's own default changed underneath it.
func TestImportedJobsKeepCrondFiringSemantics(t *testing.T) {
	for path, opts := range cronFixtures(t) {
		t.Run(path, func(t *testing.T) {
			in, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			res, err := importer.ParseCrontab(strings.NewReader(string(in)), opts)
			if err != nil {
				t.Fatalf("ParseCrontab: %v", err)
			}
			cfg, err := loadTOML(t, res.LiveTOML())
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if len(cfg.Tasks) == 0 {
				t.Skip("fixture emits no live tasks")
			}
			for _, task := range cfg.Tasks {
				// crond has no missed-tick concept, so a restart must not re-fire
				// yesterday's ticks. The gap is still recorded either way.
				//
				// Scheduled tasks only: a @reboot job has no ticks to miss, so the key
				// is deliberately not emitted for one and it keeps RunWisp's default.
				if task.Cron != "" && task.CatchUpValue() != 0 {
					t.Errorf("task %q: catch_up = %d, want 0 (skip) — a daemon restart would re-fire missed ticks crond dropped",
						task.Name, task.CatchUpValue())
				}
				// Deliberately queue rather than crond's unbounded overlap, but it
				// has to be the policy we chose and not one inherited by accident.
				if task.OnOverlap != model.PolicyQueue {
					t.Errorf("task %q: on_overlap = %q, want %q", task.Name, task.OnOverlap, model.PolicyQueue)
				}
			}
		})
	}
}

// TestLiveTOMLOfAWhollyUnusableCrontabIsStillValid is the degenerate case: a file
// where nothing survives the filter must render an empty-but-loadable config, not
// a syntax error and not a config with a dangling table.
func TestLiveTOMLOfAWhollyUnusableCrontabIsStillValid(t *testing.T) {
	res, err := importer.ParseCrontab(strings.NewReader("99 99 * * * /bin/bad\nnot-a-cron-line\n"),
		importer.CronOptions{})
	if err != nil {
		t.Fatalf("ParseCrontab: %v", err)
	}
	cfg, err := loadTOML(t, res.LiveTOML())
	if err != nil {
		t.Fatalf("load: %v\n--- live toml ---\n%s", err, res.LiveTOML())
	}
	if len(cfg.Tasks) != 0 {
		t.Errorf("expected no tasks, got %d", len(cfg.Tasks))
	}
	if len(skippedLive(res)) != 2 {
		t.Errorf("expected both jobs reported as skipped, got %+v", skippedLive(res))
	}
}

// TestOfeliaComposeImportLoads imports a compose file by absolute path, so the
// emitted compose_file resolves wherever the config is loaded, and requires the
// result to load: the compose_service of each job-exec is checked against it.
func TestOfeliaComposeImportLoads(t *testing.T) {
	body, err := os.ReadFile("testdata/ofelia/compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "compose.yml")
	if err := os.WriteFile(file, body, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := importer.ParseOfeliaFiles([]string{file}, importer.OfeliaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertConfigLoads(t, res.TOML())
}

// TestHostileSupervisordAndPM2ImportsLoad: whatever the source holds, the import
// writes a file that loads.
func TestHostileSupervisordAndPM2ImportsLoad(t *testing.T) {
	var vars, js strings.Builder
	for i := range 300 {
		fmt.Fprintf(&vars, "V%d=x,", i)
		fmt.Fprintf(&js, `"V%d":"x",`, i)
	}
	for _, in := range []string{
		"startretries=101\nnumprocs=9999\nstopwaitsecs=99999999999999999\nstartsecs=-1",
		"user=a:b:c\numask=7777\nstopsignal=WAT\npriority=x\nenvironment=" + vars.String(),
		"environment=1A=x,B=\"" + strings.Repeat("y", 40000) + "\",C=\"${NOPE}\",D=\"%(ENV_NOPE)s\"\ndirectory=/srv/${NOPE}/%(ENV_NOPE)s",
		"autostart=%(ENV_A)s\nautorestart=%(ENV_B)s\nuser=%(ENV_C)s\numask=%(process_num)s\nstopwaitsecs=%(ENV_D)s",
	} {
		res, err := importer.ParseSupervisordReader(strings.NewReader("[program:x]\ncommand=/bin/x 'open $\n"+in+"\n"), importer.SupervisordOptions{})
		if err != nil {
			t.Fatal(err)
		}
		assertConfigLoads(t, res.TOML())
		assertConfigLoads(t, res.StagedTOML())
	}
	for _, in := range []string{
		`"script":""`, `"script":"a","autorestart":false,"cron_restart":"so\non"`,
		`"script":"a","instances":"max","max_restarts":9999,"uid":":","name":"\n[x]"`,
		`"script":"a","kill_timeout":"99999999999999h","min_uptime":99999999999999999999,"max_memory_restart":"99999999999999999G"`,
		`"script":"a","env":{` + js.String() + `"Z":"${NOPE}"}`,
	} {
		res, err := importer.ParsePM2Reader(strings.NewReader("{"+in+"}"), importer.PM2Options{})
		if err != nil {
			t.Fatal(err)
		}
		assertConfigLoads(t, res.TOML())
	}
}

// TestLimitsMatchConfig: the importer can't import config, so it has its own copy
// of these. One past each must not load, and the clamped import must.
func TestLimitsMatchConfig(t *testing.T) {
	cfg, err := loadTOML(t, importOne(t, "startretries=99999\nnumprocs=99999\nstopwaitsecs=8"))
	if err != nil {
		t.Fatal(err)
	}
	if got := *cfg.Tasks[0].RestartAttempts; got != config.StartRetriesCap {
		t.Errorf("restart_attempts = %d, want %d", got, config.StartRetriesCap)
	}
	if got := cfg.Tasks[0].Instances; got != config.MaxServiceInstances {
		t.Errorf("instances = %d, want %d", got, config.MaxServiceInstances)
	}
	if strings.Contains(importOne(t, "stopwaitsecs=8"), "[daemon]") || config.DefaultDaemonShutdown != 8*time.Second {
		t.Error("the importer's default shutdown_timeout is out of date")
	}
}

func importOne(t *testing.T, keys string) string {
	t.Helper()
	res, err := importer.ParseSupervisordReader(strings.NewReader("[program:x]\ncommand=/bin/x\n"+keys+"\n"), importer.SupervisordOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return res.TOML()
}
