// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package demo

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// loadDemoConfig writes the embedded TOML to a temp file and loads it through
// the real config loader, exactly as the demo command does.
func loadDemoConfig(t *testing.T) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "runwisp.toml")
	if err := WriteConfig(path, true); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return cfg
}

// `demo --seed-only --config ~/runwisp.toml` must not replace ~/bin/claude.
func TestWriteConfigLeavesARealClaudeAlone(t *testing.T) {
	dir := t.TempDir()
	claude := filepath.Join(dir, "bin", "claude")
	if err := os.Mkdir(filepath.Dir(claude), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claude, []byte("real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfig(filepath.Join(dir, "runwisp.toml"), true); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(claude); err != nil || string(got) != "real" {
		t.Fatalf("bin/claude = %q, %v", got, err)
	}
}

// loadConfigTOML writes the given TOML to a temp file and loads it through the
// real config loader.
func loadConfigTOML(t *testing.T, toml string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "runwisp.toml")
	if err := os.WriteFile(path, []byte(toml), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return cfg
}

// syntheticConfig is a tiny stand-in for the real demo config with one task
// per seeding mechanic. Durations come from the scripts' own sleeps, so the
// assertions below can check them exactly; nothing here really waits.
const syntheticConfig = `
[daemon]
timezone = "UTC"

[defaults]
shell     = "/bin/bash"
keep_runs = 60
catch_up  = 1

[tasks.tick]
cron = "15 * * * *"
run  = "echo tick-start; sleep 40; sleep 2.5; echo tick-ok"

[tasks.slowpoke]
cron    = "45 * * * *"
timeout = "10m"
run     = "echo slow-start; sleep 3600; echo never-printed"

[tasks.flaky]
cron           = "15 * * * *"
retry_attempts = 1
retry_delay    = "30s"
run = '''
echo "probing"
sleep 1
echo "probe sent"
echo "boom" >&2
exit 1
'''

[tasks.deploy-thing]
manual_trigger = true
on_overlap     = "queue"
max_queued     = 1
run            = "sleep 120; echo deployed"

[tasks.export-thing]
manual_trigger = true
params = [
  { env = "ORG_ID", required = true },
  { arg = "format", choices = ["json", "csv"], default = "json" },
  { flag = "--force" },
]
run = '''
set -eu
echo "tenant=${ORG_ID}"
printf 'arg=%s\\n' '''

[tasks.analytics-export]
cron       = "*/15 * * * *"
on_overlap = "skip"
run        = "sleep 3600; echo synced"

[tasks.syncer]
cron       = "*/30 * * * *"
on_overlap = "kill"
run        = "echo sync-start; sleep 2700; echo sync-done"

[tasks.warmup]
run_on_start = true
run          = "sleep 5; echo warm"

[services.worker]
instances        = 2
restart_attempts = 2
run = '''
echo "started"
while true; do
  sleep 600
  echo "beat"
done
'''
`

func TestSeed(t *testing.T) {
	cfg := loadConfigTOML(t, syntheticConfig)
	db, err := storage.New(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	logDir := filepath.Join(t.TempDir(), "logs")
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	down, up := now.Add(-2*time.Hour), now.Add(-2*time.Hour+35*time.Minute)

	var lastFrac float64
	var lastRuns int
	n, err := seedWith(ctx, db, cfg, logDir, now, seedOptions{
		lookback:        6 * time.Hour,
		maxPerScheduled: 50,
		downtimeAgo:     2 * time.Hour,
		downtimeLen:     35 * time.Minute,
		fatalService:    "worker",
		fatalAgo:        4 * time.Hour,
		progress: func(frac float64, runs int) {
			if frac < lastFrac || frac > 1 {
				t.Errorf("progress went %v -> %v", lastFrac, frac)
			}
			lastFrac, lastRuns = frac, runs
		},
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if lastFrac < 0.999 || lastRuns != n {
		t.Errorf("progress ended at %v with %d runs, want 1 with %d", lastFrac, lastRuns, n)
	}
	all := queryAll(t, db, "")
	if n == 0 || len(all) != n {
		t.Fatalf("seeded %d runs, stored %d", n, len(all))
	}
	byTask := map[string][]model.Run{}
	for _, r := range all {
		byTask[r.TaskName] = append(byTask[r.TaskName], r)
	}
	for _, runs := range byTask {
		slices.SortFunc(runs, func(a, b model.Run) int { return a.CreatedAt.Compare(b.CreatedAt) })
	}

	t.Run("all runs are ended, backdated and carry seeded usage", func(t *testing.T) {
		for _, r := range all {
			if r.Status != model.PhaseEnded || r.EndReason == nil || r.EndedAt == nil {
				t.Fatalf("run %s (%s) not ended: %+v", r.ID, r.TaskName, r)
			}
			if r.EndedAt.After(now) {
				t.Fatalf("run %s (%s) ends %v, after now", r.ID, r.TaskName, r.EndedAt)
			}
			if r.StartedAt != nil && (r.PeakMemoryBytes == nil || *r.PeakMemoryBytes < 16<<20 || r.CPUTimeMs == nil) {
				t.Fatalf("run %s usage = %v / %v, want a seeded peak and CPU time", r.ID, r.PeakMemoryBytes, r.CPUTimeMs)
			}
		}
	})

	t.Run("a run lasts exactly as long as its script sleeps", func(t *testing.T) {
		runs := byTask["tick"]
		if len(runs) == 0 {
			t.Fatal("no tick runs")
		}
		for _, r := range runs {
			if *r.EndReason == model.ReasonMissed {
				continue
			}
			if *r.EndReason != model.ReasonSuccess {
				t.Fatalf("run %s ended %s, want succeeded", r.ID, *r.EndReason)
			}
			if r.TriggeredBy == model.TriggeredByCron && r.StartedAt.Minute() != 15 && !r.StartedAt.Equal(up) {
				t.Errorf("run %s starts %v, want minute 15 (or the catch-up at %v)", r.ID, r.StartedAt, up)
			}
			assertDuration(t, r, 42500*time.Millisecond)
			log := readLog(t, logDir, r)
			if !strings.Contains(log, "tick-start") || !strings.Contains(log, "tick-ok") {
				t.Errorf("run %s log = %q, want the script's real output", r.ID, log)
			}
		}
	})

	t.Run("a sleep past timeout ends the run timed out at the limit", func(t *testing.T) {
		timedOut := 0
		for _, r := range byTask["slowpoke"] {
			if *r.EndReason != model.ReasonTimeout {
				continue
			}
			timedOut++
			assertDuration(t, r, 10*time.Minute)
			log := readLog(t, logDir, r)
			if !strings.Contains(log, "slow-start") || strings.Contains(log, "never-printed") {
				t.Errorf("run %s log = %q, want output up to the timeout only", r.ID, log)
			}
		}
		if timedOut == 0 {
			t.Fatal("no timed-out slowpoke runs")
		}
	})

	t.Run("failures retry once after the retry delay", func(t *testing.T) {
		runs := byTask["flaky"]
		ids := map[string]model.Run{}
		for _, r := range runs {
			ids[r.ID] = r
		}
		retries := 0
		for _, r := range runs {
			if r.RetryOfRunID == nil {
				continue
			}
			retries++
			parent, ok := ids[*r.RetryOfRunID]
			if !ok || r.RetryAttempt != 1 || *r.EndReason != model.ReasonFailed {
				t.Fatalf("retry %s: parent found %v, attempt %d, reason %s", r.ID, ok, r.RetryAttempt, *r.EndReason)
			}
			if gap := r.StartedAt.Sub(*parent.EndedAt); gap != 30*time.Second {
				t.Errorf("retry %s starts %v after its parent ended, want 30s", r.ID, gap)
			}
		}
		if retries == 0 {
			t.Fatal("no retries of an always-failing task with retry_attempts = 1")
		}
	})

	t.Run("stderr lands after the stdout written before it", func(t *testing.T) {
		for _, r := range byTask["flaky"] {
			if *r.EndReason != model.ReasonFailed {
				continue // missed while the daemon was down: no log
			}
			log := readLog(t, logDir, r)
			if sent, boom := strings.Index(log, "probe sent"), strings.Index(log, "boom"); sent < 0 || boom < sent {
				t.Fatalf("run %s log out of order:\n%s", r.ID, log)
			}
		}
	})

	t.Run("on_overlap skip records skip streaks", func(t *testing.T) {
		var busyUntil time.Time
		var head string
		var real, skips int
		for _, r := range byTask["analytics-export"] {
			switch *r.EndReason {
			case model.ReasonSkipped:
				skips++
				if !r.CreatedAt.Before(busyUntil) {
					t.Fatalf("skip %s at %v outside a run (busy until %v)", r.ID, r.CreatedAt, busyUntil)
				}
				if head == "" {
					head = r.ID
				}
				if r.StreakID == nil || *r.StreakID != head {
					t.Fatalf("skip %s streak = %v, want %s", r.ID, r.StreakID, head)
				}
			default:
				head = ""
				busyUntil = *r.EndedAt
				if *r.EndReason == model.ReasonSuccess {
					real++
					assertDuration(t, r, time.Hour)
				}
			}
		}
		if real == 0 || skips == 0 {
			t.Fatalf("got %d runs and %d skips, want both", real, skips)
		}
	})

	t.Run("on_overlap queue waits for the slot, then rejects past max_queued", func(t *testing.T) {
		var queued, full int
		for _, r := range byTask["deploy-thing"] {
			switch {
			case *r.EndReason == model.ReasonQueueFull:
				full++
			case r.StartedAt != nil && r.StartedAt.After(r.CreatedAt):
				queued++
			}
		}
		if queued == 0 || full == 0 {
			t.Fatalf("got %d queued and %d queue_full runs, want both", queued, full)
		}
	})

	t.Run("on_overlap kill stops the previous run at the next fire", func(t *testing.T) {
		stopped := 0
		for _, r := range byTask["syncer"] {
			if *r.EndReason != model.ReasonStopped {
				continue
			}
			stopped++
			if end := r.EndedAt.UTC(); end.Minute()%30 != 0 || end.Second() != 0 {
				t.Errorf("run %s stopped at %v, want the next */30 fire", r.ID, end)
			}
		}
		if stopped == 0 {
			t.Fatal("no syncer run was cut short by the next fire")
		}
	})

	t.Run("the outage stops runs, records missed ticks and catches up", func(t *testing.T) {
		var missed, catchUp int
		for _, r := range byTask["tick"] {
			if *r.EndReason == model.ReasonMissed {
				missed++
				if r.CreatedAt.Before(down) || !r.CreatedAt.Before(up) {
					t.Errorf("missed row %s at %v outside the outage", r.ID, r.CreatedAt)
				}
			}
			if r.StartedAt != nil && r.StartedAt.Equal(up) {
				catchUp++
			}
		}
		if missed != 1 || catchUp != 1 {
			t.Errorf("tick: %d missed rows and %d catch-up runs, want 1 and 1", missed, catchUp)
		}
		stopped := 0
		for _, r := range all {
			if *r.EndReason == model.ReasonDaemonStopped {
				// Services also keep their last segment, cut when the live
				// daemon takes over at now; task runs still going then are left out.
				if r.EndedAt.Equal(now) && r.TaskName == "worker" {
					continue
				}
				stopped++
				if !r.EndedAt.Equal(down) {
					t.Errorf("run %s (%s) daemon_stopped at %v, want the outage start %v", r.ID, r.TaskName, r.EndedAt, down)
				}
			}
			if r.StartedAt != nil && !r.StartedAt.Before(down) && r.StartedAt.Before(up) {
				t.Errorf("run %s (%s) started at %v, inside the outage", r.ID, r.TaskName, r.StartedAt)
			}
		}
		if stopped == 0 {
			t.Error("no run was in flight when the daemon went down")
		}
		var startups int
		for _, r := range byTask["warmup"] {
			if r.TriggeredBy == model.TriggeredByStartup {
				startups++
			}
		}
		if startups != 2 {
			t.Errorf("warmup has %d startup runs, want 2 (first boot and after the outage)", startups)
		}
	})

	t.Run("services run in segments, with one FATAL episode", func(t *testing.T) {
		var inst1, failedStarts, fatal int
		for _, r := range byTask["worker"] {
			if r.InstanceIndex == 1 {
				inst1++
			}
			switch *r.EndReason {
			case model.ReasonFailed:
				failedStarts++
			case model.ReasonStartFailed:
				fatal++
			}
			if r.EndedAt.Sub(*r.StartedAt) > time.Minute && !strings.Contains(readLog(t, logDir, r), "beat") {
				t.Errorf("service run %s lasted %v without a beat line", r.ID, r.EndedAt.Sub(*r.StartedAt))
			}
		}
		if inst1 == 0 || failedStarts != 2 || fatal != 1 {
			t.Errorf("worker: %d instance-1 runs, %d failed starts, %d start_failed; want >0, 2, 1", inst1, failedStarts, fatal)
		}
	})

	t.Run("parameterised runs carry a resolved param set the command echoes", func(t *testing.T) {
		runs := byTask["export-thing"]
		if len(runs) == 0 {
			t.Fatal("no export-thing runs")
		}
		for _, r := range runs {
			org := r.Params["ORG_ID"]
			if org == "" || r.Params["format"] == "" {
				t.Fatalf("run %s params = %#v, want ORG_ID and format resolved", r.ID, r.Params)
			}
			if want := "tenant=" + org; !strings.Contains(readLog(t, logDir, r), want) {
				t.Errorf("run %s log missing %q", r.ID, want)
			}
		}
	})

	t.Run("the bell holds the notifications the history raised", func(t *testing.T) {
		rows, err := db.ListNotifications(ctx, 500, "")
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]int{}
		for _, n := range rows {
			kinds[n.Kind]++
			if n.ReadAt == nil && n.LastOccurredAt.Before(now.Add(-unreadFor)) {
				t.Errorf("notification %s (%s) from %v is unread", n.ID, n.Kind, n.LastOccurredAt)
			}
		}
		for _, k := range []string{"run.failed", "run.timeout", "run.missed", "service.fatal"} {
			if kinds[k] == 0 {
				t.Errorf("no %s notification; got %v", k, kinds)
			}
		}
		if kinds["run.succeeded"] != 0 {
			t.Errorf("successes reached the bell: %v", kinds)
		}
	})
}

// assertDuration checks a run lasted exactly want on the virtual clock.
func assertDuration(t *testing.T, r model.Run, want time.Duration) {
	t.Helper()
	if got := r.EndedAt.Sub(*r.StartedAt); got != want {
		t.Errorf("run %s (%s, %s) lasted %v, want %v", r.ID, r.TaskName, *r.EndReason, got, want)
	}
}

func readLog(t *testing.T, logDir string, r model.Run) string {
	t.Helper()
	assertFinalizedLog(t, logDir, r, 1)
	data, err := os.ReadFile(logutil.ResolveRunLogPath(logDir, r.TaskName, r.ID, r.CreatedAt))
	if err != nil {
		t.Fatalf("read log for run %s: %v", r.ID, err)
	}
	return string(data)
}

// queryAll pages through every run for a task (empty taskName = all tasks).
func queryAll(t *testing.T, db *storage.SQLiteDatabase, taskName string) []model.Run {
	t.Helper()
	var all []model.Run
	const page = 500
	for offset := 0; ; offset += page {
		runs, err := db.QueryRuns(context.Background(), storage.RunQuery{
			Filter:        model.RunFilter{TaskName: taskName},
			Limit:         page,
			Offset:        offset,
			SortField:     storage.SortColumnDefault,
			SortDirection: storage.SortDirectionDefault,
		})
		if err != nil {
			t.Fatalf("query runs: %v", err)
		}
		all = append(all, runs...)
		if len(runs) < page {
			break
		}
	}
	return all
}

// assertFinalizedLog checks the run's log file exists with a finalized .meta and
// returns its total line count.
func assertFinalizedLog(t *testing.T, logDir string, r model.Run, minLines int64) int64 {
	t.Helper()
	logPath := logutil.ResolveRunLogPath(logDir, r.TaskName, r.ID, r.CreatedAt)
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("log file missing for run %s: %v", r.ID, err)
	}
	meta := logutil.ReadLogMeta(logPath)
	if !meta.Finalized {
		t.Fatalf("log for run %s not finalized", r.ID)
	}
	total := meta.RotatedLines + meta.FinalLines
	if total < minLines {
		t.Fatalf("log for run %s has %d lines, want >= %d", r.ID, total, minLines)
	}
	return total
}

// TestSeedDemoConfig seeds the real demo over a few days: every unit must get
// history, and no script may hang the seeder (a sleep the stub can't see, a
// budget it never reaches).
func TestSeedDemoConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds the full demo")
	}
	cfg := loadDemoConfig(t)
	db, err := storage.New(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	// Pinned: the seeder's randomness derives from now, and whether a failure
	// lands in the unread window is luck, so a moving now made this flaky.
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	if _, err := seedWith(ctx, db, cfg, t.TempDir(), now, seedOptions{
		lookback:        3 * 24 * time.Hour,
		maxPerScheduled: 30,
		downtimeAgo:     9 * time.Hour,
		downtimeLen:     35 * time.Minute,
		fatalService:    defaultFatalService,
		fatalAgo:        2 * 24 * time.Hour,
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for i := range cfg.Tasks {
		task := &cfg.Tasks[i]
		frequent := strings.Contains(task.Cron, "/") || strings.HasPrefix(task.Cron, "@every")
		if task.Cron != "" && !frequent {
			continue // daily and rarer schedules may not fire in three days
		}
		if len(queryAll(t, db, task.Name)) == 0 {
			t.Errorf("%s has no seeded runs", task.Name)
		}
	}
	unread, err := db.CountUnreadNotifications(context.Background())
	if err != nil || unread == 0 {
		t.Errorf("unread notifications = %d (%v), want some", unread, err)
	}
}

func TestSeedFailsWhenLogDirIsUnusable(t *testing.T) {
	cfg := loadConfigTOML(t, syntheticConfig)
	db, err := storage.New(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(context.Background(), db, cfg, filepath.Join(blocker, "logs"), time.Now(), model.MetricsSample{}, nil); err == nil {
		t.Fatal("expected error when logDir is under a regular file")
	}
}
