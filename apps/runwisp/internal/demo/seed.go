// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package demo

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	cron "github.com/netresearch/go-cron"
	"github.com/oklog/ulid/v2"
	"golang.org/x/sync/errgroup"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/cronspec"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime/retry"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

const (
	// defaultLookback bounds how far back history goes. 30 days stays inside
	// the config's default keep_for, so boot-time retention never trims a
	// seeded row.
	defaultLookback = 30 * 24 * time.Hour

	// defaultMaxPerScheduled caps fires per scheduled task so a `*/5` probe
	// doesn't alone write thousands of runs, while still leaving a dense history.
	defaultMaxPerScheduled = 180

	// defaultDowntimeAgo and defaultDowntimeLen place the one simulated daemon
	// outage ("kernel upgrade reboot"): runs in flight end daemon_stopped,
	// ticks inside it are recorded as missed, then catch_up and run_on_start
	// fire when it comes back. Recent enough to sit inside the capped history
	// of the every-few-minutes tasks.
	defaultDowntimeAgo = 9 * time.Hour
	defaultDowntimeLen = 35 * time.Minute

	// defaultFatalService and defaultFatalAgo stage the one FATAL episode: a
	// bad config deploy makes the gateway crash on start until it gives up,
	// and an operator starts it again 40 minutes later.
	defaultFatalService = "realtime-gateway"
	defaultFatalAgo     = 11*24*time.Hour + 14*time.Hour

	// unboundedRun is the budget of a run nothing is set to cut short.
	unboundedRun = 24 * time.Hour
)

// Store is where Seed writes: run rows, their CPU and memory history, and
// in-app notifications.
type Store interface {
	storage.RunRepository
	SaveUsageChunks(ctx context.Context, chunks []model.UsageChunk) error
	SaveUsageHistory(ctx context.Context, w model.UsageHistoryWrite) error
	storage.NotificationRepository
}

// seedOptions tunes the simulation. Production uses the defaults (see Seed);
// tests pass a short lookback so a synthetic config seeds fast.
type seedOptions struct {
	lookback        time.Duration
	maxPerScheduled int
	downtimeAgo     time.Duration // 0 = no outage
	downtimeLen     time.Duration
	fatalService    string // service whose instance 0 has the FATAL incident
	fatalAgo        time.Duration
	progress        Progress // nil = no reporting
	// host is the machine the demo runs on, read once: the seeded machine
	// history ends where the live one picks up. Without HostMetrics: a made-up
	// machine.
	host model.MetricsSample
}

// Progress is told how far seeding has got (0..1) and how many runs it has
// written so far. It is called from the seeding goroutines, one call at a time.
type Progress func(frac float64, runs int)

// Seed fills the database, the log directory and the notification bell with a
// month of believable history for every unit in cfg and returns how many runs
// it created.
//
// Nothing is waited for. Every run executes its real script through the real
// executor, but with `sleep` swapped for a virtual clock (see sleepStub): the
// script's own pacing decides the run's duration, its output is the log, its
// exit code the outcome. Timeouts, overlaps, retries, restarts and an outage
// are then played out per task the way the daemon would have.
//
// progress, when non-nil, is called after every run written.
func Seed(ctx context.Context, db Store, cfg *config.Config, logDir string, now time.Time, host model.MetricsSample, progress Progress) (int, error) {
	return seedWith(ctx, db, cfg, logDir, now, seedOptions{
		lookback:        defaultLookback,
		maxPerScheduled: defaultMaxPerScheduled,
		downtimeAgo:     defaultDowntimeAgo,
		downtimeLen:     defaultDowntimeLen,
		fatalService:    defaultFatalService,
		fatalAgo:        defaultFatalAgo,
		progress:        progress,
		host:            host,
	})
}

func seedWith(ctx context.Context, db Store, cfg *config.Config, logDir string, now time.Time, opts seedOptions) (int, error) {
	// Scratch lives under logDir, so a demo killed mid-seed leaves it inside
	// its own temp dir rather than loose in os.TempDir.
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.MkdirTemp(logDir, ".seed-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp)
	fifo := filepath.Join(tmp, "block")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		return 0, fmt.Errorf("create seed fifo: %w", err)
	}

	s := &seeder{db: db, cfg: cfg, logDir: logDir, now: now, opts: opts, tmp: tmp, fifo: fifo, start: now.Add(-opts.lookback), cores: max(1, goruntime.NumCPU())}
	if opts.downtimeAgo > 0 {
		s.down = now.Add(-opts.downtimeAgo)
		s.up = s.down.Add(opts.downtimeLen)
	}
	return s.run(ctx)
}

// seeder owns one seeding pass.
type seeder struct {
	db     Store
	cfg    *config.Config
	logDir string
	now    time.Time
	opts   seedOptions
	tmp    string // scratch dir: per-run clock files
	fifo   string // never written: the sleep stub blocks reading it
	start  time.Time
	down   time.Time // outage window; zero when there is none
	up     time.Time
	cores  int // of this machine, which the seeded CPU is a share of

	mu      sync.Mutex
	count   int
	bell    []bellEvent
	weight  map[unit]float64 // each unit's share of the work: its trigger count
	done    map[unit]float64 // how far each unit has got, 0..1
	weights float64          // sum of weight
	ahead   float64          // sum of done × weight
	spans   map[unit][]span  // every run written, for the machine history
}

// unit is one independently simulated task or service instance.
type unit struct {
	task string
	inst int
}

