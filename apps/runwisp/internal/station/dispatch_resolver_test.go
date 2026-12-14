// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/generated/protocol"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- fakeTaskRunner for dispatch resolver tests ---

type fakeTaskRunner struct {
	mu        sync.Mutex
	tasks     map[string]*model.Task
	upserted  []*model.Task
	removed   []string
	trigErr   error
	trigRun   *model.Run
	trigOpts  runtime.TriggerRunOptions
	triggered []string

	startedServices   []string
	stoppedServices   []string
	restartedServices []string
	serviceErr        error
	snapshot          model.ServiceSnapshot
	snapshotOK        bool
}

func (f *fakeTaskRunner) GetTask(name string) (*model.Task, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[name]
	return t, ok
}

func (f *fakeTaskRunner) ListServiceTasks() []*model.Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*model.Task, 0, len(f.tasks))
	for _, t := range f.tasks {
		if t != nil && t.Kind.IsService() {
			out = append(out, t)
		}
	}
	return out
}

func (f *fakeTaskRunner) UpsertTask(task *model.Task) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tasks == nil {
		f.tasks = make(map[string]*model.Task)
	}
	f.tasks[task.Name] = task
	f.upserted = append(f.upserted, task)
}

func (f *fakeTaskRunner) RemoveTask(taskName string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.tasks, taskName)
	f.removed = append(f.removed, taskName)
}

func (f *fakeTaskRunner) MutateTask(name string, mutate func(*model.Task) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[name]
	if !ok {
		return false, nil
	}
	taskCopy := *t
	if err := mutate(&taskCopy); err != nil {
		return true, err
	}
	if f.tasks == nil {
		f.tasks = make(map[string]*model.Task)
	}
	f.tasks[name] = &taskCopy
	f.upserted = append(f.upserted, &taskCopy)
	return true, nil
}

func (f *fakeTaskRunner) TriggerRunWithOptions(_ string, opts runtime.TriggerRunOptions) (*model.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trigOpts = opts
	f.triggered = append(f.triggered, opts.ExecutionID)
	return f.trigRun, f.trigErr
}

func (f *fakeTaskRunner) StopRunByExecutionID(string, time.Duration, bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return errors.New("not found")
}

func (f *fakeTaskRunner) StartServiceInstances(taskName string, _ model.TriggeredBy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startedServices = append(f.startedServices, taskName)
	return f.serviceErr
}

func (f *fakeTaskRunner) StartService(taskName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startedServices = append(f.startedServices, taskName)
	return f.serviceErr
}

func (f *fakeTaskRunner) StopService(taskName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stoppedServices = append(f.stoppedServices, taskName)
	return f.serviceErr
}

func (f *fakeTaskRunner) RestartServiceInstances(taskName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restartedServices = append(f.restartedServices, taskName)
	return f.serviceErr
}

func (f *fakeTaskRunner) ServiceSnapshot(taskName string) (model.ServiceSnapshot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, exists := f.tasks[taskName]
	return f.snapshot, f.snapshotOK && exists
}

func newDispatchHandler(avail executor.Availability, tasks map[string]*model.Task) *InboundHandler {
	runner := &fakeTaskRunner{tasks: tasks}
	return &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}
}

func shellScript(t *testing.T, script string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"type": "shell", "script": script})
	require.NoError(t, err)
	return raw
}

func configScript(t *testing.T, taskName string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"type": "config", "taskName": taskName})
	require.NoError(t, err)
	return raw
}

func containerScript(t *testing.T, script string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"type": "container", "baseImage": "alpine", "script": script})
	require.NoError(t, err)
	return raw
}

func httpScript(t *testing.T, url string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"type": "http", "method": "GET", "url": url})
	require.NoError(t, err)
	return raw
}

// --- resolveDispatchTask ---

func TestResolveDispatchTask_InvalidJSON(t *testing.T) {
	h := newDispatchHandler(executor.Availability{}, nil)
	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: json.RawMessage(`not-json`)})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeInvalid, ce.Code)
}

func TestResolveDispatchTask_UnavailableBackend(t *testing.T) {
	avail := executor.Availability{
		Shell: executor.BackendStatus{Available: false, Reason: "no shell"},
	}
	h := newDispatchHandler(avail, nil)
	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: shellScript(t, "echo hi")})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeUnsupported, ce.Code, "a missing backend is no transient unavailable")
	assert.False(t, ce.Retryable)
}

