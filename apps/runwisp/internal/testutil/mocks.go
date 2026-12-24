// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package testutil holds the fakes and helpers shared by the daemon's tests.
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

// MockRunRepository is a testify mock. A method it doesn't define panics
// through the nil interface: no test expects the call.
type MockRunRepository struct {
	storage.RunRepository
	mock.Mock
}

func (m *MockRunRepository) GetRun(ctx context.Context, id string) (*model.Run, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.Run), args.Error(1)
}

// LastRuns reports no runs unless the test expects the call: most tests that
// list tasks don't care.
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

func (m *MockRunRepository) ChatRuns(ctx context.Context, chatID string) ([]model.Run, error) {
	args := m.Called(ctx, chatID)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) QueryRuns(ctx context.Context, q storage.RunQuery) ([]model.Run, error) {
	args := m.Called(ctx, q)
	return args.Get(0).([]model.Run), args.Error(1)
}

func (m *MockRunRepository) ListRuns(ctx context.Context, q storage.RunQuery) ([]model.Run, int64, error) {
	args := m.Called(ctx, q)
	return args.Get(0).([]model.Run), args.Get(1).(int64), args.Error(2)
}

func (m *MockRunRepository) SelectOldRunIDs(ctx context.Context, task *model.Task) ([]string, error) {
	args := m.Called(ctx, task)
	return args.Get(0).([]string), args.Error(1)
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

func (m *MockRunRepository) MarkCrashedRuns(ctx context.Context, endedAt time.Time) (int64, error) {
	args := m.Called(ctx, endedAt)
	return args.Get(0).(int64), args.Error(1)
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

type NoExecutorHooks struct{}

func (NoExecutorHooks) SetRunWatcher(executor.RunWatcher)                              {}
func (NoExecutorHooks) SetRunUpdateCallback(func(*model.Run))                          {}
func (NoExecutorHooks) SetOnProcessStarted(func(runID string, proc *executor.Process)) {}
func (NoExecutorHooks) SetAgentHooks(executor.AgentHooks)                              {}
func (NoExecutorHooks) ForgetTask(*model.Task)                                         {}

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

// cancelledResult classifies a cancelled context as the real executor does.
func cancelledResult(err error) *executor.ExecuteResult {
	return &executor.ExecuteResult{
		ExitCode: -1,
		Error:    err,
		TimedOut: errors.Is(err, context.DeadlineExceeded),
		Stopped:  errors.Is(err, context.Canceled),
	}
}

// GateExecutor blocks each Execute until the test releases it or the run is
// cancelled, so a test can overlap runs without sleeping.
type GateExecutor struct {
	NoExecutorHooks

	// Result is returned on a normal release; nil means exit code 0.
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
	// Selecting on ctx keeps the run killable when a test starts more runs than the
	// buffer holds. A plain send would hang the manager's shutdown.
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

// WaitStarted returns the ID of the next run that began, or fails on timeout.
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

// ReleaseAll unblocks every Execute, now and later. Call it only once.
func (g *GateExecutor) ReleaseAll() { close(g.gate) }

func (g *GateExecutor) Calls() int { return int(g.calls.Load()) }
