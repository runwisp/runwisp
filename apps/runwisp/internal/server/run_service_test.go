// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/runwisp/runwisp/apps/runwisp/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// mockTaskRunner is a minimal mock for runtime.TaskRunner.
type mockTaskRunner struct {
	mock.Mock
}

func (m *mockTaskRunner) TriggerRunWithOptions(taskName string, options runtime.TriggerRunOptions) (*model.Run, error) {
	args := m.Called(taskName, options)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.Run), args.Error(1)
}

func (m *mockTaskRunner) ScheduleJitteredRun(taskName string, tick, slot time.Time, window time.Duration) {
	m.Called(taskName, tick, slot, window)
}

func (m *mockTaskRunner) GetTask(taskName string) (*model.Task, bool) {
	args := m.Called(taskName)
	if args.Get(0) == nil {
		return nil, args.Bool(1)
	}
	return args.Get(0).(*model.Task), args.Bool(1)
}

func (m *mockTaskRunner) ListServiceTasks() []*model.Task { return nil }

func (m *mockTaskRunner) UpsertTask(task *model.Task) {
	m.Called(task)
}

func (m *mockTaskRunner) MutateTask(taskName string, mutate func(*model.Task) error) (bool, error) {
	args := m.Called(taskName, mutate)
	return args.Bool(0), args.Error(1)
}

func (m *mockTaskRunner) TerminateRun(runID string) error {
	args := m.MethodCalled("TerminateRun", runID)
	return args.Error(0)
}

func (m *mockTaskRunner) StopRunByExecutionID(executionID string, grace time.Duration, force bool) error {
	args := m.MethodCalled("StopRunByExecutionID", executionID, grace, force)
	return args.Error(0)
}

func (m *mockTaskRunner) Reply(prev *model.Run, reply model.ChatReply, by model.TriggeredBy) (*model.Run, error) {
	args := m.MethodCalled("Reply", prev, reply, by)
	run, _ := args.Get(0).(*model.Run)
	return run, args.Error(1)
}

func (m *mockTaskRunner) StopTask(taskName string) error {
	args := m.MethodCalled("StopTask", taskName)
	return args.Error(0)
}

func (m *mockTaskRunner) RestartServiceInstances(taskName string) error {
	args := m.MethodCalled("RestartServiceInstances", taskName)
	return args.Error(0)
}

func (m *mockTaskRunner) StopService(taskName string) error {
	args := m.MethodCalled("StopService", taskName)
	return args.Error(0)
}

func (m *mockTaskRunner) StartService(taskName string) error {
	args := m.MethodCalled("StartService", taskName)
	return args.Error(0)
}

func (m *mockTaskRunner) RecordSkippedFiring(taskName string, reason model.EndReason, triggeredBy model.TriggeredBy) error {
	args := m.Called(taskName, reason, triggeredBy)
	return args.Error(0)
}

func (m *mockTaskRunner) RecordMissedRun(taskName string, scheduledAt time.Time, reason string) error {
	args := m.Called(taskName, scheduledAt, reason)
	return args.Error(0)
}

func (m *mockTaskRunner) GetActiveRunCount(taskName string) int {
	args := m.Called(taskName)
	return args.Int(0)
}

func (m *mockTaskRunner) GetActiveRuns(taskName string) []*runtime.ActiveRun {
	args := m.Called(taskName)
	runs, _ := args.Get(0).([]*runtime.ActiveRun)
	return runs
}

func (m *mockTaskRunner) StartServiceInstances(taskName string, triggeredBy model.TriggeredBy) error {
	args := m.MethodCalled("StartServiceInstances", taskName, triggeredBy)
	return args.Error(0)
}

func (m *mockTaskRunner) ServiceSnapshot(taskName string) (model.ServiceSnapshot, bool) {
	args := m.MethodCalled("ServiceSnapshot", taskName)
	return args.Get(0).(model.ServiceSnapshot), args.Bool(1)
}

// helpers

func makeRunService(tasks map[string]*model.Task, repo *testutil.MockRunRepository, runner *mockTaskRunner) *runService {
	return newRunService(repo, runner, runtime.NewTaskRegistry(tasks), nil, events.NewEventBus())
}

// makeRunServiceWithBus is the wait-aware variant: TriggerRunAndWait observes
// terminal events on the bus, so the test supplies (and subscribes to) it.
func makeRunServiceWithBus(tasks map[string]*model.Task, repo *testutil.MockRunRepository, runner *mockTaskRunner, bus *events.Bus) *runService {
	return newRunService(repo, runner, runtime.NewTaskRegistry(tasks), nil, bus)
}

// ---- mapNotFound ----

func TestMapNotFound_TranslatesStorageErrNotFound(t *testing.T) {
	err := mapNotFound(storage.ErrNotFound)
	assert.ErrorIs(t, err, ErrRunNotFound)
}

func TestMapNotFound_PassesThroughOtherErrors(t *testing.T) {
	other := errors.New("some other error")
	err := mapNotFound(other)
	assert.Equal(t, other, err)
}

func TestMapNotFound_NilPassesThrough(t *testing.T) {
	err := mapNotFound(nil)
	assert.NoError(t, err)
}

// ---- TriggerRunAndWait ----

func TestTriggerRun_TaskNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	_, err := svc.TriggerRunAndWait(context.Background(), "missing", nil, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrTaskNotFound)
}

func TestTriggerRun_ServiceTask_ReturnsServiceNotRunnable(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	_, err := svc.TriggerRunAndWait(context.Background(), "svc", nil, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrServiceNotRunnable)
}