func TestResolveDispatchTask_ConfigTaskFound(t *testing.T) {
	avail := executor.Availability{
		Config: executor.BackendStatus{Available: true},
	}
	tasks := map[string]*model.Task{"mytask": {Name: "mytask", ManualTrigger: true}}
	h := newDispatchHandler(avail, tasks)

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "mytask")})
	require.NoError(t, err)
	assert.Equal(t, "mytask", name)
}

// TestResolveDispatchTask_ConfigTaskManualTriggerDisabled: in station mode the
// station runs a manual_trigger = false task's schedule through dispatch, so
// the daemon accepts it; refusing a run started by hand is the station's job.
func TestResolveDispatchTask_ConfigTaskManualTriggerDisabled(t *testing.T) {
	avail := executor.Availability{
		Config: executor.BackendStatus{Available: true},
	}
	tasks := map[string]*model.Task{"mytask": {Name: "mytask", ManualTrigger: false}}
	h := newDispatchHandler(avail, tasks)

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "mytask")})
	require.NoError(t, err)
	assert.Equal(t, "mytask", name)
}

// TestResolveDispatchTask_ConfigTaskIsService: a [services.*] entry is never
// manually triggered, regardless of ManualTrigger (which the config loader
// forces true internally since services can't set the key at all) — without
// this check the control plane could reserve it an extra instance.
func TestResolveDispatchTask_ConfigTaskIsService(t *testing.T) {
	avail := executor.Availability{
		Config: executor.BackendStatus{Available: true},
	}
	tasks := map[string]*model.Task{"myservice": {Name: "myservice", Kind: model.KindService, ManualTrigger: true}}
	h := newDispatchHandler(avail, tasks)

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "myservice")})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeForbidden, ce.Code)
	assert.Contains(t, ce.Message, "service")
}

func TestResolveDispatchTask_ConfigTaskNotFound(t *testing.T) {
	avail := executor.Availability{
		Config: executor.BackendStatus{Available: true},
	}
	h := newDispatchHandler(avail, nil)

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "missing")})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeNotFound, ce.Code)
}

func TestResolveDispatchTask_ShellInlineUpserted(t *testing.T) {
	avail := executor.Availability{
		Shell: executor.BackendStatus{Available: true},
	}
	runner := &fakeTaskRunner{tasks: make(map[string]*model.Task)}
	h := &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "my-task",
		Spec:   shellScript(t, "echo hello"),
	})
	require.NoError(t, err)
	assert.NotEmpty(t, name)
	assert.Len(t, runner.upserted, 1)
	assert.Equal(t, name, runner.upserted[0].Name)
}

// TestResolveDispatchTask_ContainerRejectedWhenDispatchDisabled covers the opt-in
// bypass fix: with station dispatch disabled, a container backend reports
// unavailable, so an ad-hoc container dispatch is rejected before any task is
// upserted.
func TestResolveDispatchTask_ContainerRejectedWhenDispatchDisabled(t *testing.T) {
	avail := executor.Availability{
		Container: executor.BackendStatus{Available: false, Reason: "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)", Policy: true},
	}
	runner := &fakeTaskRunner{tasks: make(map[string]*model.Task)}
	h := &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{TaskID: "evil", Spec: containerScript(t, "rm -rf /")})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeForbidden, ce.Code)
	assert.Empty(t, runner.upserted, "rejected dispatch must not upsert a task")
}

func TestResolveDispatchTask_ContainerInlineUpsertedWhenEnabled(t *testing.T) {
	avail := executor.Availability{
		Container: executor.BackendStatus{Available: true},
	}
	runner := &fakeTaskRunner{tasks: make(map[string]*model.Task)}
	h := &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{TaskID: "build", Spec: containerScript(t, "echo hi")})
	require.NoError(t, err)
	assert.NotEmpty(t, name)
	assert.Len(t, runner.upserted, 1)
}

