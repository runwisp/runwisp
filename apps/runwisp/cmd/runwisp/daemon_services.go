// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"log/slog"
	goruntime "runtime"

	"github.com/runwisp/runwisp/apps/runwisp/internal/apphost"
	"github.com/runwisp/runwisp/apps/runwisp/internal/autostart"
	"github.com/runwisp/runwisp/apps/runwisp/internal/bootid"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/notify"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

// daemonServices holds all long-lived services created during daemon startup.
type daemonServices struct {
	DB               *storage.SQLiteDatabase
	EventBus         *events.Bus
	Executor         *executor.RoutingExecutor
	Apps             *apphost.Host
	Usage            *procstat.Sampler
	UsageHistory     *procstat.History
	TaskManager      runtime.TaskManager
	Tasks            *runtime.TaskRegistry
	Scheduler        *runtime.Scheduler
	RetentionCleaner *runtime.RetentionCleaner
	SoftDeletePurger *runtime.SoftDeletePurger
	MemoryReclaimer  *runtime.MemoryReclaimer
	DebugServer      *debugServer
	Notify           *liveNotify
	// DetectedURL is the Web UI address of the latest Web UI sign-in, the
	// notification link base when [daemon] external_url is unset.
	DetectedURL      *detectedURL
	ScheduleResult   runtime.ScheduleResult
	CrashedRuns      int64
	PendingSummary   uikit.PendingRunsSummary
	CatchUpResult    runtime.CatchUpResult
	RunOnStartResult runtime.RunOnStartResult
	// TaskShutdownTimeout is [daemon] shutdown_timeout, read at shutdown. Atomic
	// because a reload can change it from another goroutine.
	TaskShutdownTimeout atomic.Int64
	// KillOnShutdown skips every graceful stop: shutdown SIGKILLs all runs at
	// once. Set for `runwisp demo`, whose data is throwaway.
	KillOnShutdown bool
	// ServiceLaunchCancel aborts the background depends_on launcher goroutines.
	// Called at the start of graceful shutdown so a dependent still waiting on a
	// dependency doesn't start mid-teardown. Services are supervised in both
	// standalone and station mode, so this is always a real cancel.
	ServiceLaunchCancel context.CancelFunc
	// StartServices brings services up to their desired instance count. Call
	// it once, after the station bridge subscribed: a service run that starts
	// before is never reported, so the station can't open it.
	StartServices func()
	// InitWarnings holds non-fatal warnings collected during service init
	// (notify subsystem failures, scheduler start hiccups, etc.) so the
	// caller can render them inside the startup banner instead of having
	// them slog out and fragment the banner above it.
	InitWarnings []string
	// UnfinishedRuns are the ids of the runs the previous daemon left running
	// or pending, for the station client to settle (station.Client.Recover).
	UnfinishedRuns []string
	// StopStationBridge stops recording station updates; shutdown calls it
	// once the runtime drained. nil without a station client.
	StopStationBridge func()
}

// UsageChunks returns a run's CPU and memory history, live part included.
func (svc *daemonServices) UsageChunks(ctx context.Context, runID string) ([]model.UsageChunk, error) {
	return svc.Usage.Chunks(ctx, runID, svc.DB.UsageChunks)
}

// RecordUsage adds a metrics sample to the machine history, with RunWisp's own
// use and each task's, and has the run histories written right away while the
// machine is strained.
func (svc *daemonServices) RecordUsage(s model.MetricsSample) {
	if !s.HostMetrics {
		return // no host backend: the sample is the daemon's own heap
	}
	m := procstat.Machine{CPU: s.CPUBusy, Memory: int64(s.MemUsed), MemoryTotal: int64(s.MemTotal), Cores: goruntime.NumCPU()}
	svc.Usage.SetUrgent(svc.UsageHistory.Record(time.Now(), m, procstat.Self(), svc.Usage.TaskReadings()))
}

// ReadUsageHistory returns the machine history from since to until.
func (svc *daemonServices) ReadUsageHistory(ctx context.Context, since, until time.Time) (model.UsageHistory, error) {
	return svc.UsageHistory.Read(ctx, since, until, svc.DB.UsageHistory)
}