func (s *seeder) run(ctx context.Context) (int, error) {
	for i := range s.cfg.Tasks {
		t := &s.cfg.Tasks[i]
		if _, err := s.db.EnsureTaskRegistered(ctx, t.Name, s.start, t.StartsPaused()); err != nil {
			return 0, fmt.Errorf("register task %q: %w", t.Name, err)
		}
	}

	// Triggers are listed up front so progress can weigh each unit by its
	// run count. A service's runs aren't known until it is played out, so it
	// weighs as much as the average task.
	g, gctx := errgroup.WithContext(ctx)
	sims := map[unit]func() error{}
	s.weight, s.done, s.spans = map[unit]float64{}, map[unit]float64{}, map[unit][]span{}
	var services []unit
	for i := range s.cfg.Tasks {
		task := &s.cfg.Tasks[i]
		if task.Kind.IsService() {
			for inst := range max(task.Instances, 1) {
				u := unit{task.Name, inst}
				services = append(services, u)
				sims[u] = func() error { return s.simulateService(gctx, task, inst, s.rng(task.Name, inst)) }
			}
			continue
		}
		u, rng := unit{task.Name, 0}, s.rng(task.Name, 0)
		triggers, err := s.taskTriggers(ctx, task, rng)
		if err != nil {
			return 0, err
		}
		s.weight[u] = float64(max(len(triggers), 1))
		s.weights += s.weight[u]
		sims[u] = func() error { return s.simulateTask(gctx, task, u, triggers, rng) }
	}
	avg := max(s.weights/float64(max(len(sims)-len(services), 1)), 1)
	for _, u := range services {
		s.weight[u] = avg
		s.weights += avg
	}
	for u, sim := range sims {
		g.Go(func() error {
			err := sim()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.advance(u, 1)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return 0, err
	}
	if err := s.seedMachineHistory(ctx); err != nil {
		return 0, err
	}
	if err := s.replayBell(ctx); err != nil {
		return 0, err
	}
	return s.count, nil
}

// advance records that unit u is frac of the way through and reports overall
// progress. Caller holds s.mu.
func (s *seeder) advance(u unit, frac float64) {
	if s.opts.progress == nil {
		return
	}
	// Added up as it grows: summing the map anew rounds differently each time, so
	// the total could go back a hair.
	if gain := frac - s.done[u]; gain > 0 {
		s.done[u] = frac
		s.ahead += gain * s.weight[u]
	}
	s.opts.progress(min(s.ahead/s.weights, 1), s.count)
}

// rng gives each simulated unit its own source: they run in parallel and a
// math/rand source is not safe to share.
func (s *seeder) rng(name string, inst int) *rand.Rand {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s/%d", name, inst)
	return rand.New(rand.NewSource(s.now.UnixNano() ^ int64(h.Sum64())))
}

// --- tasks -------------------------------------------------------------------

// trigger is one reason a task run was asked for.
type trigger struct {
	at     time.Time
	by     model.TriggeredBy
	params map[string]string
}

// simulateTask plays a task's triggers oldest-first through its overlap
// policy, executing every run that starts and following failures with retries.
func (s *seeder) simulateTask(ctx context.Context, task *model.Task, u unit, triggers []trigger, rng *rand.Rand) error {
	q := overlapState{slots: make([]time.Time, max(task.MaxConcurrentValue(), 1))}
	for i, tr := range triggers {
		s.mu.Lock()
		s.advance(u, float64(i)/float64(len(triggers)))
		s.mu.Unlock()
		slot, start, rejected := q.admit(task, tr.at)
		if rejected != "" {
			q.streak = s.recordRejected(ctx, task, tr, rejected, q.streak, rng)
			continue
		}
		q.streak = nil

		// on_overlap = "kill": the next trigger cuts this run short.
		var cut stop
		if task.OnOverlap == model.PolicyKill && i+1 < len(triggers) {
			cut = stop{after: triggers[i+1].at.Sub(start), reason: model.ReasonStopped}
		}
		end, err := s.runWithRetries(ctx, task, tr, start, cut, rng)
		if err != nil {
			return err
		}
		q.slots[slot] = end
	}
	return nil
}

// overlapState is what the run manager tracks to apply on_overlap.
type overlapState struct {
	slots   []time.Time // when each concurrency slot frees up
	waiting []time.Time // start times of queued runs
	streak  *string     // first run of the current skipped/queue_full streak
}

// admit picks the slot that frees first and says when a run triggered at at
// starts, or why the overlap policy turned it away.
func (q *overlapState) admit(task *model.Task, at time.Time) (slot int, start time.Time, rejected model.EndReason) {
	for j := range q.slots {
		if q.slots[j].Before(q.slots[slot]) {
			slot = j
		}
	}
	if !q.slots[slot].After(at) {
		return slot, at, ""
	}
	switch task.OnOverlap {
	case model.PolicySkip:
		return slot, at, model.ReasonSkipped
	case model.PolicyQueue:
		q.waiting = slices.DeleteFunc(q.waiting, func(w time.Time) bool { return !w.After(at) })
		if len(q.waiting) >= task.MaxQueuedValue() {
			return slot, at, model.ReasonQueueFull
		}
		q.waiting = append(q.waiting, q.slots[slot])
		return slot, q.slots[slot], ""
	}
	return slot, at, ""
}

// runWithRetries executes one triggered run and the retries its failures
// earn, returning when the last of them ended.
func (s *seeder) runWithRetries(ctx context.Context, task *model.Task, tr trigger, start time.Time, cut stop, rng *rand.Rand) (time.Time, error) {
	run := newRun(task, tr, start)
	run.ID = newULID(tr.at, rng)
	for {
		if err := s.execute(ctx, task, run, s.withShutdown(start, cut), nil); err != nil {
			return time.Time{}, err
		}
		if run.EndReason == nil || !retry.ShouldRetry(task, run) { // nil: dropped, still live
			return *run.EndedAt, s.reply(ctx, task, run, rng)
		}
		at := run.EndedAt.Add(retry.ComputeRetryDelay(task, run.RetryAttempt))
		if !s.running(at) {
			return *run.EndedAt, nil
		}
		next := newRun(task, trigger{at: at, by: run.TriggeredBy, params: run.Params}, at)
		next.ID = newULID(at, rng)
		next.RetryAttempt = run.RetryAttempt + 1
		next.RetryOfRunID = &run.ID
		run, start, cut = next, at, stop{}
	}
}

// reply continues the chat of an agent's run, as the operator did who read it.
func (s *seeder) reply(ctx context.Context, task *model.Task, prev *model.Run, rng *rand.Rand) error {
	at := prev.EndedAt.Add(time.Duration(20+rng.Intn(60)) * time.Minute)
	if prev.EndReason == nil || prev.AgentSession == nil || !s.running(at) || rng.Intn(3) > 0 {
		return nil
	}
	run := newRun(task, trigger{at: at, by: model.TriggeredByUI}, at)
	run.ID = newULID(at, rng)
	run.ChatID, run.AgentSession = prev.ChatID, prev.AgentSession
	run.Message = new("Can we raise the timeout until that is fixed?")
	return s.execute(ctx, task, run, s.withShutdown(at, stop{}), nil)
}

// taskTriggers lists a task's triggers in time order: cron fires (minus the
// outage, which becomes a missed row plus catch-up runs), hand triggers for
// manual and paused tasks, and run_on_start at each daemon start.
func (s *seeder) taskTriggers(ctx context.Context, task *model.Task, rng *rand.Rand) ([]trigger, error) {
	var out []trigger
	if task.Cron != "" && !task.StartsPaused() {
		fires, err := s.cronTriggers(ctx, task, rng)
		if err != nil {
			return nil, err
		}
		out = append(out, fires...)
	} else if task.ManualTrigger {
		out = append(out, s.manualTriggers(task, rng)...)
	}
	if task.RunOnStart {
		out = append(out, trigger{at: s.start, by: model.TriggeredByStartup})
		if !s.up.IsZero() {
			out = append(out, trigger{at: s.up, by: model.TriggeredByStartup})
		}
	}
	slices.SortStableFunc(out, func(a, b trigger) int { return a.at.Compare(b.at) })
	return out, nil
}

func (s *seeder) cronTriggers(ctx context.Context, task *model.Task, rng *rand.Rand) ([]trigger, error) {
	sched, err := cronspec.NewParser().Parse(task.Cron)
	if err != nil {
		return nil, nil
	}
	loc := taskLocation(task, s.cfg)
	fires := pastFires(sched, s.now.In(loc), s.opts.lookback)
	if limit := min(effectiveCap(task, s.cfg), s.opts.maxPerScheduled); len(fires) > limit {
		fires = fires[len(fires)-limit:]
	}

	var out []trigger
	var missed []time.Time
	for _, f := range fires {
		if s.inOutage(f) {
			missed = append(missed, f)
			continue
		}
		out = append(out, trigger{at: f, by: model.TriggeredByCron})
	}
	if len(missed) == 0 {
		return out, nil
	}

	// What the daemon does on the way back up: one missed row documenting the
	// gap, then up to catch_up re-runs of the most recent ticks.
	reruns := min(len(missed), task.CatchUpValue())
	last := missed[len(missed)-1]
	row := &model.Run{TaskName: task.Name, Status: model.PhasePending, TriggeredBy: model.TriggeredByCron, CreatedAt: last}
	row.ID = newULID(last, rng)
	row.End(task, model.ReasonMissed, -1, last)
	reason := runtime.MissedRunReason(len(missed), missed[0], len(missed) > reruns, reruns, false)
	if err := s.persist(ctx, task, row, reason); err != nil {
		return nil, err
	}
	for i := range reruns {
		out = append(out, trigger{at: s.up.Add(time.Duration(i) * time.Millisecond), by: model.TriggeredByCron})
	}
	return out, nil
}

// manualTriggers scatters hand-triggered runs across recent history. The first
// few land on the "5 minutes / 1 hour / 2 days ago" offsets the demo is meant
// to show, and one is a burst of three triggers seconds apart, so the overlap
// policy has something to decide.
func (s *seeder) manualTriggers(task *model.Task, rng *rand.Rand) []trigger {
	offsets := []time.Duration{
		5 * time.Minute, 70 * time.Minute, 5 * time.Hour,
		26 * time.Hour, 2 * 24 * time.Hour, 4 * 24 * time.Hour,
	}
	bys := []model.TriggeredBy{model.TriggeredByUI, model.TriggeredByUI, model.TriggeredByCLI, model.TriggeredByAPI}
	count := manualCount(task)
	var out []trigger
	for i := range count {
		off := time.Duration(rng.Int63n(int64(s.opts.lookback)))
		if i < len(offsets) && offsets[i] < s.opts.lookback {
			off = offsets[i] + time.Duration(rng.Int63n(int64(3*time.Minute)))
		}
		at := s.now.Add(-off)
		if s.inOutage(at) {
			continue
		}
		tr := trigger{at: at, by: bys[rng.Intn(len(bys))], params: seedParams(task, rng)}
		out = append(out, tr)
		if i == 3 { // an impatient double-click, then a third: overlap policy at work
			for range 2 {
				tr.at = tr.at.Add(time.Duration(8+rng.Intn(20)) * time.Second)
				tr.params = seedParams(task, rng)
				out = append(out, tr)
			}
		}
	}
	return out
}

// recordRejected persists a run the overlap policy turned away (skipped or
// queue_full) and returns the head of the streak it belongs to.
func (s *seeder) recordRejected(ctx context.Context, task *model.Task, tr trigger, reason model.EndReason, head *string, rng *rand.Rand) *string {
	run := newRun(task, tr, tr.at)
	run.ID = newULID(tr.at, rng)
	run.Status, run.StartedAt = model.PhasePending, nil
	run.End(task, reason, -1, tr.at)
	if head == nil {
		head = &run.ID
	}
	run.StreakID = head
	_ = s.persist(ctx, task, run, "")
	return head
}

func newRun(task *model.Task, tr trigger, start time.Time) *model.Run {
	return &model.Run{
		TaskName:    task.Name,
		Status:      model.PhaseRunning,
		StartedAt:   &start,
		CreatedAt:   tr.at,
		TriggeredBy: tr.by,
		Params:      tr.params,
	}
}

// --- services ----------------------------------------------------------------

// simulateService plays one service instance's month: long stretches between
// deploy restarts, the script's own rare crashes followed by a restart after
// restart_delay, an occasional unhealthy stop for a health-checked service, the
// outage, and the staged FATAL incident on opts.fatalService.
func (s *seeder) simulateService(ctx context.Context, task *model.Task, inst int, rng *rand.Rand) error {
	if !task.Autostart {
		return s.simulateOnDemandService(ctx, task, inst, rng)
	}
	incident := time.Time{}
	if task.Name == s.opts.fatalService && inst == 0 {
		incident = s.now.Add(-s.opts.fatalAgo)
	}
	t := s.start.Add(time.Duration(inst) * 3 * time.Second)
	by := model.TriggeredByService
	attempt := 0
	for s.running(t) {
		run := newServiceRun(task, inst, t, by, rng)
		if err := s.execute(ctx, task, run, s.withShutdown(t, segment(task, inst, t, incident, rng)), nil); err != nil {
			return err
		}
		end := *run.EndedAt
		by = model.TriggeredByService

		switch {
		case *run.EndReason == model.ReasonDaemonStopped:
			if !s.up.After(end) {
				return nil // the final shutdown at now
			}
			t, attempt = s.up.Add(time.Duration(inst)*3*time.Second), 0
		case !incident.IsZero() && !end.Before(incident):
			end, err := s.fatalIncident(ctx, task, inst, end, rng)
			if err != nil {
				return err
			}
			incident = time.Time{}
			t, by, attempt = end.Add(40*time.Minute), model.TriggeredByUI, 0
		default:
			attempt = crashLoopAttempt(task, run, attempt)
			t = end.Add(retry.RestartDelay(task, attempt, run.EndReason) + 400*time.Millisecond)
		}
	}
	return nil
}

// segment is how long a service instance started at t keeps running before
// the next deploy restart, a rare unhealthy stop, or the staged incident.
func segment(task *model.Task, inst int, t, incident time.Time, rng *rand.Rand) stop {
	seg := stop{after: 6*time.Hour + time.Duration(rng.Int63n(int64(66*time.Hour))), reason: model.ReasonStopped}
	if task.HealthCheck != nil && inst == 0 && rng.Intn(25) == 0 {
		seg = unhealthyStop(task, time.Duration(rng.Int63n(int64(seg.after))))
	}
	if !incident.IsZero() && t.Before(incident) && t.Add(seg.after).After(incident) {
		seg = stop{after: incident.Sub(t), reason: model.ReasonStopped}
	}
	return seg
}

// crashLoopAttempt counts consecutive crashes before healthy_after, which set
// the restart backoff; a run that stayed up resets it.
func crashLoopAttempt(task *model.Task, run *model.Run, attempt int) int {
	if run.IsFailure && run.EndedAt.Sub(*run.StartedAt) < model.OrDefault(task.HealthyAfter, config.DefaultHealthyAfter) {
		return attempt + 1
	}
	return 0
}

// fatalIncident replays a bad deploy: the instance crashes on start until it
// exhausts restart_attempts, and the last attempt is the FATAL start_failed
// row. Returns when the instance gave up.
func (s *seeder) fatalIncident(ctx context.Context, task *model.Task, inst int, at time.Time, rng *rand.Rand) (time.Time, error) {
	broken := withScript(task, `echo "[gateway] listening on :8081"
sleep 1.3
echo "[gateway] fatal: redis channel note-edits: dial tcp 10.0.4.12:6379: connect: connection refused" >&2
echo "[gateway] check REDIS_URL (deploy 2f9c1d0 changed it)" >&2
exit 1`)
	attempts := model.OrDefault(task.RestartAttempts, 10)
	t := at.Add(time.Second)
	for i := 0; ; i++ {
		run := newServiceRun(task, inst, t, model.TriggeredByService, rng)
		if err := s.execute(ctx, broken, run, stop{}, func(r *model.Run) {
			if i >= attempts {
				r.End(task, model.ReasonStartFailed, r.ExitCode, *r.EndedAt)
			}
		}); err != nil {
			return t, err
		}
		if i >= attempts {
			s.addBell(*run.EndedAt, events.Event{Type: events.EventServiceFatal, Data: events.ServiceFatalEvent{
				TaskName: task.Name, InstanceIndex: inst, Attempts: attempts + 1, LastExitCode: run.ExitCode,
			}})
			return *run.EndedAt, nil
		}
		t = run.EndedAt.Add(retry.RestartDelay(task, i+1, run.EndReason))
	}
}

// simulateOnDemandService gives a service that boots stopped a few stretches
// where support started it by hand and stopped it again afterwards.
func (s *seeder) simulateOnDemandService(ctx context.Context, task *model.Task, inst int, rng *rand.Rand) error {
	for _, ago := range []time.Duration{19 * 24 * time.Hour, 8 * 24 * time.Hour, 2 * 24 * time.Hour} {
		at := s.now.Add(-ago - time.Duration(rng.Int63n(int64(10*time.Hour))))
		if at.Before(s.start) || s.inOutage(at) {
			continue
		}
		run := newServiceRun(task, inst, at, model.TriggeredByUI, rng)
		seg := stop{after: time.Hour + time.Duration(rng.Int63n(int64(2*time.Hour))), reason: model.ReasonStopped}
		if err := s.execute(ctx, task, run, s.withShutdown(at, seg), nil); err != nil {
			return err
		}
	}
	return nil
}

func newServiceRun(task *model.Task, inst int, at time.Time, by model.TriggeredBy, rng *rand.Rand) *model.Run {
	run := newRun(task, trigger{at: at, by: by}, at)
	run.InstanceIndex = inst
	run.ID = newULID(at, rng)
	return run
}

// unhealthyStop is how the health watcher (internal/runtime/health) ends an
// instance whose probe keeps failing, with the log lines it writes.
func unhealthyStop(task *model.Task, after time.Duration) stop {
	checks := task.HealthCheck.RetryAttempts + 1
	notes := make([]string, 0, checks+1)
	for i := 1; i <= checks; i++ {
		notes = append(notes, fmt.Sprintf("health check failed (%d/%d): timed out after %s", i, checks, task.HealthCheck.TimeoutValue()))
	}
	notes = append(notes, fmt.Sprintf("health check failed %d times in a row; stopping the instance as unhealthy", checks))
	return stop{after: after, reason: model.ReasonUnhealthy, notes: notes}
}

// --- execution ---------------------------------------------------------------

// stop is an end the seeder imposes on a run: once the script's virtual clock
// reaches after, notes go to the log and the run is killed with reason. A zero
// stop lets the run end on its own.
type stop struct {
	after  time.Duration
	reason model.EndReason
	notes  []string
	live   bool // cut by the final shutdown at now: the live daemon takes over
}

// withShutdown caps a run starting at start at the next daemon shutdown: the
// outage, or the final one at now, when the live demo daemon takes over.
func (s *seeder) withShutdown(start time.Time, st stop) stop {
	shutdown := s.now
	if !s.down.IsZero() && start.Before(s.down) {
		shutdown = s.down
	}
	if d := shutdown.Sub(start); st.reason == "" || d < st.after {
		return stop{after: d, reason: model.ReasonDaemonStopped, live: shutdown.Equal(s.now)}
	}
	return st
}

func (s *seeder) running(t time.Time) bool { return t.Before(s.now) && !s.inOutage(t) }

func (s *seeder) inOutage(t time.Time) bool {
	return !s.down.IsZero() && !t.Before(s.down) && t.Before(s.up)
}

// execute runs one run's real script under the virtual clock, ends it the way
// the executor reports (or st imposes), lets adjust relabel it, and persists it.
func (s *seeder) execute(ctx context.Context, task *model.Task, run *model.Run, st stop, adjust func(*model.Run)) error {
	start := *run.StartedAt
	st = withTimeout(task, st)
	// The script's clock counts whole milliseconds.
	budget := st.after.Truncate(time.Millisecond)
	if st.reason == "" {
		budget = unboundedRun
	}

	clockPath := filepath.Join(s.tmp, run.ID)
	if err := os.WriteFile(clockPath, []byte("0"), 0o600); err != nil {
		return err
	}
	defer os.Remove(clockPath)
	var last atomic.Int64 // what counts while the script rewrites the file, which empties it first
	virtual := func() time.Duration {
		b, _ := os.ReadFile(clockPath)
		if ms, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			last.Store(ms)
		}
		return time.Duration(last.Load()) * time.Millisecond
	}
	clk := func() time.Time { return start.Add(virtual()) }

	exec := executor.New(executor.Options{LogDir: s.logDir, HasLocalTasks: true, Clock: clk})
	exec.SetRunWatcher(budgetWatcher(st, budget, virtual))
	exec.SetAgentHooks(executor.AgentHooks{
		Session: func(_, session string) {
			if session != "" {
				run.ChatID, run.AgentSession = new(model.OrDefault(run.ChatID, run.ID)), &session
			}
		},
		Waiting: func(string, string) {},
	})

	res := exec.Execute(ctx, s.stubbed(task, start, budget, clockPath), run)
	end := clk()
	if st.live && !task.Kind.IsService() && res.EndReason() == model.ReasonDaemonStopped {
		// Still running when the demo daemon starts: leave it out rather than
		// show a run the live daemon never had. Its log goes with it.
		run.EndedAt = &end
		return os.Remove(logutil.ResolveRunLogPath(s.logDir, run.TaskName, run.ID, run.CreatedAt))
	}
	run.End(task, res.EndReason(), res.ExitCode, end)
	run.OutputMatched = res.OutputMatched
	run.IsFailure = task.IsFailureReason(*run.EndReason, run.ExitCode, run.OutputMatched)
	run.StdoutLines, run.StderrLines = res.StdoutLines, res.StderrLines
	if adjust != nil {
		adjust(run)
	}
	run.PeakMemoryBytes, run.CPUTimeMs = seedUsage(run.TaskName, start, end)
	if err := s.persist(ctx, task, run, ""); err != nil {
		return err
	}
	s.mu.Lock()
	u := unit{run.TaskName, run.InstanceIndex}
	s.spans[u] = append(s.spans[u], span{start, end, float64(*run.CPUTimeMs) / float64(max(1, end.Sub(start).Milliseconds())) * 100 / float64(s.cores), *run.PeakMemoryBytes})
	s.mu.Unlock()
	return s.db.SaveUsageChunks(ctx, procstat.Synthesize(run.ID, start, end, s.cores, seedUsageShape(*run.PeakMemoryBytes, *run.CPUTimeMs, start, end, s.cores)))
}

// apply writes st's notes to the run's log and kills it with st's reason.
func (st stop) apply(ctl executor.RunControl) {
	for _, n := range st.notes {
		ctl.Annotate(n)
	}
	ctl.Kill(st.reason)
}

// withTimeout caps st at the task's timeout when that comes first.
func withTimeout(task *model.Task, st stop) stop {
	if timeout := task.TimeoutValue(); timeout > 0 && !task.Kind.IsService() && (st.reason == "" || timeout < st.after) {
		return stop{after: timeout, reason: model.ReasonTimeout}
	}
	return st
}

// budgetWatcher follows a run's virtual clock: it notes a health-checked
// instance turning healthy and kills the run with st once budget is spent.
func budgetWatcher(st stop, budget time.Duration, virtual func() time.Duration) executor.RunWatcher {
	return func(wctx context.Context, task *model.Task, _ *model.Run, ctl executor.RunControl) {
		ticker := time.NewTicker(2 * time.Millisecond) // ponytail: polls the clock file; a pipe would wake exactly
		defer ticker.Stop()
		healthy := task.HealthCheck == nil
		for {
			select {
			case <-wctx.Done():
				return
			case <-ticker.C:
			}
			v := virtual()
			if !healthy && v >= 5*time.Second {
				healthy = true
				ctl.Annotate("health check passed; the instance is healthy")
			}
			if st.reason != "" && v >= budget {
				st.apply(ctl)
				return
			}
		}
	}
}

// sleepStub replaces `sleep` for a seeded run: instead of waiting it advances
// the run's virtual clock (the file in $DEMO_SEED_CLOCK, read by the seeder)
// and SECONDS. Once the clock reaches $DEMO_SEED_BUDGET_MS it stops there and
// blocks on a fifo nobody writes, so the seeder's kill lands where the run
// would really have been stopped; any later sleep (in a TERM trap) is a no-op.
// `date` reports the run's virtual wall clock. Bash 3.2 compatible.
const sleepStub = `__rw_ms=0
__rw_done=
sleep() {
  if [ -n "$__rw_done" ]; then return 0; fi
  local s="${1%s}" i f
  case $s in *.*) i=${s%%.*}; f=${s#*.}000 ;; *) i=$s; f=000 ;; esac
  f=${f:0:3}
  __rw_ms=$(( __rw_ms + 10#${i:-0} * 1000 + 10#$f ))
  if [ "$__rw_ms" -ge "$DEMO_SEED_BUDGET_MS" ]; then
    __rw_ms=$DEMO_SEED_BUDGET_MS
    __rw_done=1
  fi
  SECONDS=$(( __rw_ms / 1000 ))
  builtin echo "$__rw_ms" > "$DEMO_SEED_CLOCK"
  if [ -n "$__rw_done" ]; then
    read -r __rw_x <> "$DEMO_SEED_FIFO"
    exit 143
  fi
}
`

// settleStub keeps a failure's stderr after the stdout that led up to it.
// stdout and stderr are read by separate goroutines, so output written with no
// real time between it lands in the log in either order. echo and printf note
// which stream they write to (fd 1 and 2 are the same pipe under >&2) and wait
// 1s for real (enough for a loaded CI runner) when it differs from the last
// write, letting the readers drain what came before. Stderr only shows up in
// failure branches, so this costs a few seconds per seed, not one per sleep.
const settleStub = `__rw_stream=1
__rw_write() {
  local s=1
  [ /dev/fd/1 -ef /dev/fd/2 ] && s=2
  if [ "$s" != "$__rw_stream" ]; then command sleep 1; fi
  __rw_stream=$s
}
echo() { __rw_write; builtin echo "$@"; }
printf() { [ "$1" = -v ] || __rw_write; builtin printf "$@"; }
`

// dateStub pins `date` to the run's virtual wall clock; GNU and BSD date spell
// "this epoch second" differently.
func dateStub() string {
	flag := `-d "@$(( DEMO_SEED_EPOCH + __rw_ms / 1000 ))"`
	if goruntime.GOOS == "darwin" {
		flag = `-r "$(( DEMO_SEED_EPOCH + __rw_ms / 1000 ))"`
	}
	return "date() { command date " + flag + ` "$@"; }` + "\n"
}

// stubbed returns a copy of task whose script runs under sleepStub and dateStub.
// The copy only lives for this run; the loaded config is never touched.
func (s *seeder) stubbed(task *model.Task, start time.Time, budget time.Duration, clockPath string) *model.Task {
	sh, ok := task.ResolvedExecutionDef().(*model.ShellExecution)
	if !ok {
		return task
	}
	stub := sleepStub + dateStub()
	if strings.Contains(sh.Script, ">&2") {
		stub += settleStub
	}
	t := withScript(task, stub+sh.Script)
	t.Env = make(map[string]string, len(task.Env)+4)
	for k, v := range task.Env {
		t.Env[k] = v
	}
	t.Env["DEMO_SEED_CLOCK"] = clockPath
	t.Env["DEMO_SEED_FIFO"] = s.fifo
	t.Env["DEMO_SEED_BUDGET_MS"] = strconv.FormatInt(budget.Milliseconds(), 10)
	t.Env["DEMO_SEED_EPOCH"] = strconv.FormatInt(start.Unix(), 10)
	return t
}

// withScript returns a copy of a shell task running script instead.
func withScript(task *model.Task, script string) *model.Task {
	sh, ok := task.ResolvedExecutionDef().(*model.ShellExecution)
	if !ok {
		return task
	}
	fast := *sh
	fast.Script = script
	t := *task
	t.ExecutionDef = &fast
	return &t
}

// persist writes a finished run and queues the bell events it would have
// raised: its terminal event, and long_running when it outlived warn_after.
func (s *seeder) persist(ctx context.Context, task *model.Task, run *model.Run, errText string) error {
	if err := s.db.CreateRun(ctx, run); err != nil {
		return err
	}
	snapshot := *run
	logPath := ""
	if run.StartedAt != nil {
		logPath = logutil.ResolveRunLogPath(s.logDir, run.TaskName, run.ID, run.CreatedAt)
	}
	typ := events.EventRunFailed
	if *run.EndReason == model.ReasonSuccess {
		typ = events.EventRunCompleted
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	if task.Kind.IsService() {
		s.advance(unit{run.TaskName, run.InstanceIndex}, float64(run.CreatedAt.Sub(s.start))/float64(s.now.Sub(s.start)))
	}
	s.bell = append(s.bell, bellEvent{at: *run.EndedAt, ev: events.Event{Type: typ, Timestamp: *run.EndedAt, Data: events.RunEvent{Run: &snapshot, LogPath: logPath, Error: errText}}})
	if warn := model.OrDefault(task.WarnAfter, 0); warn > 0 && run.StartedAt != nil && run.EndedAt.Sub(*run.StartedAt) > warn {
		live := snapshot
		live.Status, live.EndReason, live.EndedAt, live.IsFailure = model.PhaseRunning, nil, nil, false
		at := run.StartedAt.Add(warn)
		s.bell = append(s.bell, bellEvent{at: at, ev: events.Event{Type: events.EventRunLongRunning, Timestamp: at, Data: events.RunEvent{Run: &live, LogPath: logPath}}})
	}
	return nil
}

// seedUsage gives a seeded run believable resource totals. Each task gets a
// stable profile from its name (16-255 MB peak, 5-64% of one core) that every
// run jitters from its start (no rng: units are simulated in parallel).
func seedUsage(taskName string, start, end time.Time) (peakMemoryBytes, cpuTimeMs *int64) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(taskName))
	profile := int64(h.Sum32())
	peak, share := (16+profile%240)<<20, 5+(profile>>8)%60
	jitter := int64(uint64(start.UnixNano()) % 40) // 0-39%
	peak += peak * jitter / 100
	cpu := end.Sub(start).Milliseconds() * share * (80 + jitter) / 10000
	return &peak, &cpu
}

