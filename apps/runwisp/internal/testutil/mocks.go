// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package testutil

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/executor"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
	"github.com/stretchr/testify/mock"
)

// MockRunRepository is a testify mock for storage.RunRepository.
type MockRunRepository struct {
	mock.Mock
}

func (m *MockRunRepository) CreateRun(ctx context.Context, run *model.Run) error {
	args := m.Called(ctx, run)
	return args.Error(0)
}

func (m *MockRunRepository) UpdateRun(ctx context.Context, run *model.Run) error {
	args := m.MethodCalled("UpdateRun", ctx, run)
	return args.Error(0)
}

func (m *MockRunRepository) GetRun(ctx context.Context, id string) (*model.Run, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.Run), args.Error(1)
}

// LastRuns reports no runs unless the test expects the call: only the
// task list's lastRun field uses it, and most tests listing tasks don't care.
func (m *MockRunRepository) LastRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error) {
	if !slices.ContainsFunc(m.ExpectedCalls, func(c *mock.Call) bool { return c.Method == "LastRuns" }) {
		return map[string]model.Run{}, nil
	}
	args := m.Called(ctx, taskNames)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(map[string]model.Run), args.Error(1)
}

// LastEndedRuns reports no runs unless the test expects the call, as LastRuns.
func (m *MockRunRepository) LastEndedRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error) {
	if !slices.ContainsFunc(m.ExpectedCalls, func(c *mock.Call) bool { return c.Method == "LastEndedRuns" }) {
		return map[string]model.Run{}, nil
	}
	args := m.Called(ctx, taskNames)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(map[string]model.Run), args.Error(1)
}

func (m *MockRunRepository) GetRunByExecutionID(ctx context.Context, executionID string) (*model.Run, error) {
	args := m.Called(ctx, executionID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.Run), args.Error(1)
}

func (m *MockRunRepository) ChatRuns(ctx context.Context, chatID string) ([]model.Run, error) {
	args := m.Called(ctx, chatID)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) CountRunsFiltered(ctx context.Context, filter model.RunFilter, collapseSkips bool) (int64, error) {
	args := m.Called(ctx, filter, collapseSkips)
	return args.Get(0).(int64), args.Error(1)
}

func (m *MockRunRepository) QueryRuns(ctx context.Context, q storage.RunQuery) ([]model.Run, error) {
	args := m.Called(ctx, q)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) ListRuns(ctx context.Context, q storage.RunQuery) ([]model.Run, int64, error) {
	args := m.Called(ctx, q)
	return args.Get(0).([]model.Run), args.Get(1).(int64), args.Error(2)
}

func (m *MockRunRepository) SelectOldRuns(ctx context.Context, task *model.Task) ([]model.Run, error) {
	args := m.Called(ctx, task)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) ListLogSearchRuns(ctx context.Context, task string, limit int, boundary storage.LogSearchBoundary) ([]storage.LogSearchRun, error) {
	args := m.Called(ctx, task, limit, boundary)
	return args.Get(0).([]storage.LogSearchRun), args.Error(1)
}

func (m *MockRunRepository) ClaimRetentionDeletes(ctx context.Context, ids []string) ([]storage.RunRef, error) {
	args := m.Called(ctx, ids)
	return args.Get(0).([]storage.RunRef), args.Error(1)
}

func (m *MockRunRepository) ListPendingRetentionDeletes(ctx context.Context) ([]storage.RunRef, error) {
	args := m.Called(ctx)
	return args.Get(0).([]storage.RunRef), args.Error(1)
}

func (m *MockRunRepository) DeleteRunsByIDs(ctx context.Context, ids []string) error {
	args := m.Called(ctx, ids)
	return args.Error(0)
}

func (m *MockRunRepository) GetRunningRuns(ctx context.Context) ([]model.Run, error) {
	args := m.Called(ctx)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) MarkCrashedRuns(ctx context.Context) (int64, error) {
	args := m.Called(ctx)
	return args.Get(0).(int64), args.Error(1)
}

func (m *MockRunRepository) GetPendingRuns(ctx context.Context) ([]model.Run, error) {
	args := m.Called(ctx)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) ForgetTaskRegistrationsExcept(ctx context.Context, keep []string) error {
	args := m.Called(ctx, keep)
	return args.Error(0)
}

func (m *MockRunRepository) GetRunActivity(ctx context.Context, since time.Time, hours int) (*model.RunActivity, error) {
	args := m.Called(ctx, since, hours)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.RunActivity), args.Error(1)
}

func (m *MockRunRepository) GetRunSummary(ctx context.Context) (*model.RunSummary, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.RunSummary), args.Error(1)
}

func (m *MockRunRepository) EnsureTaskRegistered(ctx context.Context, taskName string, firstSeen time.Time, paused bool) (bool, error) {
	args := m.Called(ctx, taskName, firstSeen, paused)
	return args.Bool(0), args.Error(1)
}

func (m *MockRunRepository) MarkTaskUnscheduled(ctx context.Context, taskName string) error {
	args := m.Called(ctx, taskName)
	return args.Error(0)
}

func (m *MockRunRepository) AdvanceTaskRegistrationAnchor(ctx context.Context, taskName string, at time.Time) error {
	args := m.Called(ctx, taskName, at)
	return args.Error(0)
}

func (m *MockRunRepository) GetTaskRegistration(ctx context.Context, taskName string) (*model.TaskRegistration, error) {
	args := m.Called(ctx, taskName)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.TaskRegistration), args.Error(1)
}