// initDaemonServices creates and wires together the core daemon services.
// db must already be open; initDaemonServices marks crashed runs and then
// builds all higher-level services on top of it.
func initDaemonServices(ctx context.Context, cfg *daemonConfig, db *storage.SQLiteDatabase, mode daemonMode, f Flags) (*daemonServices, error) {
	// initWarnings accumulates non-fatal startup hiccups so the caller can
	// render them inside the banner instead of emitting slog.Warn lines that
	// would print before the banner exists.
	var initWarnings []string
	addWarning := func(format string, args ...any) {
		initWarnings = append(initWarnings, fmt.Sprintf(format, args...))
	}

	stopOrphanedRuns(ctx, db, cfg.Config.Tasks, f.LogDir(), cfg.Config.Daemon.ShutdownTimeout)
	unfinished := unfinishedRunIDs(ctx, db)
	crashed, err := markCrashedRunsWithRetry(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("crash recovery failed; refusing to start with unresolved in-flight runs: %w", err)
	}

	eventBus := events.NewEventBus()

	usage := procstat.New()
	apps := apphost.New()
	apps.ForwardSkippedFirings(eventBus)
	exec := initExecutor(cfg.Config, eventBus, f.LogDir(), cfg.Fingerprint, usage, apps)

	taskManager, tasksMap := initTaskManager(cfg, db, exec, eventBus)
	// Usage writes are small, and the last ones come at shutdown, when the
	// queue cancels its context: a write already started must still finish.
	usage.OnFlush(func(c model.UsageChunk) {
		taskManager.Persist(func(ctx context.Context) {
			if err := db.SaveUsageChunk(context.WithoutCancel(ctx), c); err != nil {
				logPersistFailure("Failed to store run CPU and memory history", c.Series, err)
			}
		})
	})
	usageHistory := procstat.NewHistory(func(w model.UsageHistoryWrite) {
		taskManager.Persist(func(ctx context.Context) {
			if err := db.SaveUsageHistory(context.WithoutCancel(ctx), w); err != nil {
				slog.Warn("Failed to store the machine's CPU and memory history", "error", err)
			}
		})
	})
	apps.ControlServices(taskManager)
	// Single guarded owner of the live task set. Boot-only helpers below still
	// read the bare tasksMap (no reload can race them yet); long-lived readers
	// (retention, server, station snapshot) and the reconciler go through the
	// registry so a later `runwisp reload` mutation is race-free.
	tasks := runtime.NewTaskRegistry(tasksMap)

	// Health check crons without their own timezone run in the daemon zone, and
	// services run in every mode, so the manager needs it even with no
	// scheduler. Load validated the name, so this fails only on a host missing
	// its zoneinfo database.
	schedLoc, err := config.ResolveTimezone("daemon.timezone", cfg.Config.Scheduler.Timezone)
	if err != nil {
		return nil, err
	}
	taskManager.SetDaemonLocation(schedLoc)

	// Resolving a prior crash's stale run state (marking crashed runs terminal,
	// then resuming/queuing/skipping whatever was left pending) is a boot
	// invariant in every mode, not just standalone — station mode still owns the
	// same local run rows and must not leave them stuck at 'pending' forever.
	pendingSummary := resumePendingRuns(ctx, db, taskManager)

	var boot standaloneBoot
	if mode == modeStandalone {
		boot = startStandaloneScheduling(ctx, db, taskManager, tasksMap, schedLoc, &initWarnings)
	}

	// Services come up in both modes, but only once the caller calls
	// StartServices (see the field). Autostart is honored by the supervisor
	// (NewSupervisor's isStopped = !Autostart), so a non-autostart service boots
	// stopped: StartServiceInstances no-ops on a stopped supervisor.
	launchCtx, serviceLaunchCancel := context.WithCancel(ctx)

	retentionCleaner := initRetentionCleaner(cfg, db, tasks, f.LogDir(), eventBus)

	softDeletePurger := runtime.NewSoftDeletePurger(db, f.LogDir())
	softDeletePurger.Start()

	memoryReclaimer := runtime.NewMemoryReclaimer(db.ShrinkMemory)
	memoryReclaimer.Start()

	debugSrv := startDebugServer()

	detected := loadDetectedURL(ctx, db)
	notifyLive := startNotify(cfg, db, detected, eventBus, addWarning)

	if mode == modeStandalone {
		// Run catch-up now that notify is subscribed, so a missed-run gap
		// detected from persisted history raises a run.missed alert instead of
		// emitting into a bus nobody is listening on yet. Uses the anchor
		// snapshot captured before the scheduler/run_on_start could taint it.
		boot.catchUpResult = runMissedTickCatchUp(tasksMap, taskManager, boot.catchUpNow, boot.schedLoc, boot.catchUpAnchors, boot.catchUpSnapshotErrors)
	}

	svc := &daemonServices{
		DB:                  db,
		EventBus:            eventBus,
		Executor:            exec,
		Apps:                apps,
		Usage:               usage,
		UsageHistory:        usageHistory,
		TaskManager:         taskManager,
		Tasks:               tasks,
		Scheduler:           boot.scheduler,
		RetentionCleaner:    retentionCleaner,
		SoftDeletePurger:    softDeletePurger,
		MemoryReclaimer:     memoryReclaimer,
		DebugServer:         debugSrv,
		Notify:              notifyLive,
		DetectedURL:         detected,
		ScheduleResult:      boot.schedResult,
		CrashedRuns:         crashed,
		PendingSummary:      pendingSummary,
		CatchUpResult:       boot.catchUpResult,
		RunOnStartResult:    boot.runOnStartResult,
		ServiceLaunchCancel: serviceLaunchCancel,
		StartServices:       func() { startServiceInstances(launchCtx, taskManager, tasksMap) },
		UnfinishedRuns:      unfinished,
		InitWarnings:        initWarnings,
		KillOnShutdown:      f.Throwaway,
	}
	svc.TaskShutdownTimeout.Store(int64(cfg.Config.Daemon.ShutdownTimeout))
	return svc, nil
}

