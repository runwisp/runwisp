// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package station

import (
	"context"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/runtime"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// TaskRunner is the part of runtime.TaskManager the station uses. The methods
// are documented there.
type TaskRunner interface {
	GetTask(taskName string) (*model.Task, bool)
	ListServiceTasks() []*model.Task
	UpsertTask(task *model.Task)
	MutateTask(taskName string, mutate func(*model.Task) error) (found bool, err error)
	// RemoveTask backs service:remove: a station-declared service is never in the
	// TOML, so no reload removes it.
	RemoveTask(taskName string)
	TriggerRunWithOptions(taskName string, options runtime.TriggerRunOptions) (*model.Run, error)
	StopRunByExecutionID(executionID string, grace time.Duration, force bool) error
	StartServiceInstances(taskName string, triggeredBy model.TriggeredBy) error
	StartService(taskName string) error
	StopService(taskName string) error
	RestartServiceInstances(taskName string) error
	ServiceSnapshot(taskName string) (model.ServiceSnapshot, bool)
}

type ExternalRunGetter interface {
	// GetRunByExecutionID returns storage.ErrNotFound when no run has that id.
	GetRunByExecutionID(ctx context.Context, executionID string) (*model.Run, error)
	GetRun(ctx context.Context, id string) (*model.Run, error)
	// GrepRuns yields the runs q selects, newest start first, until yield returns
	// false.
	GrepRuns(ctx context.Context, q storage.GrepRunsQuery, yield func(storage.GrepRun) bool) error
	CountGrepRuns(ctx context.Context, q storage.GrepRunsQuery) (int, error)
}