func TestTriggerRun_InvalidParamsRejected(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {
			Name: "t", Kind: model.KindTask, ManualTrigger: true,
			Parameters: []model.TaskParam{{Kind: model.ParamArg, Key: "source", Required: true}},
		},
	}
	svc := makeRunService(tasks, repo, runner)

	// Missing required param surfaces as ErrInvalidParams (→ 400) without
	// ever reaching the task manager.
	_, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrInvalidParams)
	runner.AssertNotCalled(t, "TriggerRunWithOptions")
}

func TestTriggerRun_UnknownParamKeyRejected(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	ghost := "1"
	_, err := svc.TriggerRunAndWait(context.Background(), "t", map[string]*string{"ghost": &ghost}, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrInvalidParams)
}

func TestTriggerRun_ManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: false},
	}
	svc := makeRunService(tasks, repo, runner)

	_, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrManualTriggerDisabled)
}

func TestTriggerRun_Success(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	expected := &model.Run{ID: "run-1", TaskName: "t"}
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).Return(expected, nil)

	run, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 0)
	require.NoError(t, err)
	assert.Equal(t, expected, run)
	runner.AssertExpectations(t)
}

func TestTriggerRunAndWait_ReturnsTerminalRunFromEvent(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)

	reason := model.ReasonFailed
	ended := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhaseEnded, ExitCode: 7, EndReason: &reason}
	// The subscription is active before TriggerRun runs, so publishing the
	// terminal event as a side effect of the trigger mimics a fast task.
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).
		Return(&model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}, nil).
		Run(func(mock.Arguments) {
			bus.Publish(events.EventRunCompleted, events.RunEvent{Run: ended})
		})
	// Backstop poll shouldn't fire within the test window, but allow it.
	repo.On("GetRun", mock.Anything, "run-1").Return(ended, nil).Maybe()

	run, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, model.PhaseEnded, run.Status)
	assert.Equal(t, 7, run.ExitCode)
	require.NotNil(t, run.EndReason)
	assert.Equal(t, model.ReasonFailed, *run.EndReason)
}

func TestTriggerRunAndWait_IgnoresOtherRunsEvents(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)

	reason := model.ReasonSuccess
	ours := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhaseEnded, EndReason: &reason}
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).
		Return(&model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}, nil).
		Run(func(mock.Arguments) {
			// A different run's terminal event must not satisfy our wait.
			bus.Publish(events.EventRunCompleted, events.RunEvent{Run: &model.Run{ID: "other", Status: model.PhaseEnded}})
			bus.Publish(events.EventRunCompleted, events.RunEvent{Run: ours})
		})
	repo.On("GetRun", mock.Anything, "run-1").Return(ours, nil).Maybe()

	run, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "run-1", run.ID)
	assert.Equal(t, model.PhaseEnded, run.Status)
}

func TestTriggerRunAndWait_TimeoutReturnsCurrentState(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)

	// No terminal event is published, so the wait times out and falls back to
	// the latest persisted state — still running.
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).
		Return(&model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}, nil)
	running := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhaseRunning}
	repo.On("GetRun", mock.Anything, "run-1").Return(running, nil)

	run, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 30*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, model.PhaseRunning, run.Status, "timeout must surface the still-running run")
}

func TestTriggerRunAndWait_PropagatesTriggerError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	svc := makeRunServiceWithBus(map[string]*model.Task{}, repo, runner, bus)

	_, err := svc.TriggerRunAndWait(context.Background(), "missing", nil, model.TriggeredByAPI, time.Second)
	assert.ErrorIs(t, err, ErrTaskNotFound)
}

func TestTriggerRunAndWait_TimeoutWithGetRunErrorReturnsTriggeredRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)

	// No terminal event, and the deadline re-read of storage fails — the wait
	// must still hand back the run it triggered rather than nil.
	triggered := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).Return(triggered, nil)
	repo.On("GetRun", mock.Anything, "run-1").Return(nil, errors.New("db down"))

	run, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 30*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, triggered, run)
}

func TestTriggerRun_RunnerError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runnerErr := errors.New("runner failed")
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).Return(nil, runnerErr)

	_, err := svc.TriggerRunAndWait(context.Background(), "t", nil, model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, runnerErr)
	runner.AssertExpectations(t)
}

// ---- humaTriggerRun ----

func TestHumaTriggerRun_WaitReturnsTerminalRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)
	srv := &Server{runService: svc}

	reason := model.ReasonSuccess
	ended := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhaseEnded, EndReason: &reason}
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).
		Return(&model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}, nil).
		Run(func(mock.Arguments) { bus.Publish(events.EventRunCompleted, events.RunEvent{Run: ended}) })
	repo.On("GetRun", mock.Anything, "run-1").Return(ended, nil).Maybe()

	out, err := srv.humaTriggerRun(context.Background(), &TriggerRunInput{TaskName: "t", WaitInput: WaitInput{Wait: true, WaitTimeout: 5}})
	require.NoError(t, err)
	assert.Equal(t, model.PhaseEnded, out.Body.Status)
}

func TestHumaTriggerRun_WaitTaskNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	svc := makeRunServiceWithBus(map[string]*model.Task{}, repo, runner, bus)
	srv := &Server{runService: svc}

	_, err := srv.humaTriggerRun(context.Background(), &TriggerRunInput{TaskName: "missing", WaitInput: WaitInput{Wait: true, WaitTimeout: 5}})
	assert.Error(t, err)
}

