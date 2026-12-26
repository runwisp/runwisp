// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

func (db *SQLiteDatabase) EnsureTaskRegistered(ctx context.Context, taskName string, firstSeen time.Time, paused bool) (bool, error) {
	var pausedAt *time.Time
	if paused {
		pausedAt = &firstSeen
	}
	n, err := db.q.EnsureTaskRegistered(ctx, sqlcdb.EnsureTaskRegisteredParams{
		TaskName: taskName, FirstSeenAt: firstSeen, PausedAt: pausedAt,
	})
	return n > 0, err
}

func (db *SQLiteDatabase) MarkTaskUnscheduled(ctx context.Context, taskName string) error {
	return db.q.MarkTaskUnscheduled(ctx, taskName)
}

func (db *SQLiteDatabase) AdvanceTaskRegistrationAnchor(ctx context.Context, taskName string, at time.Time) error {
	return db.q.AdvanceTaskRegistrationAnchor(ctx, sqlcdb.AdvanceTaskRegistrationAnchorParams{
		TaskName:    taskName,
		FirstSeenAt: at,
	})
}

func (db *SQLiteDatabase) GetTaskRegistration(ctx context.Context, taskName string) (*model.TaskRegistration, error) {
	r, err := db.q.GetTaskRegistration(ctx, taskName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &model.TaskRegistration{
		TaskName:    r.TaskName,
		FirstSeenAt: r.FirstSeenAt,
		PausedAt:    r.PausedAt,
		ResumedAt:   r.ResumedAt,
		LastRunAt:   r.LastRunAt,
	}, nil
}

func (db *SQLiteDatabase) ForgetTaskRegistrationsExcept(ctx context.Context, keep []string) error {
	// Task names are never empty, so the sentinel never keeps a real row.
	return db.q.DeleteTaskRegistrationsExcept(ctx, exceptIDsForSlice(keep))
}

func (db *SQLiteDatabase) PauseTaskSchedule(ctx context.Context, taskName string, at time.Time) error {
	return db.q.PauseTaskSchedule(ctx, sqlcdb.PauseTaskScheduleParams{TaskName: taskName, PausedAt: at})
}

func (db *SQLiteDatabase) ResumeTaskSchedule(ctx context.Context, taskName string, at time.Time) error {
	return db.q.ResumeTaskSchedule(ctx, sqlcdb.ResumeTaskScheduleParams{TaskName: taskName, ResumedAt: &at})
}

func (db *SQLiteDatabase) ListPausedTaskSchedules(ctx context.Context) (map[string]time.Time, error) {
	rows, err := db.q.ListPausedTaskSchedules(ctx)
	if err != nil {
		return nil, err
	}
	paused := make(map[string]time.Time, len(rows))
	for _, r := range rows {
		if r.PausedAt != nil {
			paused[r.TaskName] = *r.PausedAt
		}
	}
	return paused, nil
}

func (db *SQLiteDatabase) GetTaskBootID(ctx context.Context, taskName string) (string, error) {
	id, err := db.q.GetTaskBootID(ctx, taskName)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (db *SQLiteDatabase) SetTaskBootID(ctx context.Context, taskName, bootID string) error {
	return db.q.SetTaskBootID(ctx, sqlcdb.SetTaskBootIDParams{TaskName: taskName, BootID: bootID})
}