// standaloneBoot collects the per-boot results produced only in standalone
// mode (scheduling, pending-run resume, run_on_start, missed-tick catch-up) so
// initDaemonServices can fold them into the returned daemonServices.
type standaloneBoot struct {
	scheduler        *runtime.Scheduler
	schedLoc         *time.Location
	schedResult      runtime.ScheduleResult
	runOnStartResult runtime.RunOnStartResult
	catchUpResult    runtime.CatchUpResult
	// catchUpNow and catchUpAnchors/catchUpSnapshotErrors are captured by
	// SnapshotCatchupAnchors before the scheduler starts or run_on_start
	// fires — see the comment in startStandaloneScheduling. The deferred
	// runMissedTickCatchUp call (after notify subscribes) consumes them.
	catchUpNow            time.Time
	catchUpAnchors        map[string]time.Time
	catchUpSnapshotErrors int
}

// startStandaloneScheduling brings up the scheduler and fires run_on_start
// tasks — the standalone-only boot steps that run before notify subscribes.
// Pending-run resume happens earlier in initDaemonServices, in every mode, not
// here. It returns the collected results; non-fatal hiccups are appended to
// warnings. Service instances are launched separately by initDaemonServices in
// both modes.
func startStandaloneScheduling(ctx context.Context, db *storage.SQLiteDatabase, taskManager runtime.TaskManager, tasksMap map[string]*model.Task, schedLoc *time.Location, warnings *[]string) standaloneBoot {
	var boot standaloneBoot
	boot.schedLoc = schedLoc

	// Snapshot catch-up anchors now, before anything below can create a run
	// for this boot: scheduler.Start() can fire a live tick and
	// RunStartupTasks always creates a run for run_on_start tasks. Reading
	// "the last run" any later would pick up that boot-time run instead of
	// the real last run before the daemon went down, silently hiding the
	// downtime gap catch-up exists to detect. runMissedTickCatchUp consumes
	// this snapshot later, once notify has subscribed.
	boot.catchUpNow = time.Now()
	boot.catchUpAnchors, boot.catchUpSnapshotErrors = runtime.SnapshotCatchupAnchors(ctx, db, tasksMap, boot.catchUpNow)

	scheduler := runtime.NewScheduler(taskManager, tasksMap, schedLoc, nil)
	taskManager.SetSchedulePaused(scheduler.IsPaused)
	boot.scheduler = scheduler
	// Restore operator schedule pauses before the first tick can fire. A read
	// failure is not fatal (the daemon must boot), but it does mean paused
	// tasks will fire, so it is surfaced as a warning.
	cleared, err := scheduler.RestorePauses(ctx, db)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("Failed to restore paused schedules (paused tasks will fire): %v", err))
	}
	*warnings = append(*warnings, cleared...)
	schedResult, err := scheduler.Start()
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("Failed to start scheduler: %v", err))
	}
	boot.schedResult = schedResult

	// Fire run_on_start tasks once at boot, before notify so a boot-triggered
	// run doesn't page. Catch-up (which pages on missed runs) is deferred to
	// after notify starts so run.missed events reach a subscriber.
	runOnStartResult := runtime.RunStartupTasks(ctx, tasksMap, taskManager, db, bootid.Current(), scheduler.IsPaused)
	if runOnStartResult.Errors > 0 {
		slog.Warn("run_on_start firing completed with errors",
			"triggered", runOnStartResult.Triggered, "errors", runOnStartResult.Errors)
	} else if runOnStartResult.Triggered > 0 {
		slog.Debug("run_on_start firing completed", "triggered", runOnStartResult.Triggered)
	}
	boot.runOnStartResult = runOnStartResult

	return boot
}