// TestTriggerRunInput_WaitTimeoutBounds guards against a regression of the
// bug where waitTimeout's advertised maximum (formerly 3600s, default 300s)
// let the wait=true handler's single final JSON write land after the HTTP
// server's 5-minute WriteTimeout, failing with an i/o timeout even though the
// triggered run had completed. It checks two things that must stay true
// together: the struct tag literals actually match the named constants (tags
// can't reference constants, so they drift silently otherwise), and the max
// leaves real margin under WriteTimeout.
func TestTriggerRunInput_WaitTimeoutBounds(t *testing.T) {
	field, ok := reflect.TypeOf(TriggerRunInput{}).FieldByName("WaitTimeout")
	require.True(t, ok, "TriggerRunInput.WaitTimeout field must exist")

	assert.Equal(t, strconv.Itoa(TriggerWaitTimeoutMax), field.Tag.Get("maximum"),
		"struct tag `maximum` must match TriggerWaitTimeoutMax")
	assert.Equal(t, strconv.Itoa(TriggerWaitTimeoutDefault), field.Tag.Get("default"),
		"struct tag `default` must match TriggerWaitTimeoutDefault")

	require.Less(t, TriggerWaitTimeoutDefault, TriggerWaitTimeoutMax,
		"default should be comfortably below the max, not equal to it")

	// Mirrors internal/server/server.go's newHTTPServer WriteTimeout (5*time.Minute).
	// If that value ever changes, this margin check must be revisited too.
	const serverWriteTimeout = 5 * time.Minute
	const requiredMargin = time.Minute
	require.LessOrEqualf(t, time.Duration(TriggerWaitTimeoutMax)*time.Second, serverWriteTimeout-requiredMargin,
		"TriggerWaitTimeoutMax must leave at least %s of margin under the server's WriteTimeout for request/dispatch overhead", requiredMargin)
}

func TestHumaTriggerRun_NoWaitReturnsPendingRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunService(tasks, repo, runner)
	srv := &Server{runService: svc}

	pending := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}
	runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: model.TriggeredByAPI}).Return(pending, nil)

	out, err := srv.humaTriggerRun(context.Background(), &TriggerRunInput{TaskName: "t"})
	require.NoError(t, err)
	assert.Equal(t, model.PhasePending, out.Body.Status)
}

// TestHumaTriggerRun_ViaSelectsTriggeredBy guards the provenance mapping this
// endpoint exists for: a first-party caller declares itself via the `via`
// query param, and a plain REST call (no `via`) must keep recording `api` so
// existing scripted callers aren't silently relabeled.
func TestHumaTriggerRun_ViaSelectsTriggeredBy(t *testing.T) {
	cases := []struct {
		via  string
		want model.TriggeredBy
	}{
		{via: "", want: model.TriggeredByAPI},
		{via: "ui", want: model.TriggeredByUI},
		{via: "cli", want: model.TriggeredByCLI},
	}
	for _, tc := range cases {
		t.Run(tc.via, func(t *testing.T) {
			repo := new(testutil.MockRunRepository)
			runner := new(mockTaskRunner)
			tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
			svc := makeRunService(tasks, repo, runner)
			srv := &Server{runService: svc}

			pending := &model.Run{ID: "run-1", TaskName: "t", Status: model.PhasePending}
			runner.On("TriggerRunWithOptions", "t", runtime.TriggerRunOptions{TriggeredBy: tc.want}).Return(pending, nil)

			_, err := srv.humaTriggerRun(context.Background(), &TriggerRunInput{TaskName: "t", Via: tc.via})
			require.NoError(t, err)
			runner.AssertExpectations(t)
		})
	}
}

// ---- RestartService ----

func TestRestartTask_TaskNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	_, err := svc.RestartTask(context.Background(), "missing", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrTaskNotFound)
}

func TestRestartTask_ServiceDispatchesToRestartServiceInstances(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("RestartServiceInstances", "svc").Return(nil)

	_, err := svc.RestartTask(context.Background(), "svc", model.TriggeredByAPI, 0)
	assert.NoError(t, err)
	runner.AssertExpectations(t)
}

func TestRestartTask_ServiceRunnerError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	restartErr := errors.New("restart failed")
	runner.On("RestartServiceInstances", "svc").Return(restartErr)

	_, err := svc.RestartTask(context.Background(), "svc", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, restartErr)
	runner.AssertExpectations(t)
}

// TestRestartTask_TaskDispatch_StopsWaitsThenTriggers exercises restart on a
// plain task: it stops the current run, polls until it actually drains
// (simulated here as two "still active" reads before it clears), then
// triggers exactly one fresh run.
func TestRestartTask_TaskDispatch_StopsWaitsThenTriggers(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopTask", "t").Return(nil)
	runner.On("GetActiveRunCount", "t").Return(1).Once()
	runner.On("GetActiveRunCount", "t").Return(1).Once()
	runner.On("GetActiveRunCount", "t").Return(0)
	runner.On("TriggerRunWithOptions", "t", mock.Anything).Return(&model.Run{ID: "r1"}, nil)

	_, err := svc.RestartTask(context.Background(), "t", model.TriggeredByAPI, 0)
	assert.NoError(t, err)
	runner.AssertExpectations(t)
}

// TestRestartTask_TaskDispatch_DrainTimeout confirms a task whose prior run
// never ends fails the restart instead of triggering a run alongside a
// still-dying one. A pre-cancelled context stands in for the drain deadline
// so the test doesn't burn the real graceful-stop window.
func TestRestartTask_TaskDispatch_DrainTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopTask", "t").Return(nil)
	runner.On("GetActiveRunCount", "t").Return(1)

	_, err := svc.RestartTask(ctx, "t", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrRestartDidNotDrain)
	runner.AssertNotCalled(t, "TriggerRunWithOptions", mock.Anything, mock.Anything)
}

// Regression: manual_trigger = false locks start/stop/restart against a
// manual restart from every front door — REST, UI, TUI, and CLI all route
// through RestartTask, for a service or a plain task alike.
func TestRestartTask_ManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: false},
	}
	svc := makeRunService(tasks, repo, runner)

	_, err := svc.RestartTask(context.Background(), "svc", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrManualTriggerDisabled)
	runner.AssertNotCalled(t, "RestartServiceInstances", "svc")
}

// ---- StopTask (runService) ----

