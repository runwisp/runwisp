// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package demo

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand"
	"runtime"
	"strconv"
	"time"

	cron "github.com/netresearch/go-cron"
	"github.com/oklog/ulid/v2"
	"golang.org/x/sync/errgroup"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// minRuns is the floor on how many historical runs Seed produces; plan() tops
// up below it so the demo never looks sparse.
const minRuns = 500

const (
	// defaultLookback bounds how far back runs are scattered. 30 days stays
	// inside the config's default keep_for, so boot-time retention never trims a
	// seeded row.
	defaultLookback = 30 * 24 * time.Hour

	// defaultMaxPerScheduled caps fires per scheduled task so a `*/5` probe
	// doesn't alone write thousands of files, while still leaving a dense history.
	defaultMaxPerScheduled = 180

	// defaultServiceWindow bounds a service's infinite loop (which never exits on
	// its own) so execOne captures a representative sample instead of blocking
	// forever. The demo services log their sample lines within milliseconds of
	// spawning; the window just needs headroom for shell startup under load.
	defaultServiceWindow = 400 * time.Millisecond

	// defaultServicePerInstance is how many past restart runs each service
	// instance gets.
	defaultServicePerInstance = 45
)

// seedOptions tunes the planning/execution knobs. Production uses the defaults
// (see Seed); tests pass small values so a synthetic config seeds fast.
type seedOptions struct {
	lookback           time.Duration
	maxPerScheduled    int
	serviceWindow      time.Duration
	servicePerInstance int
}

// Seed populates the database and on-disk log directory with believable
// historical runs for every task in cfg, then returns how many it created.
//
// Each command runs through the real executor under a backdated clock: captured
// output is the log, exit code is the outcome, nothing fabricated. Planning is
// single-threaded (order-sensitive); subprocess execution fans out across CPUs.
func Seed(ctx context.Context, db storage.RunRepository, cfg *config.Config, logDir string, now time.Time) (int, error) {
	return seedWith(ctx, db, cfg, logDir, now, seedOptions{
		lookback:           defaultLookback,
		maxPerScheduled:    defaultMaxPerScheduled,
		serviceWindow:      defaultServiceWindow,
		servicePerInstance: defaultServicePerInstance,
	})
}

// seedWith is Seed with explicit knobs, so tests can drive a tiny config over a
// short lookback without the full 30-day real-execution cost.
func seedWith(ctx context.Context, db storage.RunRepository, cfg *config.Config, logDir string, now time.Time, opts seedOptions) (int, error) {
	s := &seeder{db: db, cfg: cfg, logDir: logDir, now: now, opts: opts}
	return s.run(ctx)
}

// seeder owns one seeding pass: the config, target paths, the reference "now",
// and the tuning knobs.
type seeder struct {
	db     storage.RunRepository
	cfg    *config.Config
	logDir string
	now    time.Time
	opts   seedOptions
}

// run plans the primaries, executes them, then follows the genuine failures
// with honest retry runs.
func (s *seeder) run(ctx context.Context) (int, error) {
	rng := rand.New(rand.NewSource(s.now.UnixNano()))

	specs := s.plan(rng)

	// Backdate each task's "first seen" to its oldest run so the UI doesn't
	// claim every task appeared the instant the demo booted.
	firstSeen := oldestPerTask(specs)
	for i := range s.cfg.Tasks {
		name := s.cfg.Tasks[i].Name
		ts, ok := firstSeen[name]
		if !ok {
			ts = s.now
		}
		if _, err := s.db.EnsureTaskRegistered(ctx, name, ts, s.cfg.Tasks[i].StartsPaused()); err != nil {
			return 0, fmt.Errorf("register task %q: %w", name, err)
		}
	}

	// Mint backdated ULIDs single-threaded before the parallel pass: the
	// entropy reader is not safe for concurrent use, and a run's ULID embeds
	// its start so natural ULID ordering matches chronological order.
	for _, spec := range specs {
		spec.run.ID = newULID(spec.run.CreatedAt, rng)
	}
	// A skip's streak is named after its first skip, as the manager does.
	for _, spec := range specs {
		if spec.streakHead != nil {
			id := spec.streakHead.run.ID
			spec.run.StreakID = &id
		}
	}

	if err := s.runAll(ctx, specs); err != nil {
		return 0, err
	}

	// Honest retry pass: now that every primary carries a real outcome, follow
	// up the runs that genuinely failed on a retrying cron task.
	retries := s.planRetries(specs, rng)
	if err := s.runAll(ctx, retries); err != nil {
		return 0, err
	}

	return len(specs) + len(retries), nil
}