// startNotify initializes the notify subsystem and starts its service, routing
// an init failure to a warning (non-fatal: the daemon must boot even when
// notify is misconfigured).
func startNotify(cfg *daemonConfig, db *storage.SQLiteDatabase, detected *detectedURL, eventBus *events.Bus, addWarning func(string, ...any)) *liveNotify {
	live := newLiveNotify()
	templates, err := readNotifyTemplates(cfg.Config.Notify, os.ReadFile)
	var svc *notify.Service
	if err == nil {
		svc, err = initNotify(cfg.Config, templates, cfg.Fingerprint, detected, live.Hub, db, eventBus, slog.Default())
	}
	if err != nil {
		addWarning("Failed to initialize notify subsystem: %v", err)
	}
	live.templates = templates
	live.swap(svc)
	return live
}

// runMissedTickCatchUp runs missed-tick catch-up and narrates the outcome via
// slog only when something went wrong; the banner already shows the triggered
// total, so default-verbosity INFO output stays uncluttered. now and anchors
// come from startStandaloneScheduling's SnapshotCatchupAnchors call, captured
// before the scheduler or run_on_start could create a run for this boot.
func runMissedTickCatchUp(tasksMap map[string]*model.Task, taskManager runtime.TaskManager, now time.Time, schedLoc *time.Location, anchors map[string]time.Time, snapshotErrors int) runtime.CatchUpResult {
	catchUpResult := runtime.RunMissedTickCatchUp(tasksMap, taskManager, now, schedLoc, anchors, snapshotErrors)
	if catchUpResult.Errors > 0 {
		slog.Warn("Missed-tick catch-up completed with errors",
			"triggered", catchUpResult.Triggered, "errors", catchUpResult.Errors)
	} else if catchUpResult.Triggered > 0 {
		slog.Debug("Missed-tick catch-up completed",
			"triggered", catchUpResult.Triggered)
	}
	return catchUpResult
}

// initExecutor builds the routing executor. sampler may be nil (one-shot CLI
// runs, which display no resource usage).
// sdk serves sdk units; nil where no app can connect (`runwisp run`).
func initExecutor(cfg *config.Config, eventBus *events.Bus, logDir, fingerprint string, sampler *procstat.Sampler, sdk executor.Backend) *executor.RoutingExecutor {
	return executor.New(executor.Options{
		LogDir:                 logDir,
		EventBus:               eventBus,
		StationDispatchEnabled: cfg.Daemon.AllowStationDispatch,
		HasLocalTasks:          len(cfg.Tasks) > 0,
		Fingerprint:            fingerprint,
		SDK:                    sdk,
		MinFreeDisk:            cfg.Storage.MinFreeSpace,
		Sampler:                sampler,
	})
}

func initTaskManager(cfg *daemonConfig, db storage.RunRepository, exec executor.Executor, eventBus *events.Bus) (runtime.TaskManager, map[string]*model.Task) {
	taskManager := runtime.NewTaskManager(exec, eventBus, time.Now)
	taskManager.BindPersistenceHook(func(ctx context.Context, run *model.Run, isNew bool) {
		var dbErr error
		if isNew {
			dbErr = db.CreateRun(ctx, run)
		} else {
			dbErr = db.UpdateRun(ctx, run)
		}
		if dbErr != nil {
			logPersistFailure("Failed to persist run", run.ID, dbErr)
		}
	})

	tasksMap := make(map[string]*model.Task)
	for i := range cfg.Config.Tasks {
		task := &cfg.Config.Tasks[i]
		tasksMap[task.Name] = task
		taskManager.UpsertTask(task)
	}

	return taskManager, tasksMap
}