// span is one seeded run as the machine history sees it.
type span struct {
	start, end time.Time
	cpu        float64 // average, as a percentage of the whole machine
	peak       int64
}

// seedMachineHistory gives the demo a month of machine history while it was up,
// built from the seeded runs: each task while it ran, services busier in office
// hours, the FATAL service's memory creeping up until it restarts, RunWisp
// itself, and the rest of the machine around them.
func (s *seeder) seedMachineHistory(ctx context.Context) error {
	type load = func(from, to time.Time) (float64, int64)
	type layer struct {
		key string
		at  load
	}
	var layers []layer
	for i := range s.cfg.Tasks {
		task := &s.cfg.Tasks[i]
		if at := s.taskLoad(task); at != nil {
			layers = append(layers, layer{task.Name, at})
		}
	}
	selfSeed := seedOf(procstat.SelfSeries)
	self := func(from, _ time.Time) (float64, int64) {
		return 0.6 / float64(s.cores) * (1 + 0.4*wobble(selfSeed, from, 5*time.Minute)), int64(46 << 20 * (1 + 0.05*wobble(selfSeed, from, 2*time.Hour)))
	}
	parts := []load{self}
	for _, l := range layers {
		parts = append(parts, l.at)
	}

	// The rest of the machine: what the real one uses beyond the tasks now, so
	// the seeded history meets the live one, but never more than a quarter of it.
	cores := float64(s.cores)
	restCPU, restMem, memTotal := 40.0/cores, float64(1800<<20), int64(math.MaxInt64)
	if s.opts.host.HostMetrics {
		var cpu, mem float64
		for _, at := range parts {
			c, m := at(s.now.Add(-time.Minute), s.now)
			cpu, mem = cpu+c, mem+float64(m)
		}
		restCPU = min(25, max(5/cores, s.opts.host.CPUUsage-cpu)) / (0.6 + 0.4*traffic(s.now))
		restMem = max(200<<20, float64(s.opts.host.MemUsed)-mem)
		memTotal = int64(s.opts.host.MemTotal)
	}
	hostSeed := seedOf(procstat.HostSeries)
	host := func(from, to time.Time) (float64, int64) {
		// Now and then something else on the machine takes a good share of it.
		burst := max(0, wobble(hostSeed+1, from, 40*time.Minute)-0.75) / 0.25 * 30
		cpu := restCPU*(0.6+0.4*traffic(from))*(1+0.3*wobble(hostSeed, from, 20*time.Minute)) + burst
		mem := restMem * (1 + 0.04*wobble(hostSeed, from, 6*time.Hour) + 0.01*wobble(hostSeed, from, 10*time.Minute))
		for _, at := range parts {
			c, m := at(from, to)
			cpu, mem = cpu+c, mem+float64(m)
		}
		return min(cpu, 100), min(int64(mem), memTotal)
	}
	layers = append(layers, layer{procstat.HostSeries, host}, layer{procstat.SelfSeries, self})

	spans := [][2]time.Time{{s.start, s.now}}
	if !s.down.IsZero() {
		spans = [][2]time.Time{{s.start, s.down}, {s.up, s.now}}
	}
	var chunks []model.UsageChunk
	for _, l := range layers {
		for _, sp := range spans {
			chunks = append(chunks, procstat.SynthesizeHistory(l.key, sp[0], sp[1], s.cores, l.at)...)
		}
	}
	return s.db.SaveUsageHistory(ctx, model.UsageHistoryWrite{Chunks: chunks})
}