// runSpec is one planned run plus the task it executes. forceReason overrides
// the reason derived from the real run; it is non-nil only for the crashed
// fraction of service restarts, which the executor can't infer from a bounded
// sample window. fakeDuration and streakHead are set only on a faked task
// (see planFaked).
type runSpec struct {
	run          *model.Run
	task         *model.Task
	forceReason  *model.EndReason
	fakeDuration time.Duration
	streakHead   *runSpec
}

// plan builds the full set of run specs (without IDs) for every task.
func (s *seeder) plan(rng *rand.Rand) []*runSpec {
	var specs []*runSpec
	for i := range s.cfg.Tasks {
		task := &s.cfg.Tasks[i]
		switch {
		case task.Kind.IsService():
			specs = append(specs, s.planService(task, rng)...)
		case task.Cron != "":
			specs = append(specs, s.planScheduled(task, rng)...)
		default:
			specs = append(specs, s.planManual(task, rng)...)
		}
	}
	// Top up with extra manual deploy runs if a future config edit drops the
	// total below the floor, so the demo never looks sparse.
	if len(specs) < minRuns {
		if t := findTask(s.cfg, "deploy-migrate"); t != nil {
			for n := len(specs); n < minRuns; n++ {
				off := time.Duration(rng.Int63n(int64(s.opts.lookback)))
				specs = append(specs, newSpec(t, s.now.Add(-off)))
			}
		}
	}
	return specs
}

// planScheduled walks the task's cron backwards over the lookback window and
// emits one run per fire (capped), aligning history to the real schedule.
func (s *seeder) planScheduled(task *model.Task, rng *rand.Rand) []*runSpec {
	sched, err := cronspec.NewParser().Parse(task.Cron)
	if err != nil {
		return nil
	}
	loc := taskLocation(task, s.cfg)
	fires := pastFires(sched, s.now.In(loc), s.opts.lookback)

	limit := min(effectiveCap(task, s.cfg), s.opts.maxPerScheduled)
	if len(fires) > limit {
		fires = fires[len(fires)-limit:]
	}
	if faked(task) {
		return s.planFaked(task, fires, rng)
	}

	specs := make([]*runSpec, 0, len(fires))
	for _, f := range fires {
		specs = append(specs, newSpec(task, f))
	}
	return specs
}

// faked reports demo tasks too slow to replay for real: each sync runs for
// most of an hour.
func faked(task *model.Task) bool { return task.Name == "analytics-export" }

// planFaked plans a long task's history the way on_overlap = "skip" would have
// played it: each run gets a made-up 40-70 minute duration, and every fire
// that lands inside one is recorded as skipped, without running anything.
func (s *seeder) planFaked(task *model.Task, fires []time.Time, rng *rand.Rand) []*runSpec {
	var specs []*runSpec
	var busyUntil time.Time
	var head *runSpec
	for _, f := range fires {
		if f.Before(busyUntil) {
			spec := &runSpec{
				run:  &model.Run{TaskName: task.Name, CreatedAt: f, TriggeredBy: triggeredBy(task)},
				task: task,
			}
			spec.run.End(task, model.ReasonSkipped, -1, f)
			if head == nil {
				head = spec
			}
			spec.streakHead = head
			specs = append(specs, spec)
			continue
		}
		d := time.Duration(40+rng.Intn(31)) * time.Minute
		if f.Add(d).After(s.now) {
			break // still running at now: the live daemon takes over from here
		}
		spec := newSpec(task, f)
		spec.fakeDuration = d
		specs = append(specs, spec)
		busyUntil, head = f.Add(d), nil
	}
	return specs
}