func TestStopTask_TaskNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	err := svc.StopTask(context.Background(), "missing", 0)
	assert.ErrorIs(t, err, ErrTaskNotFound)
}

func TestStopTask_ServiceDispatchesToStopService(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopService", "svc").Return(nil)

	err := svc.StopTask(context.Background(), "svc", 0)
	assert.NoError(t, err)
	runner.AssertExpectations(t)
}

func TestStopTask_ServiceRunnerError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	stopErr := errors.New("stop failed")
	runner.On("StopService", "svc").Return(stopErr)

	err := svc.StopTask(context.Background(), "svc", 0)
	assert.ErrorIs(t, err, stopErr)
	runner.AssertExpectations(t)
}

func TestStopTask_TaskDispatchesToTaskManagerStopTask(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopTask", "t").Return(nil)

	err := svc.StopTask(context.Background(), "t", 0)
	assert.NoError(t, err)
	runner.AssertExpectations(t)
}

// Regression: manual_trigger = false locks start/stop/restart against a
// manual stop from every front door — REST, UI, TUI, and CLI all route
// through StopTask, for a service or a plain task alike.
func TestStopTask_ManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: false},
	}
	svc := makeRunService(tasks, repo, runner)

	err := svc.StopTask(context.Background(), "svc", 0)
	assert.ErrorIs(t, err, ErrManualTriggerDisabled)
	runner.AssertNotCalled(t, "StopService", "svc")
}

// ---- StartTask ----

func TestStartTask_TaskNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	_, err := svc.StartTask(context.Background(), "missing", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrTaskNotFound)
}

func TestStartTask_ServiceDispatchesToStartService(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StartService", "svc").Return(nil)

	_, err := svc.StartTask(context.Background(), "svc", model.TriggeredByAPI, 0)
	assert.NoError(t, err)
	runner.AssertExpectations(t)
}

func TestStartTask_TaskNoOpWhenAlreadyActive(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("GetActiveRuns", "t").Return([]*runtime.ActiveRun{{Run: &model.Run{ID: "active"}}})

	_, err := svc.StartTask(context.Background(), "t", model.TriggeredByAPI, 0)
	assert.NoError(t, err)
	runner.AssertNotCalled(t, "TriggerRunWithOptions", mock.Anything, mock.Anything)
}

func TestStartTask_TaskTriggersWhenIdle(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true},
	}
	svc := makeRunService(tasks, repo, runner)

	// Someone replying to the agent's chat doesn't make the task busy.
	runner.On("GetActiveRuns", "t").Return([]*runtime.ActiveRun{{Run: &model.Run{ID: "reply", ChatID: new("first")}}})
	runner.On("TriggerRunWithOptions", "t", mock.Anything).Return(&model.Run{ID: "r1"}, nil)

	run, err := svc.StartTask(context.Background(), "t", model.TriggeredByAPI, 0)
	require.NoError(t, err)
	assert.Equal(t, "r1", run.ID)
	runner.AssertExpectations(t)
}

// Regression: manual_trigger = false locks start/stop/restart against a
// manual start from every front door — REST, UI, TUI, and CLI all route
// through StartTask, for a service or a plain task alike.
func TestStartTask_ManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: false},
	}
	svc := makeRunService(tasks, repo, runner)

	_, err := svc.StartTask(context.Background(), "svc", model.TriggeredByAPI, 0)
	assert.ErrorIs(t, err, ErrManualTriggerDisabled)
	runner.AssertNotCalled(t, "StartService", "svc")
}

// ---- StopRun ----

func TestStopRun_RunNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	repo.On("GetRun", mock.Anything, "run-999").Return(nil, storage.ErrNotFound)

	err := svc.StopRun(context.Background(), "run-999")
	assert.ErrorIs(t, err, ErrRunNotFound)
	repo.AssertExpectations(t)
}

func TestStopRun_NotRunning(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-1", Status: model.PhaseEnded}
	repo.On("GetRun", mock.Anything, "run-1").Return(run, nil)

	err := svc.StopRun(context.Background(), "run-1")
	assert.ErrorIs(t, err, ErrNotRunning)
	repo.AssertExpectations(t)
}

func TestStopRun_Success(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-1", Status: model.PhaseRunning}
	repo.On("GetRun", mock.Anything, "run-1").Return(run, nil)
	runner.On("TerminateRun", "run-1").Return(nil)

	err := svc.StopRun(context.Background(), "run-1")
	assert.NoError(t, err)
	repo.AssertExpectations(t)
	runner.AssertExpectations(t)
}

func TestStopRun_TerminateError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-1", Status: model.PhaseRunning}
	repo.On("GetRun", mock.Anything, "run-1").Return(run, nil)

	termErr := errors.New("terminate failed")
	runner.On("TerminateRun", "run-1").Return(termErr)

	err := svc.StopRun(context.Background(), "run-1")
	assert.ErrorIs(t, err, termErr)
	repo.AssertExpectations(t)
	runner.AssertExpectations(t)
}

// A run of a manual_trigger = false task is as locked as the task itself.
func TestStopRun_ManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{
		"locked": {Name: "locked", ManualTrigger: false},
	}, repo, runner)

	repo.On("GetRun", mock.Anything, "run-1").Return(&model.Run{ID: "run-1", TaskName: "locked", Status: model.PhaseRunning}, nil)

	err := svc.StopRun(context.Background(), "run-1")
	assert.ErrorIs(t, err, ErrManualTriggerDisabled)
	runner.AssertNotCalled(t, "TerminateRun", "run-1")
}

// A run whose task is not in the registry (ad-hoc station run, or removed by a
// reload) has no TOML lock, so it stays stoppable.
func TestStopRun_UnknownTaskStillStoppable(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	repo.On("GetRun", mock.Anything, "run-1").Return(&model.Run{ID: "run-1", TaskName: "adhoc-1", Status: model.PhaseRunning}, nil)
	runner.On("TerminateRun", "run-1").Return(nil)

	assert.NoError(t, svc.StopRun(context.Background(), "run-1"))
	runner.AssertExpectations(t)
}