// taskLoad is a task's CPU and memory over a bucket from its seeded runs, or nil
// when it never ran: CPU by how much of the bucket each run covers, memory the
// most any run held, summed over instances.
func (s *seeder) taskLoad(task *model.Task) func(from, to time.Time) (float64, int64) {
	var units [][]span
	var longest time.Duration
	for inst := range max(task.Instances, 1) {
		runs := s.spans[unit{task.Name, inst}]
		if len(runs) == 0 {
			continue
		}
		slices.SortFunc(runs, func(a, b span) int { return a.start.Compare(b.start) })
		for _, r := range runs {
			longest = max(longest, r.end.Sub(r.start))
		}
		units = append(units, runs)
	}
	if len(units) == 0 {
		return nil
	}
	seed := seedOf(task.Name)
	service := task.Kind.IsService()
	leaks := task.Name == s.opts.fatalService
	// shape is what run r uses at t: a service follows the traffic, and the
	// FATAL one's memory creeps up until it restarts.
	shape := func(r span, t time.Time) (cpu, mem float64) {
		cpu, mem = r.cpu*(1+0.25*wobble(seed, t, 10*time.Minute)), float64(r.peak)
		if !service {
			return cpu, mem
		}
		mem *= 0.85 + 0.05*wobble(seed, t, 3*time.Hour)
		if leaks {
			mem *= min(2.5, 1+t.Sub(r.start).Hours()/48)
		}
		return cpu * traffic(t), mem
	}
	return func(from, to time.Time) (float64, int64) {
		var cpu float64
		var mem int64
		for _, runs := range units {
			var held int64
			for _, r := range overlapping(runs, longest, from, to) {
				c, m := shape(r, maxTime(r.start, from))
				cpu += c * float64(minTime(r.end, to).Sub(maxTime(r.start, from))) / float64(to.Sub(from))
				held = max(held, int64(m))
			}
			mem += held
		}
		return cpu, mem
	}
}