// planManual scatters a handful of hand-triggered runs across recent history.
// The first few land on the canonical "5 minutes / 1 hour / 2 days ago" offsets
// the demo is meant to showcase.
func (s *seeder) planManual(task *model.Task, rng *rand.Rand) []*runSpec {
	offsets := []time.Duration{
		5 * time.Minute, 70 * time.Minute, 5 * time.Hour,
		26 * time.Hour, 2 * 24 * time.Hour, 4 * 24 * time.Hour,
	}
	count := manualCount(task)
	specs := make([]*runSpec, 0, count)
	for i := 0; i < count; i++ {
		var off time.Duration
		if i < len(offsets) {
			off = offsets[i] + time.Duration(rng.Int63n(int64(3*time.Minute)))
		} else {
			off = time.Duration(rng.Int63n(int64(s.opts.lookback)))
		}
		spec := newSpec(task, s.now.Add(-off))
		// A task that declares parameters gets a different resolved set per run,
		// so the history shows a realistic spread (and the real command, run
		// under the seeder's executor, echoes exactly those values).
		spec.run.Params = seedParams(task, rng)
		specs = append(specs, spec)
	}
	return specs
}

// demoOrgSlugs seeds believable tenant ids for parameterised demo runs.
var demoOrgSlugs = []string{"acme", "globex", "initech", "umbrella", "hooli", "wonka"}

// seedParams resolves a per-execution parameter set for a task that declares
// params, varying the supplied values run-to-run. Tasks without params get nil
// — the executor then spawns exactly as before, so zero-param tasks are
// untouched.
func seedParams(task *model.Task, rng *rand.Rand) map[string]string {
	if len(task.Parameters) == 0 {
		return nil
	}
	supplied := make(map[string]string)
	for _, p := range task.Parameters {
		if v, ok := sampleParamValue(p, rng); ok {
			supplied[p.Key] = v
		}
	}
	resolved, err := model.ResolveParamValues(task.Parameters, model.PointerValues(supplied))
	if err != nil {
		return nil
	}
	return resolved
}

// sampleParamValue picks a plausible supplied value for one parameter, or
// reports ok=false to leave it unset so the resolver falls back to the declared
// default. Required value params are always supplied.
func sampleParamValue(p model.TaskParam, rng *rand.Rand) (string, bool) {
	switch p.Kind {
	case model.ParamFlag:
		// Toggle on ~40% of the time; otherwise omit and inherit the default.
		return "true", rng.Intn(5) < 2
	case model.ParamEnv:
		return demoOrgSlugs[rng.Intn(len(demoOrgSlugs))], true
	}
	if len(p.Choices) > 0 {
		// Supply a listed choice most of the time (valid for strict and
		// allow_custom); otherwise inherit the default when one exists.
		if p.Required || p.Default == nil || rng.Intn(10) < 7 {
			return p.Choices[rng.Intn(len(p.Choices))], true
		}
		return "", false
	}
	if p.Type == model.ParamTypeNumber {
		return strconv.Itoa((rng.Intn(20) + 1) * 500), true
	}
	// Free-text value param: supply something when required, else inherit the
	// declared default.
	if p.Required {
		return p.Key + "-" + demoOrgSlugs[rng.Intn(len(demoOrgSlugs))], true
	}
	return "", false
}

// planService emits past restart runs for each instance. Services are infinite
// loops, so their terminal reason is assigned, not derived: most are clean
// cycles (Stopped, from the real cancellation), a fraction are forced Crashed.
func (s *seeder) planService(task *model.Task, rng *rand.Rand) []*runSpec {
	instances := max(task.Instances, 1)
	var specs []*runSpec
	for inst := 0; inst < instances; inst++ {
		for i := 0; i < s.opts.servicePerInstance; i++ {
			off := time.Duration(rng.Int63n(int64(s.opts.lookback)))
			spec := newSpec(task, s.now.Add(-off))
			spec.run.InstanceIndex = inst
			if rng.Intn(100) < 20 {
				spec.forceReason = model.EndReasonPtr(model.ReasonCrashed)
			}
			specs = append(specs, spec)
		}
	}
	return specs
}

// planRetries follows each genuinely-failed primary on a retrying cron task with
// one linked retry run, minting its ULID after the parent so ULID order matches
// causal order.
func (s *seeder) planRetries(primaries []*runSpec, rng *rand.Rand) []*runSpec {
	var retries []*runSpec
	for _, p := range primaries {
		if !retryEligible(p) {
			continue
		}
		start := p.run.EndedAt.Add(retryGap(p.task))
		if start.After(s.now) {
			continue // keep every seeded row backdated
		}
		retry := newSpec(p.task, start)
		retry.run.RetryAttempt = 1
		retry.run.ID = newULID(start, rng)
		parentID := p.run.ID
		retry.run.RetryOfRunID = &parentID
		retries = append(retries, retry)
	}
	return retries
}