// ---- DeleteRun ----

func TestDeleteRun_RunNotFound(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	repo.On("GetRun", mock.Anything, "missing").Return(nil, storage.ErrNotFound)

	err := svc.DeleteRun(context.Background(), "missing")
	assert.ErrorIs(t, err, ErrRunNotFound)
	repo.AssertExpectations(t)
}

func TestDeleteRun_RunningRun_RejectsWithConflict(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-1", Status: model.PhaseRunning}
	repo.On("GetRun", mock.Anything, "run-1").Return(run, nil)

	err := svc.DeleteRun(context.Background(), "run-1")
	assert.ErrorIs(t, err, ErrCannotDeleteActiveRun)
	repo.AssertExpectations(t)
	// DeleteRun must not be invoked when the run is active.
	repo.AssertNotCalled(t, "DeleteRun", mock.Anything)
}

func TestDeleteRun_PendingRun_RejectsWithConflict(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-2", Status: model.PhasePending}
	repo.On("GetRun", mock.Anything, "run-2").Return(run, nil)

	err := svc.DeleteRun(context.Background(), "run-2")
	assert.ErrorIs(t, err, ErrCannotDeleteActiveRun)
	repo.AssertExpectations(t)
	repo.AssertNotCalled(t, "DeleteRun", mock.Anything)
}

func TestDeleteRun_EndedRun_Succeeds(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-3", TaskName: "t", Status: model.PhaseEnded}
	repo.On("GetRun", mock.Anything, "run-3").Return(run, nil)
	repo.On("ResolveSelectorIDs", mock.Anything, mock.Anything, mock.Anything).Return([]storage.RunRef{}, nil)
	repo.On("SoftDeleteRuns", mock.Anything, mock.MatchedBy(func(sel model.RunSelector) bool {
		return !sel.MatchAll && len(sel.IDs) == 1 && sel.IDs[0] == "run-3"
	}), mock.Anything).Return([]storage.RunRef{{ID: "run-3", TaskName: "t"}}, nil)

	err := svc.DeleteRun(context.Background(), "run-3")
	assert.NoError(t, err)
	repo.AssertExpectations(t)
}

func TestStopRun_RunPending_NotRunning(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{}, repo, runner)

	run := &model.Run{ID: "run-1", Status: model.PhasePending}
	repo.On("GetRun", mock.Anything, "run-1").Return(run, nil)

	err := svc.StopRun(context.Background(), "run-1")
	assert.ErrorIs(t, err, ErrNotRunning)
	repo.AssertExpectations(t)
}

// ---- bulkCancel ----

func TestBulkCancel_InvalidSelector(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)

	// Both IDs and MatchAll set — invalid.
	_, err := svc.bulkCancel(t.Context(), model.RunSelector{MatchAll: true, IDs: []string{"a"}})
	assert.Error(t, err)
}

func TestBulkCancel_TerminatesEachResolvedRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)

	sel := model.RunSelector{IDs: []string{"a", "b", "c"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, string(model.PhaseRunning)).Return(
		[]storage.RunRef{
			{ID: "a", TaskName: "t1"},
			{ID: "b", TaskName: "t1"},
			{ID: "c", TaskName: "t2"},
		}, nil)
	runner.On("TerminateRun", "a").Return(nil)
	runner.On("TerminateRun", "b").Return(errors.New("already gone"))
	runner.On("TerminateRun", "c").Return(nil)

	signalled, err := svc.bulkCancel(t.Context(), sel)
	require.NoError(t, err)
	// Only two succeeded; the middle one returned an error.
	assert.Equal(t, 2, signalled)
	repo.AssertExpectations(t)
	runner.AssertExpectations(t)
}

func TestBulkCancel_SkipsManualTriggerDisabled(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(map[string]*model.Task{
		"locked": {Name: "locked", ManualTrigger: false},
		"open":   {Name: "open", ManualTrigger: true},
	}, repo, runner)

	sel := model.RunSelector{IDs: []string{"a", "b"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, string(model.PhaseRunning)).Return(
		[]storage.RunRef{{ID: "a", TaskName: "locked"}, {ID: "b", TaskName: "open"}}, nil)
	runner.On("TerminateRun", "b").Return(nil)

	signalled, err := svc.bulkCancel(t.Context(), sel)
	require.NoError(t, err)
	assert.Equal(t, 1, signalled)
	runner.AssertNotCalled(t, "TerminateRun", "a")
}

func TestBulkCancel_ResolveError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)

	sel := model.RunSelector{IDs: []string{"a"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, string(model.PhaseRunning)).Return(nil, errors.New("db boom"))

	_, err := svc.bulkCancel(t.Context(), sel)
	assert.Error(t, err)
	repo.AssertExpectations(t)
}

// ---- bulkRerun ----

func TestBulkRerun_InvalidSelector(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)

	_, err := svc.bulkRerun(t.Context(), model.RunSelector{}) // empty IDs + not MatchAll
	assert.Error(t, err)
}