func (m *MockRunRepository) GetTaskBootID(ctx context.Context, taskName string) (string, error) {
	args := m.Called(ctx, taskName)
	return args.String(0), args.Error(1)
}

func (m *MockRunRepository) SetTaskBootID(ctx context.Context, taskName, bootID string) error {
	args := m.Called(ctx, taskName, bootID)
	return args.Error(0)
}

func (m *MockRunRepository) SoftDeleteRuns(ctx context.Context, sel model.RunSelector, deletedAt time.Time) ([]storage.RunRef, error) {
	args := m.Called(ctx, sel, deletedAt)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]storage.RunRef), args.Error(1)
}

func (m *MockRunRepository) RestoreRuns(ctx context.Context, sel model.RunSelector) ([]model.Run, error) {
	args := m.Called(ctx, sel)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) ResolveSelectorIDs(ctx context.Context, sel model.RunSelector, statusFilter string) ([]storage.RunRef, error) {
	args := m.Called(ctx, sel, statusFilter)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]storage.RunRef), args.Error(1)
}

func (m *MockRunRepository) ClaimExpiredSoftDeletes(ctx context.Context, ttl time.Duration) ([]storage.RunRef, error) {
	args := m.Called(ctx, ttl)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]storage.RunRef), args.Error(1)
}

func (m *MockRunRepository) Close() error {
	args := m.Called()
	return args.Error(0)
}

// NoExecutorHooks supplies no-op executor.Executor hook setters; embed it in a
// fake executor that has nothing to do with the run manager's callbacks.
type NoExecutorHooks struct{}

func (NoExecutorHooks) SetRunWatcher(executor.RunWatcher)                              {}
func (NoExecutorHooks) SetRunUpdateCallback(func(*model.Run))                          {}
func (NoExecutorHooks) SetOnProcessStarted(func(runID string, proc *executor.Process)) {}
func (NoExecutorHooks) SetAgentHooks(executor.AgentHooks)                              {}
func (NoExecutorHooks) ForgetTask(*model.Task)                                         {}

// MockExecutor is a testify mock for executor.Executor.
type MockExecutor struct {
	mock.Mock
	NoExecutorHooks
}

func (m *MockExecutor) Execute(ctx context.Context, task *model.Task, run *model.Run) *executor.ExecuteResult {
	args := m.Called(ctx, task, run)

	if len(args) > 1 {
		if d, ok := args.Get(1).(time.Duration); ok {
			select {
			case <-ctx.Done():
				return cancelledResult(ctx.Err())
			case <-time.After(d):
			}
		}
	} else {
		select {
		case <-ctx.Done():
			return cancelledResult(ctx.Err())
		default:
		}
	}

	return args.Get(0).(*executor.ExecuteResult)
}

// cancelledResult mirrors the real executor's classification of a cancelled
// context: DeadlineExceeded → TimedOut, Canceled → Stopped.
func cancelledResult(err error) *executor.ExecuteResult {
	return &executor.ExecuteResult{
		ExitCode: -1,
		Error:    err,
		TimedOut: errors.Is(err, context.DeadlineExceeded),
		Stopped:  errors.Is(err, context.Canceled),
	}
}

// GateExecutor is a deterministic executor.Executor for concurrency tests.
// Each Execute call announces its run ID on a channel and then blocks until
// the test releases it (or the run's context is cancelled). This lets a test
// hold a run "in flight" while it triggers overlapping runs and asserts on
// concurrency policy — with no sleeps to guess at timing.
type GateExecutor struct {
	NoExecutorHooks

	// Result is returned when Execute is released normally. Defaults to a clean
	// exit-0 result when nil.
	Result *executor.ExecuteResult

	started chan string
	gate    chan struct{}
	calls   atomic.Int32
}

func NewGateExecutor() *GateExecutor {
	return &GateExecutor{
		started: make(chan string, 64),
		gate:    make(chan struct{}),
	}
}

func (g *GateExecutor) Execute(ctx context.Context, _ *model.Task, run *model.Run) *executor.ExecuteResult {
	g.calls.Add(1)
	// The started-send must itself honour cancellation: if a test produces more
	// starts than the buffer holds without draining them, an unconditional send
	// would block here forever — immune to ctx cancellation — and hang the
	// manager's shutdown drain. Selecting on ctx.Done() keeps the run killable.
	select {
	case g.started <- run.ID:
	case <-ctx.Done():
		return cancelledResult(ctx.Err())
	}
	select {
	case <-g.gate:
		if g.Result != nil {
			return g.Result
		}
		return &executor.ExecuteResult{ExitCode: 0}
	case <-ctx.Done():
		return cancelledResult(ctx.Err())
	}
}

// WaitStarted blocks until a run reports it has begun executing, returning its
// ID. It fails the test on timeout so a wiring bug surfaces as a clear failure
// rather than a hang.
func (g *GateExecutor) WaitStarted(t *testing.T) string {
	t.Helper()
	select {
	case id := <-g.started:
		return id
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a run to start executing")
		return ""
	}
}

// ReleaseAll unblocks every in-flight and future Execute call. Idempotent
// only once — call it a single time per executor.
func (g *GateExecutor) ReleaseAll() { close(g.gate) }

// Calls reports how many times Execute has been invoked.
func (g *GateExecutor) Calls() int { return int(g.calls.Load()) }
