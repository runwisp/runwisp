// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// deleteRunsChunk is how many ids one statement binds. SQLite allows 32766, and a
// larger backlog would fail every time and never be deleted.
const deleteRunsChunk = 10000

// DeleteRunsByIDs hard-deletes the rows and their usage history in one
// transaction. Call it after removing the log files.
func (db *SQLiteDatabase) DeleteRunsByIDs(ctx context.Context, ids []string) error {
	_, err := inChunkedTx(ctx, db, ids, func(q *sqlcdb.Queries, chunk []string) ([]RunRef, error) {
		if err := q.DeleteUsageChunksByRunIDs(ctx, chunk); err != nil {
			return nil, err
		}
		return nil, q.DeleteRunsByIDs(ctx, chunk)
	})
	return err
}

// inChunkedTx runs fn over slices of ids in one transaction, so it is all or
// nothing.
func inChunkedTx[T any](ctx context.Context, db *SQLiteDatabase, ids []string, fn func(q *sqlcdb.Queries, chunk []string) ([]T, error)) ([]T, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []T
	err := db.inTx(ctx, func(q *sqlcdb.Queries) error {
		for chunk := range slices.Chunk(ids, deleteRunsChunk) {
			rows, err := fn(q, chunk)
			if err != nil {
				return err
			}
			out = append(out, rows...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RunRef is what resolves a run's log path.
type RunRef struct {
	ID        string
	TaskName  string
	CreatedAt time.Time
}

// runRefsFrom takes the rows of the queries that select exactly id, task_name and
// created_at.
func runRefsFrom[T ~struct {
	ID        string    `json:"id"`
	TaskName  string    `json:"task_name"`
	CreatedAt time.Time `json:"created_at"`
}](rows []T) []RunRef {
	out := make([]RunRef, len(rows))
	for i, r := range rows {
		out[i] = RunRef(r)
	}
	return out
}

// SoftDeleteRuns marks the ended runs matched by sel as deleted and returns them,
// so the caller can publish run.deleted.
func (db *SQLiteDatabase) SoftDeleteRuns(ctx context.Context, sel model.RunSelector, deletedAt time.Time) ([]RunRef, error) {
	deletedAt = deletedAt.UTC()
	w, err := selectorWhere(sel, sqlPart{"deleted_at IS NULL AND purge_pending = 0 AND status = ?", []any{model.PhaseEnded}})
	if err != nil {
		return nil, err
	}
	return db.queryRunRefs(ctx, sqlPart{
		"UPDATE runs SET deleted_at = ? WHERE " + w.sql + " RETURNING id, task_name, created_at",
		append([]any{deletedAt}, w.args...),
	})
}

// RestoreRuns undoes a soft-delete and returns the full rows, so the caller can
// publish run.updated.
func (db *SQLiteDatabase) RestoreRuns(ctx context.Context, sel model.RunSelector) ([]model.Run, error) {
	ids := sel.IDs
	if sel.MatchAll {
		refs, err := db.selectorRefs(ctx, sel, sqlPart{sql: "deleted_at IS NOT NULL AND purge_pending = 0"})
		if err != nil {
			return nil, err
		}
		ids = refIDs(refs)
	}
	// Undoing a select-all delete restores every id, so chunk it as well.
	return inChunkedTx(ctx, db, ids, func(q *sqlcdb.Queries, chunk []string) ([]model.Run, error) {
		rows, err := q.RestoreRunsByIDs(ctx, chunk)
		return runsFromRows(rows), err
	})
}

// ResolveSelectorIDs returns the runs matched by sel that aren't deleted, with
// statusFilter "" for any status.
func (db *SQLiteDatabase) ResolveSelectorIDs(ctx context.Context, sel model.RunSelector, statusFilter string) ([]RunRef, error) {
	base := sqlPart{sql: "deleted_at IS NULL"}
	if statusFilter != "" {
		base = sqlPart{"deleted_at IS NULL AND status = ?", []any{statusFilter}}
	}
	return db.selectorRefs(ctx, sel, base)
}

// ClaimExpiredSoftDeletes claims expired runs before any file is touched. It
// returns rows claimed earlier too, so an interrupted cleanup can finish.
func (db *SQLiteDatabase) ClaimExpiredSoftDeletes(ctx context.Context, ttl time.Duration) ([]RunRef, error) {
	cutoff := time.Now().UTC().Add(-ttl)
	rows, err := db.q.ClaimExpiredSoftDeletes(ctx, &cutoff)
	return runRefsFrom(rows), err
}

// ClaimRetentionDeletes claims the runs, except those the operator soft-deleted
// since they were selected.
func (db *SQLiteDatabase) ClaimRetentionDeletes(ctx context.Context, ids []string) ([]RunRef, error) {
	return inChunkedTx(ctx, db, ids, func(q *sqlcdb.Queries, chunk []string) ([]RunRef, error) {
		rows, err := q.ClaimRetentionDeletes(ctx, chunk)
		return runRefsFrom(rows), err
	})
}

func (db *SQLiteDatabase) ListPendingRetentionDeletes(ctx context.Context) ([]RunRef, error) {
	rows, err := db.q.ListPendingRetentionDeletes(ctx)
	return runRefsFrom(rows), err
}

// SelectOldRunIDs returns the unclaimed runs that are due by age or count.
func (db *SQLiteDatabase) SelectOldRunIDs(ctx context.Context, task *model.Task) ([]string, error) {
	ids := make(map[string]struct{})

	if task.KeepFor > 0 {
		cutoff := time.Now().UTC().Add(-task.KeepFor)
		rows, err := db.q.SelectOldRunsByAge(ctx, sqlcdb.SelectOldRunsByAgeParams{
			TaskName:  task.Name,
			CreatedAt: cutoff,
			Limit:     int64(retentionBatchSize),
		})
		if err != nil {
			return nil, fmt.Errorf("query retention days for %s: %w", task.Name, err)
		}
		addIDs(ids, rows)
	}

	// keep_runs counts real runs only, so skipped ones never push history out.
	if task.KeepRuns != nil {
		if err := db.collectOldRunsByCount(ctx, ids, task.Name, false, *task.KeepRuns); err != nil {
			return nil, err
		}
		// Like a skip, a reply lives as long as the real runs around it and
		// never pushes one out.
		if err := db.collectBeforeOldestKeptRun(ctx, ids, task.Name, "chat replies", *task.KeepRuns, db.q.SelectRepliesBefore); err != nil {
			return nil, err
		}
	}
	switch {
	case task.KeepSkips != nil:
		if err := db.collectOldRunsByCount(ctx, ids, task.Name, true, *task.KeepSkips); err != nil {
			return nil, err
		}
	case task.KeepRuns != nil:
		// By default a skipped run lives no longer than the real runs around it,
		// and a task that only skips keeps a bounded number.
		if err := db.collectOldRunsByCount(ctx, ids, task.Name, true, model.SkipsPerKeptRun**task.KeepRuns); err != nil {
			return nil, err
		}
		skipsBefore := func(ctx context.Context, arg sqlcdb.SelectRepliesBeforeParams) ([]string, error) {
			return db.q.SelectSkippedRunsBefore(ctx, sqlcdb.SelectSkippedRunsBeforeParams(arg))
		}
		if err := db.collectBeforeOldestKeptRun(ctx, ids, task.Name, "skipped runs", *task.KeepRuns, skipsBefore); err != nil {
			return nil, err
		}
	}

	return slices.Collect(maps.Keys(ids)), nil
}

func addIDs(dst map[string]struct{}, ids []string) {
	for _, id := range ids {
		dst[id] = struct{}{}
	}
}

// collectOldRunsByCount adds the task's ended runs of one kind (skipped or real)
// beyond the keep newest, up to the retention batch.
func (db *SQLiteDatabase) collectOldRunsByCount(ctx context.Context, dst map[string]struct{}, task string, skipped bool, keep int) error {
	remaining := retentionBatchSize - len(dst)
	if remaining <= 0 {
		return nil
	}
	rows, err := db.q.SelectOldRunsByCount(ctx, sqlcdb.SelectOldRunsByCountParams{
		TaskName: task,
		Skipped:  boolToInt64(skipped),
		Lim:      int64(remaining),
		Off:      int64(keep),
	})
	if err != nil {
		return fmt.Errorf("query retention runs for %s: %w", task, err)
	}
	addIDs(dst, rows)
	return nil
}

// collectBeforeOldestKeptRun adds the task's runs of one kind (what) older than the
// oldest real run that is kept. Nothing is trimmed until the task has keepRuns
// real runs.
func (db *SQLiteDatabase) collectBeforeOldestKeptRun(ctx context.Context, dst map[string]struct{}, task, what string, keepRuns int,
	query func(context.Context, sqlcdb.SelectRepliesBeforeParams) ([]string, error),
) error {
	remaining := retentionBatchSize - len(dst)
	if remaining <= 0 {
		return nil
	}
	oldest, ok, err := db.oldestKeptRun(ctx, task, keepRuns)
	if !ok || err != nil {
		return err
	}
	rows, err := query(ctx, sqlcdb.SelectRepliesBeforeParams{TaskName: task, Before: oldest, Lim: int64(remaining)})
	if err != nil {
		return fmt.Errorf("query %s for %s: %w", what, task, err)
	}
	addIDs(dst, rows)
	return nil
}

// oldestKeptRun is when the oldest kept real run was created, or now when none is
// kept. ok is false while the task has fewer than keepRuns.
func (db *SQLiteDatabase) oldestKeptRun(ctx context.Context, task string, keepRuns int) (createdAt time.Time, ok bool, err error) {
	if keepRuns <= 0 {
		return time.Now().UTC(), true, nil
	}
	createdAt, err = db.q.NthNewestRealRunCreatedAt(ctx, sqlcdb.NthNewestRealRunCreatedAtParams{TaskName: task, Off: int64(keepRuns - 1)})
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("query oldest kept run for %s: %w", task, err)
	}
	return createdAt, true, nil
}