// overlapping is the runs of runs (sorted by start, none longer than longest)
// that overlap from..to.
func overlapping(runs []span, longest time.Duration, from, to time.Time) []span {
	var out []span
	i, _ := slices.BinarySearchFunc(runs, to, func(r span, t time.Time) int { return r.start.Compare(t) })
	for j := i - 1; j >= 0 && runs[j].start.After(from.Add(-longest)); j-- {
		if runs[j].end.After(from) {
			out = append(out, runs[j])
		}
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// traffic is how busy the demo's users keep it at t, 0.3 to 1: quiet at night,
// busy in office hours with a dip at lunch, calmer at weekends.
func traffic(t time.Time) float64 {
	h := float64(t.Hour()) + float64(t.Minute())/60
	day := smoothstep(6.5, 9.5, h) * (1 - smoothstep(17, 23, h)) * (1 - 0.15*smoothstep(11.5, 12.5, h)*(1-smoothstep(12.5, 13.5, h)))
	if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
		day *= 0.45
	}
	return 0.3 + 0.7*day
}

func smoothstep(lo, hi, x float64) float64 {
	f := min(1, max(0, (x-lo)/(hi-lo)))
	return f * f * (3 - 2*f)
}

// wobble is smooth noise in -1..1 for seed at t, turning about once a period.
func wobble(seed uint64, t time.Time, period time.Duration) float64 {
	x := float64(t.UnixNano()) / float64(period)
	i := math.Floor(x)
	f := smoothstep(0, 1, x-i)
	a, b := hash01(seed, int64(i)), hash01(seed, int64(i)+1)
	return 2*(a+(b-a)*f) - 1
}

// hash01 is a fixed pseudo-random number in 0..1 for seed and i (splitmix64).
func hash01(seed uint64, i int64) float64 {
	z := seed + uint64(i)*0x9e3779b97f4a7c15
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return float64((z^z>>31)>>11) / (1 << 53)
}

func seedOf(name string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return h.Sum64()
}

// seedUsageShape spreads a seeded run's totals over its life: memory fills up to
// the peak over the first fifth, then breathes below it while CPU moves around
// its average.
func seedUsageShape(peak, cpuMs int64, start, end time.Time, cores int) func(age time.Duration) (float64, int64) {
	length := end.Sub(start)
	average := float64(cpuMs) / float64(max(1, length.Milliseconds())) * 100 / float64(cores)
	phase := float64(start.Unix() % 600)
	return func(age time.Duration) (float64, int64) {
		sec := age.Seconds()
		wave := math.Sin(sec/37+phase) * math.Sin(sec/11+phase) // -1..1
		filled := min(1, 0.3+0.7*float64(age)/float64(max(1, length/5)))
		return average * (1 + 0.7*wave), int64(float64(peak) * filled * (0.94 + 0.06*wave))
	}
}

// --- params ------------------------------------------------------------------

// demoOrgSlugs seeds believable tenant ids for parameterised demo runs.
var demoOrgSlugs = []string{"acme", "globex", "initech", "umbrella", "hooli", "wonka"}

// seedParams resolves a per-execution parameter set for a task that declares
// params, varying the supplied values run-to-run. Tasks without params get nil.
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
		if p.Required || p.Default == nil || rng.Intn(10) < 7 {
			return p.Choices[rng.Intn(len(p.Choices))], true
		}
		return "", false
	}
	if p.Type == model.ParamTypeNumber {
		return strconv.Itoa((rng.Intn(20) + 1) * 500), true
	}
	if p.Required {
		return p.Key + "-" + demoOrgSlugs[rng.Intn(len(demoOrgSlugs))], true
	}
	return "", false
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

// effectiveCap is how many recent fires to play per task, leaving headroom
// under the task's keep_runs so the live runs the daemon adds on boot don't
// push the seeded history past retention.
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

func manualCount(task *model.Task) int {
	switch {
	case task.Cron != "":
		return 2 // a paused schedule: a couple of hand-run test sends
	case task.Name == "reindex-search":
		return 6
	case task.Name == "import-legacy-data":
		return 6
	default:
		return 12
	}
}

// newULID mints a backdated ULID whose embedded timestamp is the run's
// creation, so natural ULID ordering matches chronological order.
func newULID(t time.Time, entropy io.Reader) string {
	return ulid.MustNew(ulid.Timestamp(t), entropy).String()
}