// retryEligible reports whether a primary's real outcome warrants a seeded
// retry: a non-service cron task that allows retries and really did not succeed.
func retryEligible(p *runSpec) bool {
	return p.task.Cron != "" &&
		!p.task.Kind.IsService() &&
		p.task.RetryAttempts > 0 &&
		p.run.RetryOfRunID == nil &&
		p.run.IsRetryable()
}

// newSpec builds a running run anchored at start. EndedAt/EndReason are filled in
// by execOne once the real command has run.
func newSpec(task *model.Task, start time.Time) *runSpec {
	return &runSpec{
		run: &model.Run{
			TaskName:    task.Name,
			Status:      model.PhaseRunning,
			StartedAt:   &start,
			CreatedAt:   start,
			TriggeredBy: triggeredBy(task),
		},
		task: task,
	}
}

// runAll executes every spec through the real executor, fanning out well past
// the core count — the subprocesses spend their time in `sleep`, so a
// CPU-sized pool would sit >90% idle — then inserts each run row.
func (s *seeder) runAll(ctx context.Context, specs []*runSpec) error {
	if len(specs) == 0 {
		return nil
	}
	workers := max(8*runtime.NumCPU(), 8)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for _, spec := range specs {
		spec := spec
		g.Go(func() error { return s.execOne(gctx, spec) })
	}
	return g.Wait()
}

// execOne runs one spec's real command through the executor with a backdated
// clock, derives the terminal reason from the result, and inserts the row.
func (s *seeder) execOne(ctx context.Context, spec *runSpec) error {
	if spec.run.Status == model.PhaseEnded {
		return s.db.CreateRun(ctx, spec.run) // a skip: never executed
	}
	start := *spec.run.StartedAt
	task := spec.task
	if spec.fakeDuration > 0 {
		task = withoutSleep(task)
	}

	// Backdated, monotonic clock: captured log lines carry the historical run
	// date while still advancing in real time as the process emits them.
	var t0 time.Time
	clk := func() time.Time { return start.Add(time.Since(t0)) }

	exec := executor.New(executor.Options{
		LogDir:        s.logDir,
		HasLocalTasks: true,
		MinFreeDisk:   0,
		Clock:         clk,
	})

	runCtx, cancel := s.runContext(ctx, task)
	defer cancel()

	t0 = time.Now()
	res := exec.Execute(runCtx, task, spec.run) // writes the real log + finalized sidecars

	reason := res.EndReason()
	if spec.forceReason != nil {
		reason = *spec.forceReason
	}

	end := start.Add(time.Since(t0))
	if spec.fakeDuration > 0 {
		end = start.Add(spec.fakeDuration)
	}
	if spec.task.Kind.IsService() {
		// The captured log only spans the sample window; the row shows a fuller
		// uptime, matching how a long-lived service's rotated log looks.
		end = start.Add(serviceUptime(spec))
		if end.After(s.now) {
			end = s.now
		}
	}
	spec.run.End(spec.task, reason, res.ExitCode, end)
	spec.run.PeakMemoryBytes, spec.run.CPUTimeMs = seedUsage(spec.run.TaskName, start, end)
	spec.run.StdoutLines, spec.run.StderrLines = res.StdoutLines, res.StderrLines
	return s.db.CreateRun(ctx, spec.run)
}

// withoutSleep returns a copy of a shell task whose `sleep` is a no-op, so a
// faked run prints its real output at once instead of taking an hour.
// ponytail: the faked run's log lines all carry its start time; pace the
// backdated clock if that ever matters.
func withoutSleep(task *model.Task) *model.Task {
	sh, ok := task.ResolvedExecutionDef().(*model.ShellExecution)
	if !ok {
		return task
	}
	fast := *sh
	fast.Script = "sleep() { :; }\n" + sh.Script
	t := *task
	t.ExecutionDef = &fast
	return &t
}

// seedUsage gives a seeded run believable resource totals. The demo commands
// are sleeps and echoes whose real usage rounds to nothing, so each task gets
// a stable profile from its name (16-255 MB peak, 5-64% of one core) that
// every run jitters from its start (no rng: execOne runs in parallel).
func seedUsage(taskName string, start, end time.Time) (peakMemoryBytes, cpuTimeMs *int64) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(taskName))
	profile := int64(h.Sum32())
	jitter := int64(uint64(start.UnixNano()) % 40) // 0-39%

	peak := (16 + profile%240) << 20
	peak += peak * jitter / 100
	share := 5 + (profile>>8)%60
	cpu := end.Sub(start).Milliseconds() * share * (80 + jitter) / 10000
	return &peak, &cpu
}