func TestBulkRerun_TriggersOnePerTaskAndDedupes(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"alpha": {Name: "alpha", ManualTrigger: true, Kind: model.KindTask, Parameters: []model.TaskParam{
			{Kind: model.ParamArg, Key: "source"},
		}},
		"beta":  {Name: "beta", ManualTrigger: true, Kind: model.KindTask},
		"svc":   {Name: "svc", ManualTrigger: true, Kind: model.KindService},
		"noapi": {Name: "noapi", ManualTrigger: false, Kind: model.KindTask},
	}
	svc := makeRunService(tasks, repo, runner)

	sel := model.RunSelector{IDs: []string{"r1", "r2", "r3", "r4", "r5"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, "").Return([]storage.RunRef{
		{ID: "r1", TaskName: "alpha"},
		{ID: "r2", TaskName: "alpha"},
		{ID: "r3", TaskName: "beta"},
		{ID: "r4", TaskName: "svc"},   // service task — should be skipped
		{ID: "r5", TaskName: "noapi"}, // ManualTrigger=false — skipped
	}, nil)
	// The representative run per task (first seen) is loaded so its params carry
	// forward. r1 represents alpha, r3 represents beta.
	repo.On("GetRun", mock.Anything, "r1").Return(&model.Run{ID: "r1", Params: map[string]string{"source": "/data"}}, nil)
	repo.On("GetRun", mock.Anything, "r3").Return(&model.Run{ID: "r3"}, nil)
	carriedSource := "/data"
	runner.On("TriggerRunWithOptions", "alpha", runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
		Params:      map[string]*string{"source": &carriedSource},
	}).Return(&model.Run{ID: "newA"}, nil)
	runner.On("TriggerRunWithOptions", "beta", runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
	}).Return(&model.Run{ID: "newB"}, nil)

	out, err := svc.bulkRerun(t.Context(), sel)
	require.NoError(t, err)
	require.Len(t, out, 2)
	assert.Equal(t, "alpha", out[0].TaskName)
	assert.Equal(t, "newA", out[0].RunID)
	assert.Equal(t, "beta", out[1].TaskName)
	assert.Equal(t, "newB", out[1].RunID)
	repo.AssertExpectations(t)
	runner.AssertExpectations(t)
}

func TestBulkRerun_TriggerErrorIsSkipped(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"alpha": {Name: "alpha", ManualTrigger: true, Kind: model.KindTask},
	}
	svc := makeRunService(tasks, repo, runner)

	sel := model.RunSelector{IDs: []string{"r1"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, "").Return([]storage.RunRef{
		{ID: "r1", TaskName: "alpha"},
	}, nil)
	repo.On("GetRun", mock.Anything, "r1").Return(&model.Run{ID: "r1"}, nil)
	runner.On("TriggerRunWithOptions", "alpha", runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
	}).Return(nil, errors.New("trigger boom"))

	out, err := svc.bulkRerun(t.Context(), sel)
	require.NoError(t, err)
	assert.Empty(t, out)
}

// ---- huma bulk handlers ----

func TestHumaBulkCancelRuns_SignalsTroughService(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)

	sel := model.RunSelector{IDs: []string{"r1"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, string(model.PhaseRunning)).Return(
		[]storage.RunRef{{ID: "r1", TaskName: "t"}}, nil)
	runner.On("TerminateRun", "r1").Return(nil)

	srv := &Server{runService: svc}
	out, err := srv.humaBulkStopRuns(context.Background(), &BulkRunSelectorInput{Body: sel})
	require.NoError(t, err)
	assert.Equal(t, 1, out.Body.Affected)
}

func TestHumaBulkCancelRuns_InvalidSelectorReturnsError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)
	srv := &Server{runService: svc}

	_, err := srv.humaBulkStopRuns(context.Background(),
		&BulkRunSelectorInput{Body: model.RunSelector{MatchAll: true, IDs: []string{"x"}}})
	assert.Error(t, err)
}

func TestHumaBulkRerunRuns_ReturnsTriggeredList(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"alpha": {Name: "alpha", ManualTrigger: true, Kind: model.KindTask},
	}
	svc := makeRunService(tasks, repo, runner)

	sel := model.RunSelector{IDs: []string{"r1"}}
	repo.On("ResolveSelectorIDs", mock.Anything, sel, "").Return(
		[]storage.RunRef{{ID: "r1", TaskName: "alpha"}}, nil)
	repo.On("GetRun", mock.Anything, "r1").Return(&model.Run{ID: "r1"}, nil)
	runner.On("TriggerRunWithOptions", "alpha", runtime.TriggerRunOptions{
		TriggeredBy: model.TriggeredByAPI,
	}).Return(&model.Run{ID: "newA"}, nil)

	srv := &Server{runService: svc}
	out, err := srv.humaBulkRerunRuns(context.Background(), &BulkRunSelectorInput{Body: sel})
	require.NoError(t, err)
	require.Len(t, out.Body.Triggered, 1)
	assert.Equal(t, "alpha", out.Body.Triggered[0].TaskName)
	assert.Equal(t, "newA", out.Body.Triggered[0].RunID)
}

func TestHumaBulkRerunRuns_InvalidSelectorReturnsError(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	svc := makeRunService(nil, repo, runner)
	srv := &Server{runService: svc}

	_, err := srv.humaBulkRerunRuns(context.Background(),
		&BulkRunSelectorInput{Body: model.RunSelector{}})
	assert.Error(t, err)
}