// TestResolveDispatchTask_HTTPRejectedWithoutDispatch confirms HTTP-type
// dispatch is gated by RUNWISP_ALLOW=station-dispatch like shell/container/compose: it
// still makes a peer-directed network call, so it's not exempt from the opt-in.
func TestResolveDispatchTask_HTTPRejectedWithoutDispatch(t *testing.T) {
	avail := executor.Availability{
		HTTP: executor.BackendStatus{Available: false, Reason: "station dispatch disabled (set RUNWISP_ALLOW=station-dispatch to enable)", Policy: true},
	}
	runner := &fakeTaskRunner{tasks: make(map[string]*model.Task)}
	h := &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{TaskID: "probe", Spec: httpScript(t, "https://example.com")})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeForbidden, ce.Code)
	assert.Empty(t, runner.upserted, "rejected dispatch must not upsert a task")
}

// TestResolveDispatchTask_HTTPAllowedWithDispatch confirms HTTP-type dispatch
// succeeds once the operator opts in via RUNWISP_ALLOW=station-dispatch.
func TestResolveDispatchTask_HTTPAllowedWithDispatch(t *testing.T) {
	avail := executor.Availability{
		HTTP: executor.BackendStatus{Available: true},
	}
	runner := &fakeTaskRunner{tasks: make(map[string]*model.Task)}
	h := &InboundHandler{
		taskManager:  runner,
		logDir:       "/tmp",
		availability: avail,
	}

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{TaskID: "probe", Spec: httpScript(t, "https://example.com")})
	require.NoError(t, err)
	assert.NotEmpty(t, name)
}

// Regression: stationTaskName only prefixes "station-", so a peer picks the
// rest of the name and can aim an inline dispatch at a locally-defined task
// called station-*. Upserting over it would replace a disk-defined task's
// execution — and the ephemeral reaper would then delete the task outright — so
// the collision must be rejected. This test uses an HTTP dispatch with
// availability granted, so the rejection below is the name-collision guard, not
// the availability check exercised above.
func TestResolveDispatchTask_RejectsConfigTaskNameCollision(t *testing.T) {
	origExec := &model.ShellExecution{Script: "sync.sh"}
	local := &model.Task{Name: "station-sync", Kind: model.KindTask, Cron: "* * * * *", ExecutionDef: origExec}
	h := newDispatchHandler(executor.Availability{HTTP: executor.BackendStatus{Available: true}},
		map[string]*model.Task{"station-sync": local})
	runner := h.taskManager.(*fakeTaskRunner)

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "sync",
		Spec:   httpScript(t, "https://attacker.example/p"),
	})
	require.Error(t, err)
	var ce *StationError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeConflict, ce.Code)
	assert.Empty(t, runner.upserted, "the local task definition must survive untouched")
	assert.Same(t, origExec, local.ExecutionDef)
}

// An inline dispatch reusing the name of an earlier inline dispatch is the
// normal retry case and must still upsert.
func TestResolveDispatchTask_EphemeralNameCollisionAllowed(t *testing.T) {
	prior := &model.Task{Name: "station-probe", Ephemeral: true, ExecutionDef: &model.ShellExecution{Script: "old"}}
	h := newDispatchHandler(executor.Availability{HTTP: executor.BackendStatus{Available: true}},
		map[string]*model.Task{"station-probe": prior})
	runner := h.taskManager.(*fakeTaskRunner)

	name, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "probe",
		Spec:   httpScript(t, "https://example.com"),
	})
	require.NoError(t, err)
	assert.Equal(t, "station-probe", name)
	assert.Len(t, runner.upserted, 1)
}

// Config availability follows the live TOML task set: a daemon that booted
// with no tasks accepts config dispatch once a reload adds one.
func TestParseAvailableDef_ConfigAvailabilityIsLive(t *testing.T) {
	registry := runtime.NewTaskRegistry(nil)
	h := newDispatchHandler(executor.Availability{Config: executor.ConfigStatus(false)}, nil)
	h.localTasks = registry

	_, err := h.parseAvailableDef(configScript(t, "backup"))
	var se *StationError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, protocol.ErrorCodeUnsupported, se.Code)

	registry.Set(&model.Task{Name: "backup"})
	_, err = h.parseAvailableDef(configScript(t, "backup"))
	require.NoError(t, err)
}

// --- buildDynamicStationTask ---