// runContext bounds a run the way the manager does: non-services get
// task.Timeout, so a run that blows its budget really times out. A service's
// infinite loop is cancelled by a short sample window, which the executor
// reports as Stopped — a clean instance cycle, not a timeout.
func (s *seeder) runContext(ctx context.Context, task *model.Task) (context.Context, context.CancelFunc) {
	if task.Kind.IsService() {
		runCtx, cancel := context.WithCancel(ctx)
		timer := time.AfterFunc(s.opts.serviceWindow, cancel)
		return runCtx, func() { timer.Stop(); cancel() }
	}
	if timeout := task.TimeoutValue(); timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

// serviceUptime returns a believable uptime for a seeded service instance run.
// Derived from the run's start (no rng: execOne runs in parallel and a
// math/rand source is not safe to share); a crashed instance died early.
func serviceUptime(spec *runSpec) time.Duration {
	const base = 90 * time.Minute
	jitter := time.Duration(spec.run.StartedAt.UnixNano() % int64(base))
	d := base/2 + jitter // 45–135 min
	if spec.forceReason != nil && *spec.forceReason == model.ReasonCrashed {
		d /= 4
	}
	return d
}

// --- helpers -----------------------------------------------------------------

// pastFires returns the schedule's fire times within [now-window, now), oldest
// first. Mirrors the forward-stepping the catch-up logic uses.
func pastFires(sched cron.Schedule, now time.Time, window time.Duration) []time.Time {
	var fires []time.Time
	t := now.Add(-window)
	for {
		next := sched.Next(t)
		if !next.Before(now) {
			break
		}
		fires = append(fires, next)
		t = next
		if len(fires) > 200000 { // safety valve against a pathological schedule
			break
		}
	}
	return fires
}

func taskLocation(task *model.Task, cfg *config.Config) *time.Location {
	name := task.Timezone
	if name == "" {
		name = cfg.Scheduler.Timezone
	}
	loc, err := config.ResolveTimezone("demo", name)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

// effectiveCap is how many recent runs to keep per task, leaving headroom under
// the task's keep_runs so the live runs the daemon adds on boot don't push the
// seeded history past retention and trim it away.
func effectiveCap(task *model.Task, cfg *config.Config) int {
	keep := 0
	if task.KeepRuns != nil {
		keep = *task.KeepRuns
	}
	if keep <= 0 && cfg.Defaults.KeepRuns != nil {
		keep = *cfg.Defaults.KeepRuns
	}
	if keep <= 0 {
		keep = 60
	}
	if keep <= 14 {
		return keep // tiny caps (e.g. weekly rotate keep_runs=12): use as-is
	}
	return keep - 10
}

// triggeredBy maps a task's kind/schedule to how its runs were started.
func triggeredBy(task *model.Task) model.TriggeredBy {
	switch {
	case task.Kind.IsService():
		return model.TriggeredByService
	case task.Cron != "":
		return model.TriggeredByCron
	default:
		return model.TriggeredByUI
	}
}

func manualCount(task *model.Task) int {
	switch task.Name {
	case "reindex-search":
		return 5
	case "import-legacy-data":
		return 4
	default:
		return 12
	}
}

func retryGap(task *model.Task) time.Duration {
	if task.RetryDelayValue() > 0 {
		return task.RetryDelayValue()
	}
	return 30 * time.Second
}

// oldestPerTask finds the earliest run start per task name for backdating
// task-registration "first seen" timestamps.
func oldestPerTask(specs []*runSpec) map[string]time.Time {
	out := make(map[string]time.Time)
	for _, s := range specs {
		ts := s.run.CreatedAt
		if cur, ok := out[s.run.TaskName]; !ok || ts.Before(cur) {
			out[s.run.TaskName] = ts
		}
	}
	return out
}

func findTask(cfg *config.Config, name string) *model.Task {
	for i := range cfg.Tasks {
		if cfg.Tasks[i].Name == name {
			return &cfg.Tasks[i]
		}
	}
	return nil
}

// newULID mints a backdated ULID whose embedded timestamp is the run's start,
// so the natural ULID ordering matches chronological order.
func newULID(t time.Time, entropy io.Reader) string {
	return ulid.MustNew(ulid.Timestamp(t), entropy).String()
}