// TestDeleteRuns_ActiveRunsRejectedConsistently pins the single/bulk delete
// contract: an active run is never deleted, and the caller is always told —
// bulk deletes the terminal rows and reports the active IDs as skipped, while
// single-delete returns a hard rejection. Uses real storage so the actual
// PhaseEnded soft-delete filter and the pending+running resolve are exercised.
func TestDeleteRuns_ActiveRunsRejectedConsistently(t *testing.T) {
	ctx := t.Context()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	ended := &model.Run{ID: "run-ended", TaskName: "t", Status: model.PhaseEnded, EndReason: model.EndReasonPtr(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI, CreatedAt: now}
	running := &model.Run{ID: "run-running", TaskName: "t", Status: model.PhaseRunning, TriggeredBy: model.TriggeredByAPI, CreatedAt: now}
	pending := &model.Run{ID: "run-pending", TaskName: "t", Status: model.PhasePending, TriggeredBy: model.TriggeredByAPI, CreatedAt: now}
	for _, r := range []*model.Run{ended, running, pending} {
		require.NoError(t, db.CreateRun(ctx, r))
	}

	svc := newRunService(db, nil, runtime.NewTaskRegistry(nil), nil, events.NewEventBus())

	deleted, skipped, err := svc.bulkSoftDelete(ctx,
		model.RunSelector{IDs: []string{ended.ID, running.ID, pending.ID}})
	require.NoError(t, err)
	assert.Equal(t, []string{ended.ID}, deleted, "only the terminal run is deleted")
	assert.ElementsMatch(t, []string{running.ID, pending.ID}, skipped)

	// Single-delete of an active run stays a hard rejection.
	assert.ErrorIs(t, svc.DeleteRun(ctx, running.ID), ErrCannotDeleteActiveRun)
}

// A match-all delete reports every run it deleted, including ones the UI never
// loaded, so undoing it with those IDs restores all of them, not a page.
func TestBulkSoftDelete_MatchAllReturnsIDsForUndo(t *testing.T) {
	ctx := t.Context()
	db, err := storage.New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	now := time.Now()
	var ids []string
	for i := range 5 {
		r := &model.Run{ID: fmt.Sprintf("run-%d", i), TaskName: "t", Status: model.PhaseEnded, EndReason: model.EndReasonPtr(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI, CreatedAt: now}
		require.NoError(t, db.CreateRun(ctx, r))
		ids = append(ids, r.ID)
	}

	svc := newRunService(db, nil, runtime.NewTaskRegistry(nil), nil, events.NewEventBus())

	deleted, _, err := svc.bulkSoftDelete(ctx, model.RunSelector{
		MatchAll:  true,
		Filter:    model.RunFilter{TaskName: "t"},
		ExceptIDs: []string{"run-0"},
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, ids[1:], deleted)

	restored, err := svc.bulkRestore(ctx, model.RunSelector{IDs: deleted})
	require.NoError(t, err)
	assert.Equal(t, 4, restored)
}

// ---- wait on start/stop/restart ----

// start with wait on a task that already has a run in flight follows that run
// to its end instead of triggering a second one.
func TestStartTask_WaitFollowsActiveRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	bus := events.NewEventBus()
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunServiceWithBus(tasks, repo, runner, bus)

	reason := model.ReasonSuccess
	ended := &model.Run{ID: "active", TaskName: "t", Status: model.PhaseEnded, EndReason: &reason}
	runner.On("GetActiveRuns", "t").Return([]*runtime.ActiveRun{{Run: &model.Run{ID: "active", Status: model.PhaseRunning}}}).
		Run(func(mock.Arguments) {
			go bus.Publish(events.EventRunCompleted, events.RunEvent{Run: ended})
		})
	repo.On("GetRun", mock.Anything, "active").Return(ended, nil).Maybe()

	run, err := svc.StartTask(context.Background(), "t", model.TriggeredByAPI, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "active", run.ID)
	assert.Equal(t, model.PhaseEnded, run.Status)
	runner.AssertNotCalled(t, "TriggerRunWithOptions", mock.Anything, mock.Anything)
}

// A service's instances never end on their own, so waiting on start/restart
// is rejected up front rather than hanging until the timeout.
func TestStartRestartService_WaitUnsupported(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true}}
	svc := makeRunService(tasks, repo, runner)

	_, err := svc.StartTask(context.Background(), "svc", model.TriggeredByAPI, time.Second)
	assert.ErrorIs(t, err, ErrWaitUnsupported)
	_, err = svc.RestartTask(context.Background(), "svc", model.TriggeredByAPI, time.Second)
	assert.ErrorIs(t, err, ErrWaitUnsupported)
	runner.AssertNotCalled(t, "StartService", "svc")
	runner.AssertNotCalled(t, "RestartServiceInstances", "svc")
}

func TestStopTask_WaitReturnsOnceDrained(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{"svc": {Name: "svc", Kind: model.KindService, ManualTrigger: true}}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopService", "svc").Return(nil)
	runner.On("GetActiveRunCount", "svc").Return(2).Once()
	runner.On("GetActiveRunCount", "svc").Return(0)

	require.NoError(t, svc.StopTask(context.Background(), "svc", 5*time.Second))
	runner.AssertExpectations(t)
}

func TestStopTask_WaitTimesOut(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{"t": {Name: "t", Kind: model.KindTask, ManualTrigger: true}}
	svc := makeRunService(tasks, repo, runner)

	runner.On("StopTask", "t").Return(nil)
	runner.On("GetActiveRunCount", "t").Return(1)

	assert.ErrorIs(t, svc.StopTask(context.Background(), "t", 20*time.Millisecond), ErrStopDidNotDrain)
}

// Station mode builds no scheduler, and the daemon hands the nil
// *runtime.Scheduler straight into the server. Listing a cron task must still
// work (no next run, nothing paused) instead of dereferencing it.
func TestListTasks_NilSchedulerWithCronTask(t *testing.T) {
	var sched *runtime.Scheduler
	tasks := map[string]*model.Task{"nightly": {Name: "nightly", Cron: "0 3 * * *", ManualTrigger: true}}
	svc := newRunService(new(testutil.MockRunRepository), nil, runtime.NewTaskRegistry(tasks), sched, events.NewEventBus())

	got := svc.ListTasks(context.Background())
	require.Len(t, got, 1)
	assert.Nil(t, got[0].NextRunAt)
	assert.Nil(t, got[0].PausedAt)
}