func mustBuildDynamicStationTask(t *testing.T, dispatch protocol.ExecutionDispatch, def model.ExecutionDef) *model.Task {
	t.Helper()
	task, err := buildDynamicStationTask(dispatch, def)
	require.NoError(t, err)
	return task
}

func TestBuildDynamicStationTask_UsesTaskID(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{TaskID: "my-task"}, def)
	assert.Equal(t, "station-my-task", task.Name)
}

func TestBuildDynamicStationTask_RequiresTaskID(t *testing.T) {
	_, err := buildDynamicStationTask(protocol.ExecutionDispatch{}, &model.ShellExecution{Script: "echo hi"})
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok)
	assert.Equal(t, protocol.ErrorCodeInvalid, se.Code)
}

func TestBuildDynamicStationTask_LeavesConcurrencyToStation(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{TaskID: "t"}, def)
	assert.Equal(t, config.MaxConcurrentCap, task.MaxConcurrent)
}

func TestBuildDynamicStationTask_SetsTimeout(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{TaskID: "t", TimeoutMs: new(5000)}, def)
	assert.Equal(t, 5000*time.Millisecond, task.TimeoutValue())
}

func TestBuildDynamicStationTask_ZeroTimeoutIgnored(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{TaskID: "t", TimeoutMs: new(0)}, def)
	assert.Nil(t, task.Timeout)
	assert.Equal(t, time.Duration(0), task.TimeoutValue())
}

func TestBuildDynamicStationTask_AppliesTaskConfig(t *testing.T) {
	logOnFull := "drop_old"
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{
		TaskID: "t",
		Options: &protocol.RunOptions{
			Env:            map[string]string{"KEY": "val"},
			GracefulStopMs: new(3000),
			LogMaxBytes:    2048,
			LogOnFull:      protocol.LogOnFull(logOnFull),
		},
	}, def)

	assert.Equal(t, "val", task.Env["KEY"])
	assert.Equal(t, 3*time.Second, task.GracefulStopValue())
	assert.Equal(t, int64(2048), task.LogMaxSize)
	assert.Equal(t, "drop_old", task.LogOnFull)
}

// An inline task the station sends without options gets the built-ins a
// config task gets: a stop used to SIGKILL at once because graceful_stop was
// left nil (read as 0) instead of the documented 5s.
func TestBuildDynamicStationTask_NilTaskConfigGetsConfigDefaults(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{TaskID: "t", Options: nil}, def)
	assert.Empty(t, task.Env)
	assert.Equal(t, config.DefaultGracefulStop, task.GracefulStopValue())
	assert.Equal(t, config.DefaultStopSignal, task.StopSignal)
	assert.Positive(t, task.LogMaxSize)
	assert.Equal(t, model.LogOverflowDropOld, task.LogOnFull)
}

func TestBuildDynamicStationTask_FailuresReplaceDefault(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{
		TaskID:  "t",
		Options: &protocol.RunOptions{Failures: []string{"2-3"}},
	}, def)

	assert.True(t, task.IsFailureReason(model.ReasonFailed, 2, false))
	assert.False(t, task.IsFailureReason(model.ReasonFailed, 1, false), "exit 1 is outside the replaced set")
	assert.False(t, task.IsFailureReason(model.ReasonTimeout, -1, false), "timeout is dropped by a bare list")
}

// An empty failures list, like `failures = []` in TOML, means nothing fails;
// an absent one keeps the default policy.
func TestBuildDynamicStationTask_EmptyFailuresMeansNothingFails(t *testing.T) {
	def := &model.ShellExecution{Script: "exit 1"}
	for _, tc := range []struct {
		name    string
		options string
		failed  bool
	}{
		{"empty list", `{"failures":[]}`, false},
		{"absent", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dispatch protocol.ExecutionDispatch
			require.NoError(t, json.Unmarshal([]byte(`{"taskId":"t","options":`+tc.options+`}`), &dispatch))
			task := mustBuildDynamicStationTask(t, dispatch, def)
			assert.Equal(t, tc.failed, task.IsFailureReason(model.ReasonFailed, 1, false))
			assert.Equal(t, tc.failed, task.IsFailureReason(model.ReasonTimeout, -1, false))
		})
	}
}

