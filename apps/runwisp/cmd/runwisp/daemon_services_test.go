// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil/await"
	"github.com/runwisp/runwisp/apps/runwisp/internal/tui/uikit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestCapInfosFromAvailability_ExposesEveryBackend(t *testing.T) {
	a := executor.Availability{
		Shell:     executor.BackendStatus{Available: true},
		Container: executor.BackendStatus{Available: false, Reason: "no docker"},
		Compose:   executor.BackendStatus{Available: true},
		HTTP:      executor.BackendStatus{Available: true},
		Config:    executor.BackendStatus{Available: false},
	}
	caps := capInfosFromAvailability(a)
	assert.Len(t, caps, 5)

	got := map[string]bool{}
	for _, c := range caps {
		got[c.Name] = c.Available
	}
	assert.Equal(t, map[string]bool{
		"shell":     true,
		"container": false,
		"compose":   true,
		"http":      true,
		"config":    false,
	}, got)
}

func TestCapInfosFromAvailability_PreservesOrder(t *testing.T) {
	caps := capInfosFromAvailability(executor.Availability{})
	require := assert.New(t)
	require.Equal("shell", caps[0].Name)
	require.Equal("container", caps[1].Name)
	require.Equal("compose", caps[2].Name)
	require.Equal("http", caps[3].Name)
	require.Equal("config", caps[4].Name)
}