func TestListTasks_AttachesLiveUsage(t *testing.T) {
	tasks := map[string]*model.Task{"busy": {Name: "busy"}, "idle": {Name: "idle"}}
	svc := newRunService(new(testutil.MockRunRepository), nil, runtime.NewTaskRegistry(tasks), nil, nil)
	svc.taskUsage = func() map[string]model.ResourceUsage {
		return map[string]model.ResourceUsage{"busy": {CPUPercent: 50, MemoryBytes: 2048}}
	}

	got := svc.ListTasks(context.Background())
	require.Len(t, got, 2)
	assert.Equal(t, &model.ResourceUsage{CPUPercent: 50, MemoryBytes: 2048}, got[0].Usage)
	assert.Nil(t, got[1].Usage)

	one, err := svc.GetTask(context.Background(), "busy")
	require.NoError(t, err)
	assert.Equal(t, int64(2048), one.Usage.MemoryBytes)
}

// TestListTasks_ServiceStopped pins that the task DTO carries the daemon's
// operator-stop state, so a dashboard reload offers Start, not Restart.
func TestListTasks_ServiceStopped(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"job":     {Name: "job", Kind: model.KindTask},
		"running": {Name: "running", Kind: model.KindService},
		"stopped": {Name: "stopped", Kind: model.KindService},
	}
	svc := makeRunService(tasks, repo, runner)

	runner.On("ServiceSnapshot", "running").Return(model.ServiceSnapshot{State: model.ServiceRunning}, true)
	runner.On("ServiceSnapshot", "stopped").Return(model.ServiceSnapshot{State: model.ServiceStopped}, true)

	got := map[string]bool{}
	for _, tr := range svc.ListTasks(context.Background()) {
		got[tr.Name] = tr.ServiceStopped
	}
	assert.Equal(t, map[string]bool{"job": false, "running": false, "stopped": true}, got)

	one, err := svc.GetTask(context.Background(), "stopped")
	require.NoError(t, err)
	assert.True(t, one.ServiceStopped)
	runner.AssertNotCalled(t, "ServiceSnapshot", "job")
}

// The task DTO carries the newest started run, the run command, and each
// service instance's state, so the task page can say what is going on without
// a second request.
func TestListTasks_LastRunRunCommandAndService(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	runner := new(mockTaskRunner)
	tasks := map[string]*model.Task{
		"job": {Name: "job", Kind: model.KindTask, Run: "echo hi"},
		"svc": {Name: "svc", Kind: model.KindService, Run: "./worker"},
	}
	svc := newRunService(repo, runner, runtime.NewTaskRegistry(tasks), nil, events.NewEventBus())

	last := model.Run{ID: "01J", TaskName: "job", IsFailure: true}
	repo.On("LastRuns", mock.Anything, mock.Anything).Return(map[string]model.Run{"job": last}, nil)
	exit := 137
	runner.On("ServiceSnapshot", "svc").Return(model.ServiceSnapshot{
		State: model.ServiceDegraded, DesiredInstances: 2, RunningInstances: 1,
		Instances: []model.ServiceInstanceStatus{
			{Index: 0, State: model.ServiceInstanceRunning},
			{Index: 1, State: model.ServiceInstanceRestarting, RestartCount: 3, StartFails: 3, LastExitCode: &exit},
		},
	}, true)

	got := svc.ListTasks(context.Background())
	require.Len(t, got, 2)
	job, service := got[0], got[1]
	assert.Equal(t, "echo hi", job.RunCommand)
	require.NotNil(t, job.LastRun)
	assert.True(t, job.LastRun.IsFailure)
	assert.Nil(t, job.Service)

	assert.Nil(t, service.LastRun)
	require.NotNil(t, service.Service)
	assert.Equal(t, model.ServiceDegraded, service.Service.State)
	require.Len(t, service.Service.Instances, 2)
	assert.Equal(t, 3, service.Service.Instances[1].StartFails)
	assert.Equal(t, &exit, service.Service.Instances[1].LastExitCode)
}

// A storage error costs only the lastRun field; the task list still loads.
func TestListTasks_LastRunErrorKeepsList(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	tasks := map[string]*model.Task{"job": {Name: "job"}}
	svc := newRunService(repo, nil, runtime.NewTaskRegistry(tasks), nil, events.NewEventBus())
	repo.On("LastRuns", mock.Anything, mock.Anything).Return(nil, errors.New("disk on fire"))

	got := svc.ListTasks(context.Background())
	require.Len(t, got, 1)
	assert.Nil(t, got[0].LastRun)
}

// A task with a run in progress also reports the run that ended before it, so
// the overview can keep a failure on screen while the next run goes. Only the
// tasks with a run in progress are looked up again.
func TestListTasks_LastEndedRun(t *testing.T) {
	repo := new(testutil.MockRunRepository)
	tasks := map[string]*model.Task{"busy": {Name: "busy"}, "idle": {Name: "idle"}}
	svc := newRunService(repo, nil, runtime.NewTaskRegistry(tasks), nil, events.NewEventBus())

	running := model.Run{ID: "02", TaskName: "busy", Status: model.PhaseRunning}
	failed := model.Run{ID: "01", TaskName: "busy", Status: model.PhaseEnded, IsFailure: true}
	done := model.Run{ID: "03", TaskName: "idle", Status: model.PhaseEnded}
	repo.On("LastRuns", mock.Anything, mock.Anything).Return(map[string]model.Run{"busy": running, "idle": done}, nil)
	repo.On("LastEndedRuns", mock.Anything, []string{"busy"}).Return(map[string]model.Run{"busy": failed}, nil)

	got := svc.ListTasks(context.Background())
	require.Len(t, got, 2)
	busy, idle := got[0], got[1]
	assert.Equal(t, "02", busy.LastRun.ID)
	require.NotNil(t, busy.LastEndedRun)
	assert.Equal(t, "01", busy.LastEndedRun.ID)
	require.NotNil(t, idle.LastEndedRun)
	assert.Equal(t, "03", idle.LastEndedRun.ID)
	repo.AssertExpectations(t)
}