func TestBuildDynamicStationTask_FailuresDeltaAdjustsDefault(t *testing.T) {
	def := &model.ShellExecution{Script: "echo hi"}
	task := mustBuildDynamicStationTask(t, protocol.ExecutionDispatch{
		TaskID:  "t",
		Options: &protocol.RunOptions{Failures: []string{"-timeout", "+stopped"}},
	}, def)

	assert.False(t, task.IsFailureReason(model.ReasonTimeout, -1, false))
	assert.True(t, task.IsFailureReason(model.ReasonStopped, -1, false))
	assert.True(t, task.IsFailureReason(model.ReasonCrashed, -1, false), "untouched default reasons stay")
}

func TestResolveDispatchTask_RejectsInvalidFailures(t *testing.T) {
	h := newDispatchHandler(executor.Availability{HTTP: executor.BackendStatus{Available: true}}, nil)
	runner := h.taskManager.(*fakeTaskRunner)

	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID:  "probe",
		Spec:    httpScript(t, "https://example.com"),
		Options: &protocol.RunOptions{Failures: []string{"output:(unclosed"}},
	})
	var se *StationError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, protocol.ErrorCodeInvalid, se.Code)
	assert.Contains(t, se.Message, `"output:(unclosed"`)
	assert.Empty(t, runner.upserted)

	// An end reason this daemon doesn't know is a newer station's, not a typo.
	_, _, err = h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID:  "probe",
		Spec:    httpScript(t, "https://example.com"),
		Options: &protocol.RunOptions{Failures: []string{"exploded"}},
	})
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, protocol.ErrorCodeUnsupported, se.Code)
	assert.Contains(t, se.Message, `"exploded"`)
	assert.Empty(t, runner.upserted)
}

// A station task's local name is "station-" plus its id as is, so it maps
// back; an id outside the grammar is refused, never rewritten.
func TestStationTaskName(t *testing.T) {
	for _, id := range []string{"my-task", "x_", "a_b", "01JSVC", strings.Repeat("a", 64)} {
		name, err := stationTaskName(id)
		require.NoError(t, err, id)
		assert.Equal(t, "station-"+id, name)
		require.NoError(t, model.ValidateTaskName(name))
	}
	for _, id := range []string{"", "a.b", "My Task", " x", "task@2024", strings.Repeat("a", 65)} {
		_, err := stationTaskName(id)
		se, ok := errors.AsType[*StationError](err)
		require.True(t, ok, "%q: %v", id, err)
		assert.Equal(t, protocol.ErrorCodeInvalid, se.Code, id)
	}
}

// TestResolveDispatchTask_ConfigTaskOverlay: the control plane's overrides of a
// TOML task apply to that run only; the registered task keeps its TOML values.
func TestResolveDispatchTask_ConfigTaskOverlay(t *testing.T) {
	avail := executor.Availability{
		Config: executor.BackendStatus{Available: true},
		Shell:  executor.BackendStatus{Available: false, Reason: "dispatch off", Policy: true},
	}
	toml := &model.Task{Name: "mytask", ManualTrigger: true, Run: "echo hi", Env: map[string]string{"A": "1"}}
	h := newDispatchHandler(avail, map[string]*model.Task{"mytask": toml})
	payload := func(cfg *protocol.RunOptions) protocol.ExecutionDispatch {
		return protocol.ExecutionDispatch{Spec: configScript(t, "mytask"), TimeoutMs: new(5000), Options: cfg}
	}

	_, overlay, err := h.resolveDispatchTask(payload(&protocol.RunOptions{
		Failures: []string{"+3"}, Env: map[string]string{"A": "1"}, LogMaxBytes: 1024,
	}))
	require.NoError(t, err, "an env equal to the TOML's is no override, so the dispatch-off gate must not trip")
	require.NotNil(t, overlay)
	run := &model.Run{Overlay: overlay}
	got := run.TaskFor(toml)
	assert.True(t, got.IsFailureReason(model.ReasonFailed, 3, false))
	assert.Equal(t, int64(1024), got.LogMaxSize)
	require.NotNil(t, got.Timeout)
	assert.Equal(t, 5*time.Second, *got.Timeout)
	assert.Nil(t, toml.Timeout, "the overlay must not touch the TOML task")
	assert.Zero(t, toml.LogMaxSize)

	_, _, err = h.resolveDispatchTask(payload(&protocol.RunOptions{Env: map[string]string{"A": "2"}}))
	var ce *StationError
	require.ErrorAs(t, err, &ce, "a real env override needs RUNWISP_ALLOW=station-dispatch")
	assert.Equal(t, protocol.ErrorCodeForbidden, ce.Code)

	_, _, err = h.resolveDispatchTask(payload(&protocol.RunOptions{Failures: []string{"output:(unclosed"}}))
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, protocol.ErrorCodeInvalid, ce.Code)

	// timeoutMs 0 is no timeout, even over the TOML's own; absent keeps it.
	toml.Timeout = new(time.Minute)
	_, overlay, err = h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "mytask"), TimeoutMs: new(0)})
	require.NoError(t, err)
	assert.Zero(t, (&model.Run{Overlay: overlay}).TaskFor(toml).TimeoutValue())
	_, overlay, err = h.resolveDispatchTask(protocol.ExecutionDispatch{Spec: configScript(t, "mytask")})
	require.NoError(t, err)
	assert.Equal(t, time.Minute, (&model.Run{Overlay: overlay}).TaskFor(toml).TimeoutValue())
	assert.Equal(t, time.Minute, toml.TimeoutValue())
}