// daemonServicesTestEnv prepares a writable data dir + in-memory DB and returns
// Flags pointing at the dir so the helpers under test can resolve f.LogDir().
func daemonServicesTestEnv(t *testing.T) (Flags, *storage.SQLiteDatabase) {
	t.Helper()
	f := Flags{DataDir: t.TempDir()}

	db, err := storage.New(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return f, db
}

func TestInitExecutor_BuildsExecutorWithEventBus(t *testing.T) {
	f, _ := daemonServicesTestEnv(t)
	cfg := &config.Config{
		Tasks: []model.Task{
			{Name: "alpha", Run: "echo a", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
		},
	}
	config.ApplyDefaults(cfg)
	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	require.NotNil(t, exec)
	avail := exec.Availability()
	// HTTP requires the RUNWISP_ALLOW=station-dispatch opt-in (not set here); Config flips
	// on with at least one local task regardless of the opt-in.
	assert.False(t, avail.HTTP.Available)
	assert.True(t, avail.Config.Available)
}

func TestInitTaskManager_PopulatesTasksMap(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{
		Tasks: []model.Task{
			{Name: "alpha", Run: "echo a", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
			{Name: "beta", Run: "echo b", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
		},
	}
	config.ApplyDefaults(cfg)

	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	dc := &daemonConfig{Config: cfg}

	tm, tasksMap := initTaskManager(dc, db, exec, bus)
	require.NotNil(t, tm)
	require.Len(t, tasksMap, 2)
	assert.Contains(t, tasksMap, "alpha")
	assert.Contains(t, tasksMap, "beta")
}

// A run can be deleted while its retry waits, which is no fault to report.
func TestPersistRun_DeletedRunIsNoError(t *testing.T) {
	_, db := daemonServicesTestEnv(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	persistRun(t.Context(), db, &model.Run{ID: ulid.Make().String(), TaskName: "gone", Status: model.PhaseEnded}, false)
	assert.Empty(t, logs.String())

	require.NoError(t, db.Close())
	persistRun(t.Context(), db, &model.Run{ID: ulid.Make().String(), TaskName: "lost", Status: model.PhaseEnded}, false)
	assert.Contains(t, logs.String(), "Failed to persist run")
}

func TestInitRetentionCleaner_StartsAndStops(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	dc := &daemonConfig{Config: cfg}

	cleaner := initRetentionCleaner(dc, db, runtime.NewTaskRegistry(nil), f.LogDir(), nil)
	require.NotNil(t, cleaner)
	t.Cleanup(cleaner.Stop)
}

// TestMarkCrashedRunsWithRetry_RetriesTransientFailure locks in the boot-time
// retry: a transient DB error (e.g. SQLite busy) must not permanently skip
// crash recovery for the whole boot — it succeeds once the underlying error
// clears within the bounded retry budget, and no warning is raised.
func TestMarkCrashedRunsWithRetry_RetriesTransientFailure(t *testing.T) {
	db := new(testutil.MockRunRepository)
	db.On("MarkCrashedRuns", mock.Anything, mock.Anything).Return(int64(0), errors.New("database is locked")).Twice()
	db.On("MarkCrashedRuns", mock.Anything, mock.Anything).Return(int64(3), nil).Once()

	crashed, err := markCrashedRunsWithRetry(t.Context(), db, time.Now())

	require.NoError(t, err, "a transient failure that clears within the retry budget must not surface an error")
	assert.Equal(t, int64(3), crashed)
	db.AssertExpectations(t)
}

// TestMarkCrashedRunsWithRetry_ErrorsAfterExhaustingRetries locks in that crash
// recovery is a boot precondition: once every attempt in the bounded budget has
// failed it returns an error so the caller aborts boot rather than proceeding
// with runs stuck at 'running' forever.
func TestMarkCrashedRunsWithRetry_ErrorsAfterExhaustingRetries(t *testing.T) {
	db := new(testutil.MockRunRepository)
	db.On("MarkCrashedRuns", mock.Anything, mock.Anything).Return(int64(0), errors.New("database is locked"))

	crashed, err := markCrashedRunsWithRetry(t.Context(), db, time.Now())

	require.ErrorContains(t, err, "mark crashed runs")
	assert.Equal(t, int64(0), crashed)
	db.AssertNumberOfCalls(t, "MarkCrashedRuns", 3)
}

func TestResumePendingRuns_EmptyDBReturnsEmptySummary(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	dc := &daemonConfig{Config: cfg}
	tm, _ := initTaskManager(dc, db, exec, bus)

	summary := resumePendingRuns(t.Context(), db, tm)
	assert.Equal(t, uikit.PendingRunsSummary{}, summary)
}

func TestStartServiceInstances_SkipsNonServiceTasks(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{
		Tasks: []model.Task{
			{Name: "cron-task", Run: "echo cron", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
		},
	}
	config.ApplyDefaults(cfg)
	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	dc := &daemonConfig{Config: cfg}
	tm, tasksMap := initTaskManager(dc, db, exec, bus)

	// Should not panic, even though there are no service tasks.
	startServiceInstances(t.Context(), tm, tasksMap)
}

func TestBuildDaemonInfo_PopulatesTaskList(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{
		Tasks: []model.Task{
			{Name: "zulu", Run: "echo z", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
			{Name: "alpha", Run: "echo a", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1},
		},
		Scheduler: config.Scheduler{Timezone: "UTC", Source: "system"},
	}
	config.ApplyDefaults(cfg)

	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	dc := &daemonConfig{
		Config:      cfg,
		Fingerprint: "fp-test",
	}
	tm, tasksMap := initTaskManager(dc, db, exec, bus)

	svc := &daemonServices{
		Executor:    exec,
		TaskManager: tm,
		Tasks:       runtime.NewTaskRegistry(tasksMap),
	}
	info := buildDaemonInfo(dc, svc, time.Time{}, f.Port)
	require.NotNil(t, info)
	assert.Equal(t, "fp-test", info.Fingerprint)
	require.Len(t, info.Tasks, 2)
	assert.Equal(t, "alpha", info.Tasks[0].Name)
	assert.Equal(t, "zulu", info.Tasks[1].Name)
	assert.Len(t, info.Capabilities, 5)
	assert.False(t, info.CheckUpdates)

	cfg.Daemon.CheckUpdates = true
	assert.True(t, buildDaemonInfo(dc, svc, time.Time{}, f.Port).CheckUpdates,
		"check_updates must reach the Web UI, which gates its feedback prompt on it")
}

func TestOrderServicesForStart(t *testing.T) {
	tasksMap := map[string]*model.Task{
		"cron":  {Name: "cron", Kind: model.KindTask},
		"beta":  {Name: "beta", Kind: model.KindService, Priority: 10},
		"alpha": {Name: "alpha", Kind: model.KindService, Priority: 10},
		"first": {Name: "first", Kind: model.KindService, Priority: -5},
		"last":  {Name: "last", Kind: model.KindService, Priority: 100},
	}

	got := orderServicesForStart(tasksMap)

	names := make([]string, len(got))
	for i, task := range got {
		names[i] = task.Name
	}
	// Ascending priority; equal priorities fall back to alphabetical name.
	assert.Equal(t, []string{"first", "alpha", "beta", "last"}, names)
}

func TestOrderServicesForStart_DropsNonServices(t *testing.T) {
	tasksMap := map[string]*model.Task{
		"job": {Name: "job", Kind: model.KindTask},
	}
	assert.Empty(t, orderServicesForStart(tasksMap))
}

// TestServiceStopLayers_DependentsFirst checks the shutdown layers over a
// diamond (a→b, a→c, b→d, c→d) plus an independent service e: a service is in
// an earlier layer than everything it depends on, and services with no
// dependents, however unrelated, share the first layer so they stop together.
func TestServiceStopLayers_DependentsFirst(t *testing.T) {
	tasksMap := map[string]*model.Task{
		"a": {Name: "a", Kind: model.KindService, DependsOn: []string{"b", "c"}},
		"b": {Name: "b", Kind: model.KindService, DependsOn: []string{"d"}},
		"c": {Name: "c", Kind: model.KindService, DependsOn: []string{"d"}},
		"d": {Name: "d", Kind: model.KindService},
		"e": {Name: "e", Kind: model.KindService},
		"x": {Name: "x", Kind: model.KindTask},
	}

	var got [][]string
	for _, layer := range serviceStopLayers(tasksMap) {
		var names []string
		for _, task := range layer {
			names = append(names, task.Name)
		}
		slices.Sort(names)
		got = append(got, names)
	}
	assert.Equal(t, [][]string{{"a", "e"}, {"b", "c"}, {"d"}}, got)
}

// TestInitDaemonServices_StationModeResolvesPendingRuns locks the crash-safety
// invariant ("any run that was in-flight is marked interrupted with a terminal
// status — it is not resumed") across every boot mode, not just standalone.
// resumePendingRuns is only called from startStandaloneScheduling, which
// initDaemonServices gates on mode == modeStandalone, so a run a prior crash
// left at status='pending' must still be resolved when the daemon boots into
// station mode instead.
func TestInitDaemonServices_StationModeResolvesPendingRuns(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	dc := &daemonConfig{Config: cfg}

	pending := &model.Run{ID: ulid.Make().String(), TaskName: "ghost", Status: model.PhasePending, TriggeredBy: model.TriggeredByCron}
	require.NoError(t, db.CreateRun(t.Context(), pending))

	svc, err := initDaemonServices(t.Context(), dc, db, modeStation, f)
	require.NoError(t, err)
	t.Cleanup(func() {
		svc.RetentionCleaner.Stop()
		svc.SoftDeletePurger.Stop()
		svc.MemoryReclaimer.Stop()
		svc.ServiceLaunchCancel()
	})

	got, err := db.GetRun(t.Context(), pending.ID)
	require.NoError(t, err)
	assert.NotEqual(t, model.PhasePending, got.Status,
		"a run left pending by a prior crash must be resolved to a terminal status on boot, even in station mode")
}

// TestInitDaemonServices_ServicesWaitForStartServices: boot subscribes the
// station bridge after initDaemonServices returns, and the station only hears
// of a service run through the bridge. A service started inside
// initDaemonServices ran unreported, so the station 404ed opening it.
func TestInitDaemonServices_ServicesWaitForStartServices(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	svcTask := bootTestService("svc", time.Nanosecond)
	svcTask.Run = "sleep 30"
	cfg := &config.Config{Tasks: []model.Task{*svcTask}}
	config.ApplyDefaults(cfg)

	svc, err := initDaemonServices(t.Context(), &daemonConfig{Config: cfg}, db, modeStation, f)
	require.NoError(t, err)
	t.Cleanup(func() {
		svc.ServiceLaunchCancel()
		svc.TaskManager.Shutdown()
		svc.RetentionCleaner.Stop()
		svc.SoftDeletePurger.Stop()
		svc.MemoryReclaimer.Stop()
	})

	// Time for a launcher initDaemonServices started to spawn the service.
	time.Sleep(200 * time.Millisecond)
	started := make(chan string, 1)
	svc.EventBus.Subscribe(events.EventRunStarted, func(e events.Event) {
		if re, ok := e.Data.(events.RunEvent); ok && re.Run != nil {
			select {
			case started <- re.Run.TaskName:
			default:
			}
		}
	})
	svc.StartServices()

	name := await.Recv(t, started, 5*time.Second, "the service's start was published before a subscriber after initDaemonServices could see it")
	assert.Equal(t, "svc", name)
}

// TestBuildDaemonInfo_SchedulingActiveReflectsScheduler locks the wiring that
// drives the Web UI's station-mode reframe: scheduling_active must be false when
// the local scheduler is absent (e.g. `runwisp station`, where the station owns
// scheduling) and true when it is present, so a scheduled task never looks
// unscheduled.
func TestBuildDaemonInfo_SchedulingActiveReflectsScheduler(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	cfg := &config.Config{
		Tasks:     []model.Task{{Name: "alpha", Run: "echo a", Kind: model.KindTask, OnOverlap: model.PolicyQueue, MaxConcurrent: 1}},
		Scheduler: config.Scheduler{Timezone: "UTC", Source: "system"},
	}
	config.ApplyDefaults(cfg)

	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	dc := &daemonConfig{Config: cfg, Fingerprint: "fp-test"}
	tm, tasksMap := initTaskManager(dc, db, exec, bus)

	svc := &daemonServices{Executor: exec, TaskManager: tm, Tasks: runtime.NewTaskRegistry(tasksMap)}

	// Station mode: no local scheduler.
	assert.False(t, buildDaemonInfo(dc, svc, time.Time{}, f.Port).SchedulingActive)

	// Standalone mode: scheduler present.
	svc.Scheduler = runtime.NewScheduler(tm, tasksMap, time.UTC, nil)
	assert.True(t, buildDaemonInfo(dc, svc, time.Time{}, f.Port).SchedulingActive)
}

// A daemon that boots with no TOML tasks reports config dispatch unavailable; a
// reload that adds one must flip it (and list the task) without a restart.
func TestLiveTaskInfo_FollowsRegistry(t *testing.T) {
	f, _ := daemonServicesTestEnv(t)
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	bus := events.NewEventBus()
	exec := initExecutor(cfg, bus, f.LogDir(), "", nil, nil, nil)
	reg := runtime.NewTaskRegistry(map[string]*model.Task{})
	svc := &daemonServices{Executor: exec, Tasks: reg}

	configCap := func(caps []model.CapInfo) bool {
		for _, c := range caps {
			if c.Name == "config" {
				return c.Available
			}
		}
		t.Fatal("no config capability")
		return false
	}
	tasks, caps := liveTaskInfo(svc)
	assert.Empty(t, tasks)
	assert.False(t, configCap(caps))

	reg.Set(&model.Task{Name: "alpha", Run: "echo a"})
	tasks, caps = liveTaskInfo(svc)
	require.Len(t, tasks, 1)
	assert.Equal(t, "alpha", tasks[0].Name)
	assert.True(t, configCap(caps))
}

func TestPreviousDaemonDiedAt(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	wrote := time.Now().Add(-3 * time.Hour).Truncate(time.Second)

	assert.WithinDuration(t, time.Now(), previousDaemonDiedAt(t.Context(), db, time.Time{}, f.LogDir()), time.Minute, "nothing known")
	assert.True(t, wrote.Equal(previousDaemonDiedAt(t.Context(), db, wrote, f.LogDir())))
	assert.WithinDuration(t, time.Now(), previousDaemonDiedAt(t.Context(), db, time.Now().Add(time.Hour), f.LogDir()), time.Minute, "never in the future")

	// The database is only written now and then, a chatty run's log all the time.
	run := &model.Run{ID: ulid.Make().String(), TaskName: "chatty", Status: model.PhaseRunning, CreatedAt: wrote}
	require.NoError(t, db.CreateRun(t.Context(), run))
	logPath := logutil.ResolveRunLogPath(f.LogDir(), run.TaskName, run.ID, run.CreatedAt)
	require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o755))
	require.NoError(t, os.WriteFile(logPath, []byte("line\n"), 0o600))
	printed := wrote.Add(time.Hour)
	require.NoError(t, os.Chtimes(logPath, printed, printed))
	assert.True(t, printed.Equal(previousDaemonDiedAt(t.Context(), db, wrote, f.LogDir())))
}

// The retry waiting when the last daemon stopped runs after this one's boot.
func TestInitDaemonServices_ResumesWaitingRetries(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	task := model.Task{Name: "flaky", Run: "true", Kind: model.KindTask, RetryAttempts: 2}
	cfg := &config.Config{Tasks: []model.Task{task}}
	config.ApplyDefaults(cfg)
	failed := &model.Run{ID: ulid.Make().String(), TaskName: "flaky", Status: model.PhaseEnded,
		EndReason: new(model.ReasonFailed), TriggeredBy: model.TriggeredByCron}
	require.NoError(t, db.CreateRun(t.Context(), failed))
	failed.RetryAt = new(time.Now().Add(-time.Minute))
	require.NoError(t, db.UpdateRun(t.Context(), failed))

	svc, err := initDaemonServices(t.Context(), &daemonConfig{Config: cfg}, db, modeStandalone, f)
	require.NoError(t, err)
	t.Cleanup(func() {
		svc.ServiceLaunchCancel()
		svc.Scheduler.Stop()
		svc.TaskManager.Shutdown()
		svc.RetentionCleaner.Stop()
		svc.SoftDeletePurger.Stop()
		svc.MemoryReclaimer.Stop()
	})
	require.Eventually(t, func() bool {
		last, err := db.LastEndedRuns(t.Context(), []string{"flaky"})
		return err == nil && last["flaky"].RetryAttempt == 1
	}, 10*time.Second, 10*time.Millisecond)
}

// A run this boot starts that fails before boot is over has scheduled its own
// retry, so the boot must not add a second one.
func TestInitDaemonServices_RetriesItsOwnFailuresOnce(t *testing.T) {
	f, db := daemonServicesTestEnv(t)
	const tasks = 10
	cfg := &config.Config{}
	for i := range tasks {
		name := fmt.Sprintf("flaky-%d", i)
		cfg.Tasks = append(cfg.Tasks, model.Task{Name: name, Run: "exit 1", Kind: model.KindTask,
			RetryAttempts: 1, RetryDelay: new(time.Second)})
		require.NoError(t, db.CreateRun(t.Context(), &model.Run{ID: ulid.Make().String(), TaskName: name,
			Status: model.PhasePending, TriggeredBy: model.TriggeredByCron}))
	}
	// Scheduling these keeps boot busy until the runs above have failed.
	for i := range 1000 {
		cfg.Tasks = append(cfg.Tasks, model.Task{Name: fmt.Sprintf("yearly-%d", i), Run: "true", Kind: model.KindTask, Cron: "0 0 1 1 *"})
	}
	config.ApplyDefaults(cfg)

	svc, err := initDaemonServices(t.Context(), &daemonConfig{Config: cfg}, db, modeStandalone, f)
	require.NoError(t, err)
	t.Cleanup(func() {
		svc.ServiceLaunchCancel()
		svc.Scheduler.Stop()
		svc.TaskManager.Shutdown()
		svc.RetentionCleaner.Stop()
		svc.SoftDeletePurger.Stop()
		svc.MemoryReclaimer.Stop()
	})
	retries := map[string]int{}
	require.Eventually(t, func() bool {
		runs, err := db.QueryRuns(t.Context(), storage.RunQuery{Filter: model.RunFilter{RetriesOnly: true}, Limit: 10 * tasks})
		clear(retries)
		ended := err == nil
		for _, r := range runs {
			retries[r.TaskName]++
			ended = ended && r.Status == model.PhaseEnded
		}
		return ended && len(retries) == tasks
	}, 30*time.Second, 20*time.Millisecond)
	for name, n := range retries {
		assert.Equal(t, 1, n, name)
	}
}
