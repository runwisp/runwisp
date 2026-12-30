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
	"github.com/runwisp/runwisp/apps/runwisp/internal/station"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/runwisp/runwisp/apps/runwisp/internal/version"
)

type daemonServices struct {
	DB               *storage.SQLiteDatabase
	EventBus         *events.Bus
	Executor         *executor.RoutingExecutor
	Apps             *apphost.Host
	Usage            *procstat.Sampler
	UsageHistory     *procstat.History
	StationUsage     *station.UsageReports // nil without a station
	TaskManager      runtime.TaskManager
	Tasks            *runtime.TaskRegistry
	Scheduler        *runtime.Scheduler
	RetentionCleaner *runtime.RetentionCleaner
	SoftDeletePurger *runtime.SoftDeletePurger
	MemoryReclaimer  *runtime.MemoryReclaimer
	DebugServer      *debugServer
	Notify           *liveNotify
	// DetectedURL is the notification link base when external_url is unset.
	BasePath       string
	DetectedURL    *detectedURL
	ScheduleResult runtime.ScheduleResult
	CrashedRuns    int64
	PendingSummary uikit.PendingRunsSummary
	CatchUpResult  runtime.CatchUpResult
	// TaskShutdownTimeout is atomic because a reload can change it from another
	// goroutine.
	TaskShutdownTimeout atomic.Int64
	// KillOnShutdown SIGKILLs all runs at once on shutdown. Set for `runwisp demo`,
	// whose data is throwaway.
	KillOnShutdown bool
	// ServiceLaunchCancel aborts the depends_on launchers at shutdown, so a waiting
	// service doesn't start mid-teardown. Never nil.
	ServiceLaunchCancel context.CancelFunc
	// StartServices must be called once, after the station bridge subscribed: an
	// earlier service run would never be reported to the station.
	StartServices func()
	// InitWarnings are rendered inside the startup banner instead of breaking it up
	// as log lines.
	InitWarnings []string
	// UnfinishedRuns are the runs the previous daemon left running or pending, for
	// the station client to settle.
	UnfinishedRuns []string
	// StopStationBridge is called once the runtime drained. nil without a station
	// client.
	StopStationBridge func()
}

// UsageChunks returns a run's CPU and memory history, live part included.
func (svc *daemonServices) UsageChunks(ctx context.Context, runID string) ([]model.UsageChunk, error) {
	return svc.Usage.Chunks(ctx, runID, svc.DB.UsageChunks)
}

// RecordUsage adds a sample to the machine history and has the run histories
// written right away while the machine is strained.
func (svc *daemonServices) RecordUsage(s model.MetricsSample) {
	if !s.HostMetrics {
		return // no host backend: the sample is the daemon's own heap
	}
	m := procstat.Machine{CPU: s.CPUBusy, CPUTotal: s.CPUTotal, Memory: int64(s.MemUsed), MemoryTotal: int64(s.MemTotal), Cores: goruntime.NumCPU(), Pressure: s.MemPressure}
	svc.Usage.SetUrgent(svc.UsageHistory.Record(time.Now(), m, procstat.Self(), svc.Usage.TaskReadings()))
}

func (svc *daemonServices) ReadUsageHistory(ctx context.Context, since, until time.Time) (model.UsageHistory, error) {
	return svc.UsageHistory.Read(ctx, since, until, svc.DB.UsageHistory)
}