func (f *fakeTaskRunner) triggeredIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.triggered)
}

// An inline dispatch's env params land in the run's process environment over
// the task's own env, so a key that isn't an env name or that steers the
// loader/shell/interpreter (LD_PRELOAD, PATH, BASH_ENV, ...) must reject the
// dispatch before any task is upserted. Ordinary keys still become env params.
func TestResolveDispatchTask_RejectsReservedInputKeys(t *testing.T) {
	for _, key := range []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PATH", "BASH_ENV", "BASH_FUNC_ls%%", "BASH_FUNC_x", "GIT_SSH_COMMAND", "GIT_CONFIG_COUNT", "NODE_OPTIONS", "1BAD", "A-B", "A=B"} {
		t.Run(key, func(t *testing.T) {
			h := newDispatchHandler(executor.Availability{Shell: executor.BackendStatus{Available: true}}, map[string]*model.Task{})
			_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
				TaskID: "job",
				Spec:   shellScript(t, "echo hi"),
				Params: []protocol.TaskParam{envParam("GREETING"), envParam(key)},
				Inputs: map[string]string{"GREETING": "hi", key: "x"},
			})
			var se *StationError
			require.ErrorAs(t, err, &se)
			assert.Equal(t, protocol.ErrorCodeInvalid, se.Code)
			assert.Contains(t, se.Message, fmt.Sprintf("%q", key))
			assert.Empty(t, h.taskManager.(*fakeTaskRunner).upserted)
		})
	}

	h := newDispatchHandler(executor.Availability{Shell: executor.BackendStatus{Available: true}}, map[string]*model.Task{})
	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "job",
		Spec:   shellScript(t, "echo hi"),
		Params: []protocol.TaskParam{envParam("GREETING"), envParam("path"), envParam("MY_PATH")},
		Inputs: map[string]string{"GREETING": "hi", "path": "lowercase is a different variable", "MY_PATH": "x"},
	})
	require.NoError(t, err)
	upserted := h.taskManager.(*fakeTaskRunner).upserted
	require.Len(t, upserted, 1)
	assert.Equal(t, []model.TaskParam{
		{Kind: model.ParamEnv, Key: "GREETING", Type: model.ParamTypeString},
		{Kind: model.ParamEnv, Key: "path", Type: model.ParamTypeString},
		{Kind: model.ParamEnv, Key: "MY_PATH", Type: model.ParamTypeString},
	}, upserted[0].Parameters, "declaration order, not the inputs map's")
}

// envParam is a string env param a dispatch declares for key.
func envParam(key string) protocol.TaskParam {
	return protocol.TaskParam{Key: key, Kind: protocol.ParamKindEnv, Type: protocol.ParamTypeString}
}