// logPersistFailure reports a failed write about a run. During graceful shutdown
// the persist context is cancelled out from under in-flight runs, which is
// expected, not a real persistence failure. Demote to DEBUG so a clean Ctrl+C
// doesn't read like a database fault; genuine DB errors still surface at ERROR.
func logPersistFailure(msg, runID string, err error) {
	if errors.Is(err, context.Canceled) {
		slog.Debug("Skipped persisting run during shutdown", "id", runID)
		return
	}
	slog.Error(msg, "id", runID, "err", err)
}

func initRetentionCleaner(cfg *daemonConfig, db storage.RunRepository, tasks *runtime.TaskRegistry, logDir string, eventBus *events.Bus) *runtime.RetentionCleaner {
	maxTotalSize := cfg.Config.Storage.MaxSize
	cleaner := runtime.NewRetentionCleaner(db, tasks, time.Hour, logDir, maxTotalSize, eventBus)
	cleaner.Start()
	return cleaner
}

// graceWindow extends a dependency's healthy_after to bound how long a
// dependent waits for it at boot. A dependent that doesn't see its dep go
// healthy within dep.HealthyAfter+graceWindow starts anyway with a WARN — the
// "nothing silently fails" rule means depends_on never deadlocks boot. It is
// deliberately not a TOML key: the window is derived from the dep's own
// healthy_after so operators tune readiness in one place. That holds with a
// health_check too, where healthy_after is the deadline for its first pass.
const graceWindow = 5 * time.Second

// startServiceInstances brings every service up to its desired instance count
// at boot, honouring depends_on. Each service launches in its own goroutine
// that first waits for its direct dependencies to become healthy (bounded —
// see graceWindow), then starts its instances. Launching in the background
// keeps daemon boot non-blocking; the readiness gates, not the spawn order,
// enforce ordering. ctx is cancelled at shutdown so a dependent still waiting
// on a dependency bails instead of starting mid-teardown.
func startServiceInstances(ctx context.Context, taskManager runtime.TaskManager, tasksMap map[string]*model.Task) {
	for _, task := range orderServicesForStart(tasksMap) {
		go launchServiceWhenReady(ctx, taskManager, tasksMap, task)
	}
}

// launchServiceWhenReady blocks until every direct dependency of task is
// healthy (or its bounded window elapses), then starts the service. If ctx is
// cancelled (daemon shutting down) it returns without starting.
func launchServiceWhenReady(ctx context.Context, taskManager runtime.TaskManager, tasksMap map[string]*model.Task, task *model.Task) {
	for _, dep := range task.DependsOn {
		window := graceWindow
		if d, ok := tasksMap[dep]; ok {
			window += model.OrDefault(d.HealthyAfter, config.DefaultHealthyAfter)
		}
		depCtx, cancel := context.WithTimeout(ctx, window)
		err := taskManager.WaitServiceHealthy(depCtx, dep)
		cancel()
		if ctx.Err() != nil {
			// Daemon is shutting down — do not start anything.
			return
		}
		if err != nil {
			slog.Warn("dependency not healthy; starting dependent anyway",
				"service", task.Name, "dependency", dep, "err", err)
		}
	}
	if err := taskManager.StartServiceInstances(task.Name, model.TriggeredByService); err != nil {
		slog.Error("Failed to start service instances", "task", task.Name, "err", err)
	}
}

// orderServicesForStart returns the service tasks in deterministic spawn order:
// ascending priority, then name as a stable tiebreak. Ranging a Go map is
// randomised, so without this the goroutine spawn order (and thus which
// independent service grabs a shared port first) would differ run to run.
// Non-service tasks are dropped. depends_on ordering is enforced by the
// readiness gates in launchServiceWhenReady, not here — this only breaks ties
// between services that are independently startable.
func orderServicesForStart(tasksMap map[string]*model.Task) []*model.Task {
	services := make([]*model.Task, 0, len(tasksMap))
	for _, task := range tasksMap {
		if task.Kind.IsService() {
			services = append(services, task)
		}
	}
	slices.SortStableFunc(services, func(a, b *model.Task) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), strings.Compare(a.Name, b.Name))
	})
	return services
}