// initDaemonServices marks crashed runs, then builds the services on top of db.
func initDaemonServices(ctx context.Context, cfg *daemonConfig, db *storage.SQLiteDatabase, mode daemonMode, f Flags) (*daemonServices, error) {
	var initWarnings []string
	addWarning := func(format string, args ...any) {
		initWarnings = append(initWarnings, fmt.Sprintf(format, args...))
	}

	diedAt := previousDaemonDiedAt(ctx, db, db.LastWrite(), f.LogDir())
	stopOrphanedRuns(ctx, db, cfg.Config.Tasks, f.LogDir(), cfg.Config.Daemon.ShutdownTimeout)
	unfinished := unfinishedRunIDs(ctx, db)
	crashed, err := markCrashedRunsWithRetry(ctx, db, diedAt)
	if err != nil {
		return nil, fmt.Errorf("crash recovery failed; refusing to start with unresolved in-flight runs: %w", err)
	}

	eventBus := events.NewEventBus()

	usage := procstat.New()
	apps := apphost.New()
	apps.ForwardSkippedFirings(eventBus)
	exec := initExecutor(cfg.Config, eventBus, f.LogDir(), cfg.Fingerprint, usage, apps, daemonEnv(f))

	taskManager, tasksMap := initTaskManager(cfg, db, exec, eventBus)
	// A usage write already started must finish even when the queue cancels its
	// context at shutdown.
	usage.OnFlush(func(chunks []model.UsageChunk) {
		taskManager.Persist(func(ctx context.Context) {
			if err := db.SaveUsageChunks(context.WithoutCancel(ctx), chunks); err != nil {
				slog.Warn("Failed to store run CPU and memory history", "error", err)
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
	var stationUsage *station.UsageReports
	if cfg.StationConfig.Enabled {
		stationUsage = &station.UsageReports{Store: db, Saved: make(chan struct{}, 1)}
		stationUsage.Ledger = procstat.NewLedger(func(r model.UsageReport) {
			taskManager.Persist(func(ctx context.Context) {
				if err := db.SaveStationUsage(context.WithoutCancel(ctx), r); err != nil {
					slog.Warn("Failed to store what tasks used for the station", "error", err)
					return
				}
				stationUsage.Wake()
			})
		})
		usageHistory.Ledger = stationUsage.Ledger
	}
	apps.ControlServices(taskManager)
	// The one guarded owner of the live task set. tasksMap stays as it was at boot,
	// so only the boot helpers below read it.
	tasks := runtime.NewTaskRegistry(tasksMap)

	// Needed in every mode: health check crons without their own timezone use the
	// daemon zone. The name is validated, so this fails only on a host without a
	// zoneinfo database.
	schedLoc, err := config.ResolveTimezone("daemon.timezone", cfg.Config.Scheduler.Timezone)
	if err != nil {
		return nil, err
	}
	taskManager.SetDaemonLocation(schedLoc)

	// Before this boot starts any run: one that fails at once schedules its own
	// retry and must not be picked up here for a second one.
	owed, err := db.GetRunsAwaitingRetry(ctx)
	if err != nil {
		addWarning("Failed to resume the retries that were waiting: %v", err)
	}

	// Needed in every mode: station mode owns the same local run rows and must not
	// leave them stuck at 'pending'.
	pendingSummary := resumePendingRuns(ctx, db, taskManager)

	var boot standaloneBoot
	if mode == modeStandalone {
		boot = startStandaloneScheduling(ctx, db, taskManager, tasksMap, schedLoc, &initWarnings)
	}

	// Services start only once the caller calls StartServices. A non-autostart
	// service boots stopped, so StartServiceInstances no-ops on it.
	launchCtx, serviceLaunchCancel := context.WithCancel(ctx)

	retentionCleaner := initRetentionCleaner(cfg, db, tasks, f.LogDir(), eventBus)

	softDeletePurger := runtime.NewSoftDeletePurger(db, f.LogDir(), eventBus)
	softDeletePurger.Start()

	memoryReclaimer := runtime.NewMemoryReclaimer(db.ShrinkMemory)
	memoryReclaimer.Start()

	debugSrv := startDebugServer()

	detected := loadDetectedURL(ctx, db)
	notifyLive := startNotify(cfg, db, detected, f.BasePath, eventBus, addWarning)

	if mode == modeStandalone {
		// Catch-up runs after notify subscribed, so a missed-run gap raises an alert. It
		// uses the anchors captured before this boot could create any run.
		boot.catchUpResult = runMissedTickCatchUp(tasksMap, taskManager, boot.catchUpNow, boot.schedLoc, boot.catchUpAnchors, boot.catchUpSnapshotErrors)
	}

	// After notify, so a retry that fails at once raises an alert.
	taskManager.ResumeRetries(owed)

	svc := &daemonServices{
		DB:                  db,
		EventBus:            eventBus,
		Executor:            exec,
		Apps:                apps,
		Usage:               usage,
		UsageHistory:        usageHistory,
		StationUsage:        stationUsage,
		TaskManager:         taskManager,
		Tasks:               tasks,
		Scheduler:           boot.scheduler,
		RetentionCleaner:    retentionCleaner,
		SoftDeletePurger:    softDeletePurger,
		MemoryReclaimer:     memoryReclaimer,
		DebugServer:         debugSrv,
		Notify:              notifyLive,
		BasePath:            f.BasePath,
		DetectedURL:         detected,
		ScheduleResult:      boot.schedResult,
		CrashedRuns:         crashed,
		PendingSummary:      pendingSummary,
		CatchUpResult:       boot.catchUpResult,
		ServiceLaunchCancel: serviceLaunchCancel,
		StartServices:       func() { startServiceInstances(launchCtx, taskManager, tasks.Snapshot()) },
		UnfinishedRuns:      unfinished,
		InitWarnings:        initWarnings,
		KillOnShutdown:      f.Throwaway,
	}
	svc.TaskShutdownTimeout.Store(int64(cfg.Config.Daemon.ShutdownTimeout))
	return svc, nil
}

// standaloneBoot collects the boot results produced only in standalone mode.
type standaloneBoot struct {
	scheduler     *runtime.Scheduler
	schedLoc      *time.Location
	schedResult   runtime.ScheduleResult
	catchUpResult runtime.CatchUpResult
	// Captured before the scheduler starts, consumed by runMissedTickCatchUp once
	// notify has subscribed.
	catchUpNow            time.Time
	catchUpAnchors        map[string]time.Time
	catchUpSnapshotErrors int
}

// startStandaloneScheduling starts the scheduler and fires run_on_start tasks,
// before notify subscribes. Non-fatal problems are appended to warnings.
func startStandaloneScheduling(ctx context.Context, db *storage.SQLiteDatabase, taskManager runtime.TaskManager, tasksMap map[string]*model.Task, schedLoc *time.Location, warnings *[]string) standaloneBoot {
	var boot standaloneBoot
	boot.schedLoc = schedLoc

	// Snapshot the catch-up anchors before anything below can create a run. Later,
	// "the last run" would be one from this boot, hiding the downtime gap catch-up
	// exists to detect.
	boot.catchUpNow = time.Now()
	boot.catchUpAnchors, boot.catchUpSnapshotErrors = runtime.SnapshotCatchupAnchors(ctx, db, tasksMap, boot.catchUpNow)

	scheduler := runtime.NewScheduler(taskManager, tasksMap, schedLoc, nil)
	taskManager.SetSchedulePaused(scheduler.IsPaused)
	boot.scheduler = scheduler
	// Restore operator pauses before the first tick can fire. A read failure must not
	// stop the boot, but paused tasks will then fire, so it is a warning.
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

	// Fired before notify starts, so a boot-triggered run doesn't page.
	runOnStartResult := runtime.RunStartupTasks(ctx, tasksMap, taskManager, db, bootid.Current(), scheduler.IsPaused)
	if runOnStartResult.Errors > 0 {
		slog.Warn("run_on_start firing completed with errors",
			"triggered", runOnStartResult.Triggered, "errors", runOnStartResult.Errors)
	} else if runOnStartResult.Triggered > 0 {
		slog.Debug("run_on_start firing completed", "triggered", runOnStartResult.Triggered)
	}

	return boot
}

// startNotify turns an init failure into a warning: the daemon must boot even
// with notify misconfigured.
func startNotify(cfg *daemonConfig, db *storage.SQLiteDatabase, detected *detectedURL, basePath string, eventBus *events.Bus, addWarning func(string, ...any)) *liveNotify {
	live := newLiveNotify()
	templates, err := readNotifyTemplates(cfg.Config.Notify, os.ReadFile)
	var svc *notify.Service
	if err == nil {
		svc, err = initNotify(cfg.Config, templates, cfg.Fingerprint, detected, basePath, live.Hub, db, eventBus, slog.Default())
	}
	if err != nil {
		addWarning("Failed to initialize notify subsystem: %v", err)
	}
	live.templates = templates
	live.swap(svc)
	return live
}

// runMissedTickCatchUp logs only failures, as the banner shows the triggered
// total. now and anchors were captured before this boot could create a run.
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

// initExecutor: sampler may be nil (one-shot CLI runs), and sdk is nil where no
// app can connect. daemonEnv is nil without a daemon.
func initExecutor(cfg *config.Config, eventBus *events.Bus, logDir, fingerprint string, sampler *procstat.Sampler, sdk executor.Backend, daemonEnv map[string]string) *executor.RoutingExecutor {
	return executor.New(executor.Options{
		LogDir:                 logDir,
		EventBus:               eventBus,
		StationDispatchEnabled: cfg.Daemon.AllowStationDispatch,
		HasLocalTasks:          len(cfg.Tasks) > 0,
		Fingerprint:            fingerprint,
		SDK:                    sdk,
		MinFreeDisk:            cfg.Storage.MinFreeSpace,
		MaxAgents:              cfg.Daemon.MaxAgents,
		Sampler:                sampler,
		DaemonEnv:              daemonEnv,
	})
}

// daemonEnv is what a run needs to find this daemon (see lookupKnownDaemon).
func daemonEnv(f Flags) map[string]string {
	env := map[string]string{executor.DaemonDataEnv: absPathOrFallback(f.DataDir)}
	if f.ConfigDoc == nil {
		env[executor.DaemonConfigEnv] = absPathOrFallback(f.CfgFile)
	}
	if f.Socket != "" {
		env[executor.DaemonSocketEnv] = absPathOrFallback(f.Socket)
	}
	return env
}

func initTaskManager(cfg *daemonConfig, db storage.RunRepository, exec executor.Executor, eventBus *events.Bus) (runtime.TaskManager, map[string]*model.Task) {
	taskManager := runtime.NewTaskManager(exec, eventBus, time.Now)
	taskManager.BindPersistenceHook(func(ctx context.Context, run *model.Run, isNew bool) {
		persistRun(ctx, db, run, isNew)
	})

	tasksMap := make(map[string]*model.Task)
	for i := range cfg.Config.Tasks {
		task := &cfg.Config.Tasks[i]
		tasksMap[task.Name] = task
		taskManager.UpsertTask(task)
	}

	return taskManager, tasksMap
}

func persistRun(ctx context.Context, db storage.RunRepository, run *model.Run, isNew bool) {
	var err error
	if isNew {
		err = db.CreateRun(ctx, run)
	} else {
		err = db.UpdateRun(ctx, run)
	}
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		// Shutdown cancels the persist context under in-flight runs. That is expected and
		// must not read like a database fault.
		slog.Debug("Skipped persisting run during shutdown", "id", run.ID)
	case !isNew && errors.Is(err, storage.ErrNotFound):
		// Deleted while its retry waited.
		slog.Debug("Skipped persisting a deleted run", "id", run.ID)
	default:
		slog.Error("Failed to persist run", "id", run.ID, "err", err)
	}
}

func initRetentionCleaner(cfg *daemonConfig, db storage.RunRepository, tasks *runtime.TaskRegistry, logDir string, eventBus *events.Bus) *runtime.RetentionCleaner {
	maxTotalSize := cfg.Config.Storage.MaxSize
	cleaner := runtime.NewRetentionCleaner(db, tasks, time.Hour, logDir, maxTotalSize, eventBus)
	cleaner.Start()
	return cleaner
}

// graceWindow extends a dependency's healthy_after. A dependent whose dependency
// isn't healthy by then starts anyway with a WARN, so depends_on never deadlocks
// boot. No TOML key on purpose: operators tune healthy_after.
const graceWindow = 5 * time.Second

// startServiceInstances launches each service in its own goroutine, which waits
// for its dependencies, so boot doesn't block. ctx is cancelled at shutdown so
// waiting ones bail out.
func startServiceInstances(ctx context.Context, taskManager runtime.TaskManager, tasksMap map[string]*model.Task) {
	for _, task := range orderServicesForStart(tasksMap) {
		go launchServiceWhenReady(ctx, taskManager, tasksMap, task)
	}
}

// launchServiceWhenReady waits until every direct dependency is healthy or its
// bounded window elapses, then starts the service, unless ctx is cancelled.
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

// orderServicesForStart sorts services by priority, then name, so the spawn order
// doesn't vary with map iteration. depends_on is enforced in
// launchServiceWhenReady, not here.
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

// serviceStopLayers groups services for shutdown: a service stops only after
// everything that depends on it, one layer after its latest dependent. The order
// within a layer is deterministic. depends_on is validated acyclic.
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

// topoStartOrder returns services with dependencies first, in a deterministic
// order.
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

// stopOrphanedRuns stops the process groups a killed daemon left running;
// otherwise a job would run next to the copy the next firing starts, which
// on_overlap can't see. Each uses its task's stop ladder, in parallel and capped
// at limit. Best effort: a failed query only skips this.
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

// previousDaemonDiedAt is the newest trace the previous daemon left, or now when
// there is none. Ending its runs at boot instead would add the whole downtime to
// their duration. It must run before stopOrphanedRuns, which writes to the logs.
func previousDaemonDiedAt(ctx context.Context, db storage.RunRepository, lastWrite time.Time, logDir string) time.Time {
	runs, err := db.GetRunningRuns(ctx)
	if err != nil {
		slog.Warn("Failed to query runs left running by the previous daemon", "err", err)
	}
	for _, r := range runs {
		st, err := os.Stat(logutil.ResolveRunLogPath(logDir, r.TaskName, r.ID, r.CreatedAt))
		if err == nil && st.ModTime().After(lastWrite) {
			lastWrite = st.ModTime()
		}
	}
	if now := time.Now(); lastWrite.IsZero() || lastWrite.After(now) {
		return now
	}
	return lastWrite
}

// unfinishedRunIDs must run before boot marks or resumes those runs.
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

// markCrashedRunsWithRetry marks crash-orphaned runs terminal, retrying transient
// database errors. If it still fails, the caller aborts boot: once new runs start,
// a live run can no longer be told from an orphan stuck at 'running'.
func markCrashedRunsWithRetry(ctx context.Context, db storage.RunRepository, endedAt time.Time) (int64, error) {
	const maxAttempts = 3
	const retryDelay = 100 * time.Millisecond

	var crashed int64
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		crashed, err = db.MarkCrashedRuns(ctx, endedAt)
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

// buildDaemonInfo omits config_stale, which the server injects per request.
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

// liveTaskInfo is the part of DaemonInfo a reload changes: the tasks sorted by
// name, and the capabilities, whose config entry depends on them.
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