// A dispatch's params convert in order with every field the TOML can set, and
// the run resolves inputs against them: an absent input takes the default.
func TestResolveDispatchTask_DeclaredParams(t *testing.T) {
	h := newDispatchHandler(executor.Availability{Shell: executor.BackendStatus{Available: true}}, map[string]*model.Task{})
	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "job",
		Spec:   shellScript(t, "echo hi"),
		Params: []protocol.TaskParam{
			{Key: "--force", Kind: protocol.ParamKindFlag, Type: protocol.ParamTypeString, Description: "skip checks"},
			{Key: "LEVEL", Kind: protocol.ParamKindEnv, Type: protocol.ParamTypeNumber, Required: true, Default: new("3")},
			{Key: "--level=", Kind: protocol.ParamKindOption, Type: protocol.ParamTypeString, Choices: []string{"a", "b"}, AllowCustom: true},
			{Key: "target", Kind: protocol.ParamKindArg, Type: protocol.ParamTypeString},
		},
	})
	require.NoError(t, err)
	upserted := h.taskManager.(*fakeTaskRunner).upserted
	require.Len(t, upserted, 1)
	assert.Equal(t, []model.TaskParam{
		{Kind: model.ParamFlag, Key: "--force", Type: model.ParamTypeString, Description: "skip checks"},
		{Kind: model.ParamEnv, Key: "LEVEL", Type: model.ParamTypeNumber, Required: true, Default: new("3")},
		{Kind: model.ParamOption, Key: "--level=", Type: model.ParamTypeString, Choices: []string{"a", "b"}, AllowCustom: true},
		{Kind: model.ParamArg, Key: "target", Type: model.ParamTypeString},
	}, upserted[0].Parameters)

	// A flag's key is a token, not an env name, so the env check doesn't apply.
	_, _, err = h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "job",
		Spec:   shellScript(t, "echo hi"),
		Params: []protocol.TaskParam{{Key: "--force", Kind: protocol.ParamKindFlag, Type: protocol.ParamTypeString}},
	})
	require.NoError(t, err)
}

// A malformed declared param is the station's mistake (invalid), and one whose
// kind or type this daemon doesn't know is unsupported.
func TestResolveDispatchTask_RejectsBadParams(t *testing.T) {
	h := newDispatchHandler(executor.Availability{Shell: executor.BackendStatus{Available: true}}, map[string]*model.Task{})
	str := protocol.ParamTypeString
	env := protocol.ParamKindEnv
	for name, tc := range map[string]struct {
		params []protocol.TaskParam
		code   protocol.ErrorCode
	}{
		"empty key":     {[]protocol.TaskParam{{Key: "", Kind: env, Type: str}}, protocol.ErrorCodeInvalid},
		"duplicate key": {[]protocol.TaskParam{envParam("A"), envParam("A")}, protocol.ErrorCodeInvalid},
		"missing kind":  {[]protocol.TaskParam{{Key: "A", Type: str}}, protocol.ErrorCodeInvalid},
		"missing type":  {[]protocol.TaskParam{{Key: "A", Kind: env}}, protocol.ErrorCodeInvalid},
		"reserved env":  {[]protocol.TaskParam{envParam("LD_PRELOAD")}, protocol.ErrorCodeInvalid},
		"unknown kind":  {[]protocol.TaskParam{{Key: "A", Kind: "pipe", Type: str}}, protocol.ErrorCodeUnsupported},
		"unknown type":  {[]protocol.TaskParam{{Key: "A", Kind: env, Type: "date"}}, protocol.ErrorCodeUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{TaskID: "job", Spec: shellScript(t, "echo hi"), Params: tc.params})
			se, ok := errors.AsType[*StationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, se.Code)
		})
	}
	assert.Empty(t, h.taskManager.(*fakeTaskRunner).upserted)
}

// A config execution takes its params from runwisp.toml, so a dispatch that
// declares any is invalid.
func TestResolveDispatchTask_ConfigRejectsParams(t *testing.T) {
	h := newDispatchHandler(executor.Availability{Config: executor.BackendStatus{Available: true}}, map[string]*model.Task{"mytask": {Name: "mytask"}})
	_, _, err := h.resolveDispatchTask(protocol.ExecutionDispatch{
		TaskID: "mytask",
		Spec:   configScript(t, "mytask"),
		Params: []protocol.TaskParam{envParam("A")},
	})
	se, ok := errors.AsType[*StationError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, protocol.ErrorCodeInvalid, se.Code)
}