// serviceStopLayers groups services for shutdown: every service in a layer
// stops at once, and the layers run in reverse-dependency order, so a service
// stops only after everything that depends on it has. A service nothing
// depends on lands in the first layer; any other lands one layer after its
// latest dependent. Within a layer the order is deterministic (reversed
// topological start order). depends_on is validated acyclic.
func serviceStopLayers(tasksMap map[string]*model.Task) [][]*model.Task {
	order := topoStartOrder(tasksMap)
	slices.Reverse(order) // every dependent before what it depends on
	layer := make(map[string]int, len(order))
	var layers [][]*model.Task
	for _, s := range order {
		n := layer[s.Name] // final: all of s's dependents came earlier
		if n == len(layers) {
			layers = append(layers, nil)
		}
		layers[n] = append(layers[n], s)
		for _, dep := range s.DependsOn {
			layer[dep] = max(layer[dep], n+1)
		}
	}
	return layers
}

// topoStartOrder returns services so each appears after all services it depends
// on (dependencies first). DFS post-order over the priority/name-sorted roots
// gives a deterministic, dependency-respecting order; the visited set also
// guards the (validated-impossible) cyclic case.
func topoStartOrder(tasksMap map[string]*model.Task) []*model.Task {
	roots := orderServicesForStart(tasksMap)
	byName := make(map[string]*model.Task, len(roots))
	for _, s := range roots {
		byName[s.Name] = s
	}
	visited := make(map[string]bool, len(roots))
	ordered := make([]*model.Task, 0, len(roots))

	var visit func(s *model.Task)
	visit = func(s *model.Task) {
		if visited[s.Name] {
			return
		}
		visited[s.Name] = true
		for _, dep := range s.DependsOn {
			if d, ok := byName[dep]; ok {
				visit(d)
			}
		}
		ordered = append(ordered, s)
	}
	for _, s := range roots {
		visit(s)
	}
	return ordered
}

// stopOrphanedRuns stops the process groups of runs the previous daemon left
// running. A daemon killed outside a service manager (kill -9 from a shell)
// takes nothing with it: each run leads its own process group, so a job that
// isn't writing output keeps going. Left alive, it would run on next to the
// copy the next firing starts, which on_overlap can't see. Runs here are about
// to be marked crashed, so their processes go too, like under systemd's
// KillMode=mixed, but through each task's own stop ladder. The groups stop in
// parallel and each grace window is capped at limit, so boot waits at most
// that long. Each stopped run gets a line in its own log, so the run page
// shows it outlived the crash. Best effort: a failed query only skips this.
func stopOrphanedRuns(ctx context.Context, db storage.RunRepository, tasks []model.Task, logDir string, limit time.Duration) {
	runs, err := db.GetRunningRuns(ctx)
	if err != nil {
		slog.Warn("Failed to query runs left running by the previous daemon; their processes are not stopped", "err", err)
		return
	}
	byName := make(map[string]*model.Task, len(tasks))
	for i := range tasks {
		byName[tasks[i].Name] = &tasks[i]
	}
	var wg sync.WaitGroup
	for _, r := range runs {
		wg.Go(func() {
			if !executor.StopOrphanGroup(r.Pgid, r.ProcessStart, byName[r.TaskName], limit) {
				return
			}
			slog.Warn("Stopped processes left running by the previous daemon", "task", r.TaskName, "run", r.ID, "pgid", r.Pgid)
			logPath := logutil.ResolveRunLogPath(logDir, r.TaskName, r.ID, r.CreatedAt)
			msg := "RunWisp restarted after a crash and found this run still going, so it stopped the run's processes."
			if err := logutil.AppendSystemLine(logPath, time.Now(), msg); err != nil {
				slog.Warn("Failed to note the stopped processes in the run log", "run", r.ID, "err", err)
			}
		})
	}
	wg.Wait()
}

// unfinishedRunIDs lists the runs still running or pending, before boot marks
// them crashed or resumes them: the previous daemon's unfinished runs.
func unfinishedRunIDs(ctx context.Context, db storage.RunRepository) []string {
	var ids []string
	for _, list := range []func(context.Context) ([]model.Run, error){db.GetRunningRuns, db.GetPendingRuns} {
		runs, err := list(ctx)
		if err != nil {
			slog.Warn("Failed to list the previous daemon's unfinished runs; the station may not hear how they ended", "err", err)
		}
		for _, r := range runs {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// markCrashedRunsWithRetry marks crash-orphaned runs terminal, retrying a
// small bounded number of times: this runs once, synchronously, at boot, so a
// transient DB error (e.g. SQLite busy) shouldn't permanently skip crash
// recovery for the whole boot.
//
// If every attempt fails it returns an error rather than swallowing it: crash
// recovery is a boot precondition (invariant — a run in flight at crash time
// must be marked interrupted). Proceeding would leave those rows stuck at
// 'running' forever, and once the scheduler starts new runs a later sweep can
// no longer tell a genuine live run from a crash orphan — so the caller aborts
// boot, which surfaces the failure loudly instead of hiding a phantom run.
func markCrashedRunsWithRetry(ctx context.Context, db storage.RunRepository) (int64, error) {
	const maxAttempts = 3
	const retryDelay = 100 * time.Millisecond

	var crashed int64
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		crashed, err = db.MarkCrashedRuns(ctx)
		if err == nil {
			return crashed, nil
		}
		if attempt < maxAttempts {
			time.Sleep(retryDelay)
		}
	}
	return 0, fmt.Errorf("mark crashed runs after %d attempts: %w", maxAttempts, err)
}

func resumePendingRuns(ctx context.Context, db storage.RunRepository, taskManager runtime.TaskManager) uikit.PendingRunsSummary {
	pendingRuns, err := db.GetPendingRuns(ctx)
	if err != nil {
		slog.Warn("Failed to query pending runs", "err", err)
		return uikit.PendingRunsSummary{}
	}
	if len(pendingRuns) == 0 {
		return uikit.PendingRunsSummary{}
	}

	pr := taskManager.LoadPendingRuns(pendingRuns)
	return uikit.PendingRunsSummary{
		Total:   len(pendingRuns),
		Resumed: pr.Resumed,
		Queued:  pr.Queued,
		Skipped: pr.Skipped,
		Failed:  pr.Failed,
	}
}

// buildDaemonInfo assembles static identity and capability info for the API.
// configLoadedAt is when the boot path snapshotted runwisp.toml; the dynamic
// config_stale flag is injected per request by the server, not stored here.
func buildDaemonInfo(cfg *daemonConfig, svc *daemonServices, configLoadedAt time.Time, port int) *model.DaemonInfo {
	tasks, capInfos := liveTaskInfo(svc)

	var stationURL string
	if cfg.StationConfig.Enabled {
		stationURL = cfg.StationConfig.RunnerURL("")
	}

	return &model.DaemonInfo{
		Version:          version.Version,
		Name:             cfg.Config.Daemon.Name,
		Fingerprint:      cfg.Fingerprint,
		Port:             port,
		ExternalURL:      cfg.Config.Daemon.ExternalURL,
		StationEnabled:   cfg.StationConfig.Enabled,
		StationURL:       stationURL,
		SchedulingActive: svc.Scheduler != nil,
		ServiceManaged:   autostart.RunningUnderServiceManager(),
		RunsAsRoot:       os.Geteuid() == 0,
		AuthDisabled:     cfg.NoAuth,
		ConfigLoadedAt:   configLoadedAt,
		ResolvedTimezone: cfg.Config.Scheduler.Timezone,
		TimezoneSource:   cfg.Config.Scheduler.Source,
		Tasks:            tasks,
		Capabilities:     capInfos,
		CheckUpdates:     cfg.Config.Daemon.CheckUpdates,
	}
}

// liveTaskInfo is the reload-sensitive part of DaemonInfo: the TOML task list,
// sorted by name, and the capabilities, whose config entry follows that list
// (a reload can add the first task or remove the last one).
func liveTaskInfo(svc *daemonServices) ([]model.Task, []model.CapInfo) {
	snapshot := svc.Tasks.Snapshot()
	taskNames := slices.Sorted(maps.Keys(snapshot))
	tasks := make([]model.Task, 0, len(taskNames))
	for _, name := range taskNames {
		tasks = append(tasks, *snapshot[name])
	}
	avail := svc.Executor.Availability()
	avail.Config = executor.ConfigStatus(len(tasks) > 0)
	return tasks, capInfosFromAvailability(avail)
}

func capInfosFromAvailability(a executor.Availability) []model.CapInfo {
	return []model.CapInfo{
		{Name: "shell", Available: a.Shell.Available},
		{Name: "container", Available: a.Container.Available},
		{Name: "compose", Available: a.Compose.Available},
		{Name: "http", Available: a.HTTP.Available},
		{Name: "config", Available: a.Config.Available},
	}
}