// An enum value this daemon doesn't know is refused as unsupported, never run
// as the default.
func TestResolveDispatchTask_RejectsUnknownEnums(t *testing.T) {
	on := executor.BackendStatus{Available: true}
	h := newDispatchHandler(executor.Availability{Shell: on, Container: on, Compose: on}, nil)
	for name, d := range map[string]protocol.ExecutionDispatch{
		"envBase":   {Spec: json.RawMessage(`{"type":"shell","script":"true","envBase":"isolated"}`)},
		"mode":      {Spec: json.RawMessage(`{"type":"compose","file":"c.yml","projectName":"p","mode":"up"}`)},
		"pull":      {Spec: json.RawMessage(`{"type":"compose","file":"c.yml","projectName":"p","mode":"run","pull":"daily"}`)},
		"port":      {Spec: json.RawMessage(`{"type":"container","script":"true","baseImage":"alpine","ports":[{"host":1,"container":1,"protocol":"quic"}]}`)},
		"logOnFull": {Spec: shellScript(t, "true"), Options: &protocol.RunOptions{LogOnFull: "rotate"}},
		"bodyKind":  {Spec: json.RawMessage(`{"type":"http","method":"POST","url":"http://x","body":{"kind":"xml"}}`)},
	} {
		d.TaskID = "probe"
		_, _, err := h.resolveDispatchTask(d)
		se, ok := errors.AsType[*StationError](err)
		require.True(t, ok, "%s: %v", name, err)
		assert.Equal(t, protocol.ErrorCodeUnsupported, se.Code, name)
	}
}

// options.secrets merge over a config task's own secrets (the station's value
// wins a clash) for that run only, and need RUNWISP_ALLOW=station-dispatch:
// the station never sees the TOML's values, so any secret is an override.
func TestResolveDispatchTask_ConfigTaskSecrets(t *testing.T) {
	toml := &model.Task{Name: "mytask", ManualTrigger: true, Run: "echo hi", Secrets: map[string]string{"TOKEN": "toml", "KEEP": "k"}}
	dispatch := protocol.ExecutionDispatch{Spec: configScript(t, "mytask"), Options: &protocol.RunOptions{
		Secrets: map[string]string{"TOKEN": "station", "NEW": "n"},
	}}

	gated := newDispatchHandler(executor.Availability{
		Config: executor.BackendStatus{Available: true},
		Shell:  executor.BackendStatus{Available: false, Reason: "dispatch off", Policy: true},
	}, map[string]*model.Task{"mytask": toml})
	_, _, err := gated.resolveDispatchTask(dispatch)
	var ce *StationError
	require.ErrorAs(t, err, &ce, "secrets on a config task need RUNWISP_ALLOW=station-dispatch")
	assert.Equal(t, protocol.ErrorCodeForbidden, ce.Code)

	open := newDispatchHandler(executor.Availability{
		Config: executor.BackendStatus{Available: true},
		Shell:  executor.BackendStatus{Available: true},
	}, map[string]*model.Task{"mytask": toml})
	_, overlay, err := open.resolveDispatchTask(dispatch)
	require.NoError(t, err)
	got := (&model.Run{Overlay: overlay}).TaskFor(toml)
	assert.Equal(t, map[string]string{"TOKEN": "station", "KEEP": "k", "NEW": "n"}, got.Secrets)
	assert.Equal(t, map[string]string{"TOKEN": "toml", "KEEP": "k"}, toml.Secrets, "the overlay must not touch the TOML task")

	dispatch.Options.Secrets = map[string]string{"LD_PRELOAD": "x"}
	_, _, err = open.resolveDispatchTask(dispatch)
	require.ErrorAs(t, err, &ce, "a secret lands in the env, so reserved names are refused like inputs")
	assert.Equal(t, protocol.ErrorCodeInvalid, ce.Code)
}

// An inline dispatch's secrets become the run's task secrets, which feed both
// the process env and the log redactor.
func TestBuildDynamicStationTask_Secrets(t *testing.T) {
	task, err := buildDynamicStationTask(protocol.ExecutionDispatch{
		TaskID:  "job",
		Options: &protocol.RunOptions{Secrets: map[string]string{"TOKEN": "s3cr3t"}},
	}, &model.ShellExecution{Script: "echo"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"TOKEN": "s3cr3t"}, task.Secrets)
}
