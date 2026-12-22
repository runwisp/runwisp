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
	"strconv"
	"time"

	_ "modernc.org/sqlite" // registers the SQLite driver for database/sql

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("record not found")

const (
	ConfigKeyFingerprint         = "fingerprint"
	ConfigKeyDetectedExternalURL = "detected_external_url"

	maxSearchQueryLength = 100
	retentionBatchSize   = 1000
	sqliteBusyTimeout    = 5000
	sqliteMaxOpenConns   = 1
	// sqliteCacheSizeKiB pins the page cache. A negative cache_size is read by
	// SQLite as KiB rather than pages, so this caps the cache at ~2 MiB instead
	// of letting modernc's allocator drift up to (and hold) its high-water mark.
	// Plenty for a metadata-only store; log bodies live on disk, not in SQLite.
	sqliteCacheSizeKiB = -2000
	// sqliteSoftHeapLimitBytes caps the SQLite allocator's heap (16 MiB), forcing
	// it to spill caches rather than grow unbounded during big list/retention
	// scans. Bounds worst-case SQLite RSS at steady state.
	sqliteSoftHeapLimitBytes = 16 << 20
)

// RunRepository defines the interface for run persistence.
type RunRepository interface {
	CreateRun(ctx context.Context, run *model.Run) error
	UpdateRun(ctx context.Context, run *model.Run) error
	GetRun(ctx context.Context, id string) (*model.Run, error)
	GetRunByExecutionID(ctx context.Context, executionID string) (*model.Run, error)
	// LastRuns returns, per task name, the newest run that started or failed
	// (a missed run classed as a failure). Tasks without one are absent.
	LastRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error)
	// ChatRuns lists every turn of an agent chat, oldest first.
	ChatRuns(ctx context.Context, chatID string) ([]model.Run, error)
	// LastEndedRuns is LastRuns counting only runs that ended.
	LastEndedRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error)
	CountRunsFiltered(ctx context.Context, filter model.RunFilter, collapseSkips bool) (int64, error)
	QueryRuns(ctx context.Context, q RunQuery) ([]model.Run, error)
	ListRuns(ctx context.Context, q RunQuery) ([]model.Run, int64, error)
	ListLogSearchRuns(ctx context.Context, task string, limit int, boundary LogSearchBoundary) ([]LogSearchRun, error)
	SelectOldRuns(ctx context.Context, task *model.Task) ([]model.Run, error)
	DeleteRunsByIDs(ctx context.Context, ids []string) error
	// GetRunningRuns returns the runs still marked running. At boot, before
	// MarkCrashedRuns, these are the previous daemon's in-flight runs.
	GetRunningRuns(ctx context.Context) ([]model.Run, error)
	MarkCrashedRuns(ctx context.Context) (int64, error)
	GetPendingRuns(ctx context.Context) ([]model.Run, error)
	GetRunSummary(ctx context.Context) (*model.RunSummary, error)
	GetRunActivity(ctx context.Context, since time.Time, hours int) (*model.RunActivity, error)
	// EnsureTaskRegistered records the task's first-seen time unless it is
	// already registered, and reports whether it inserted a new row. paused
	// makes a new row start with its schedule paused at firstSeen; an existing
	// row is never touched.
	EnsureTaskRegistered(ctx context.Context, taskName string, firstSeen time.Time, paused bool) (inserted bool, err error)
	GetTaskRegistration(ctx context.Context, taskName string) (*model.TaskRegistration, error)
	// ForgetTaskRegistrationsExcept deletes the registration (first-seen
	// time, last run, schedule pause) of every task not named in keep, so a
	// task that left the config starts fresh if it comes back. Runs are kept.
	ForgetTaskRegistrationsExcept(ctx context.Context, keep []string) error
	// GetTaskBootID returns the boot a run_on_start = "boot" task last fired
	// in, or "" when it never has.
	GetTaskBootID(ctx context.Context, taskName string) (string, error)
	SetTaskBootID(ctx context.Context, taskName, bootID string) error
	SoftDeleteRuns(ctx context.Context, sel model.RunSelector, deletedAt time.Time) ([]RunRef, error)
	RestoreRuns(ctx context.Context, sel model.RunSelector) ([]model.Run, error)
	ResolveSelectorIDs(ctx context.Context, sel model.RunSelector, statusFilter string) ([]RunRef, error)
	ClaimExpiredSoftDeletes(ctx context.Context, ttl time.Duration) ([]RunRef, error)
	ClaimRetentionDeletes(ctx context.Context, ids []string) ([]RunRef, error)
	ListPendingRetentionDeletes(ctx context.Context) ([]RunRef, error)
	Close() error
}

// PendingLogUploadRepository records the station executions whose log still
// has to be archived, so archival resumes after a crash or a reconnect.
type PendingLogUploadRepository interface {
	UpsertPendingLogUpload(ctx context.Context, rec model.PendingLogUpload) error
	DeletePendingLogUpload(ctx context.Context, executionID string) error
	ListPendingLogUploads(ctx context.Context) ([]model.PendingLogUpload, error)
}

// SQLiteDatabase wraps persistence concerns for runs and configuration.
// Reads and writes route through the generated sqlcdb.Queries; the raw
// *sql.DB is retained only for lifecycle (Close) and maintenance pragmas.
type SQLiteDatabase struct {
	db *sql.DB
	q  *sqlcdb.Queries
}

// New opens the SQLite database and applies any pending forward-only
// migrations (see migrate.go).
func New(dbPath string) (*SQLiteDatabase, error) {
	// modernc.org/sqlite's default time.Time write format is Go's
	// time.Time.String() (e.g. "2026-08-22 14:39:12.06 +0200 CEST"): a
	// trailing zone-name abbreviation SQLite's own date/time functions
	// (julianday, strftime, ...) cannot parse, so they silently treat every
	// timestamp as NULL. _time_format=sqlite switches writes to a numeric-offset
	// format from the SQLite date/time spec (https://www.sqlite.org/lang_datefunc.html
	// "Time Strings" format 5), which those functions can parse. Read-side
	// parsing already tries this format regardless, so this only affects writes.
	db, err := sql.Open("sqlite", dbPath+"?_time_format=sqlite")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// SQLite uses single-writer serialized mode, limit to 1 connection.
	db.SetMaxOpenConns(sqliteMaxOpenConns)

	if _, err := db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		return nil, fmt.Errorf("failed to enable WAL mode: %w", err)
	}
	if _, err := db.Exec("PRAGMA busy_timeout=" + strconv.Itoa(sqliteBusyTimeout) + ";"); err != nil { // NOSONAR: concatenates compile-time constants only
		return nil, fmt.Errorf("failed to set busy timeout: %w", err)
	}
	// Bound SQLite's memory: pin the page cache, cap the allocator's heap, and
	// keep that bounded cache the only buffer (no growing mmap region). Lowers
	// idle RSS — see sqliteCacheSizeKiB / sqliteSoftHeapLimitBytes.
	if _, err := db.Exec("PRAGMA cache_size=" + strconv.Itoa(sqliteCacheSizeKiB) + ";"); err != nil { // NOSONAR: concatenates compile-time constants only
		return nil, fmt.Errorf("failed to set cache_size: %w", err)
	}
	if _, err := db.Exec("PRAGMA soft_heap_limit=" + strconv.Itoa(sqliteSoftHeapLimitBytes) + ";"); err != nil { // NOSONAR: concatenates compile-time constants only
		return nil, fmt.Errorf("failed to set soft_heap_limit: %w", err)
	}
	if _, err := db.Exec("PRAGMA mmap_size=0;"); err != nil {
		return nil, fmt.Errorf("failed to disable mmap: %w", err)
	}

	if err := runMigrations(db); err != nil {
		return nil, fmt.Errorf("failed to migrate database: %w", err)
	}

	return &SQLiteDatabase{db: db, q: sqlcdb.New(db)}, nil
}

// CreateRun inserts run and, in the same transaction, moves its task's
// registration last_run_at forward. Catch-up anchors on that timestamp, so it
// must outlive the row: retention or an operator may delete the run later.
func (db *SQLiteDatabase) CreateRun(ctx context.Context, run *model.Run) error {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	qtx := db.q.WithTx(tx)
	params := runToCreateParams(run)
	if err := qtx.CreateRun(ctx, params); err != nil {
		return err
	}
	if err := qtx.BumpTaskLastRun(ctx, sqlcdb.BumpTaskLastRunParams{
		CreatedAt: &params.CreatedAt,
		TaskName:  params.TaskName,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *SQLiteDatabase) UpdateRun(ctx context.Context, run *model.Run) error {
	rows, err := db.q.UpdateRun(ctx, runToUpdateParams(run))
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (db *SQLiteDatabase) GetRun(ctx context.Context, id string) (*model.Run, error) {
	row, err := db.q.GetRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return runPtrFromRow(row), nil
}

func (db *SQLiteDatabase) ChatRuns(ctx context.Context, chatID string) ([]model.Run, error) {
	rows, err := db.q.GetChatRuns(ctx, &chatID)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
}

// ponytail: one indexed query per task; add a (task_name, started_at) index if
// a task's retained history gets large enough for the sort to show.
func (db *SQLiteDatabase) LastRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error) {
	return db.lastRunsBy(ctx, taskNames, db.q.GetLastRun)
}

func (db *SQLiteDatabase) LastEndedRuns(ctx context.Context, taskNames []string) (map[string]model.Run, error) {
	return db.lastRunsBy(ctx, taskNames, db.q.GetLastEndedRun)
}

func (db *SQLiteDatabase) lastRunsBy(ctx context.Context, taskNames []string, get func(context.Context, string) (sqlcdb.Run, error)) (map[string]model.Run, error) {
	out := make(map[string]model.Run, len(taskNames))
	for _, name := range taskNames {
		row, err := get(ctx, name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[name] = runFromRow(row)
	}
	return out, nil
}

// PreviousRunFailed reports whether the task's newest ended run other than
// runID was a failure. A task with no such run reports false.
func (db *SQLiteDatabase) PreviousRunFailed(ctx context.Context, taskName, runID string) (bool, error) {
	isFailure, err := db.q.PreviousRunIsFailure(ctx, sqlcdb.PreviousRunIsFailureParams{TaskName: taskName, ID: runID})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return isFailure == 1, err
}

func (db *SQLiteDatabase) GetRunByExecutionID(ctx context.Context, executionID string) (*model.Run, error) {
	row, err := db.q.GetRunByExecutionID(ctx, &executionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return runPtrFromRow(row), nil
}

func (db *SQLiteDatabase) GetRunSummary(ctx context.Context) (*model.RunSummary, error) {
	row, err := db.q.GetRunSummary(ctx)
	if err != nil {
		return nil, err
	}
	return &model.RunSummary{
		Total:       row.Total,
		Success:     row.Success,
		Failed:      row.Failed,
		Missed:      row.Missed,
		LastFailure: row.EndedAt,
	}, nil
}

// GetRunActivity counts the runs created in the hours hours from since, per
// hour and by outcome. Runs are grouped per minute in SQL and folded into
// hours here, so since may sit on any minute (a viewer's local hour in a
// half-hour timezone).
func (db *SQLiteDatabase) GetRunActivity(ctx context.Context, since time.Time, hours int) (*model.RunActivity, error) {
	since = since.UTC().Truncate(time.Minute)
	rows, err := db.q.GetRunActivity(ctx, since)
	if err != nil {
		return nil, err
	}
	activity := &model.RunActivity{Since: since, Buckets: make([]model.RunActivityBucket, hours)}
	for _, row := range rows {
		minute, err := time.Parse("2006-01-02 15:04", row.Minute)
		if err != nil {
			return nil, fmt.Errorf("run activity minute %q: %w", row.Minute, err)
		}
		i := int(minute.Sub(since) / time.Hour)
		if i < 0 || i >= hours {
			continue
		}
		b := &activity.Buckets[i]
		b.Succeeded += row.Succeeded
		b.Failed += row.Failed
		b.Other += row.Total - row.Succeeded - row.Failed
	}
	return activity, nil
}

// LogSearchBoundary is the newest key allowed in the next log-search window.
type LogSearchBoundary struct {
	CreationKey string
	ID          string
	Include     bool
}

type LogSearchRun struct {
	RunRef
	CreationKey string
}

func (db *SQLiteDatabase) ListLogSearchRuns(ctx context.Context, task string, limit int, boundary LogSearchBoundary) ([]LogSearchRun, error) {
	var key *string
	if boundary.ID != "" {
		key = &boundary.CreationKey
	}
	rows, err := db.q.ListLogSearchRuns(ctx, sqlcdb.ListLogSearchRunsParams{
		TaskName: task, CreationKey: key, BoundaryID: boundary.ID, IncludeBoundary: boolToInt64(boundary.Include), RowsLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	runs := make([]LogSearchRun, 0, len(rows))
	for _, row := range rows {
		runs = append(runs, LogSearchRun{
			RunRef:      RunRef{ID: row.ID, TaskName: row.TaskName, CreatedAt: row.CreatedAt},
			CreationKey: row.CreationKey,
		})
	}
	return runs, nil
}

// deleteRunsChunk is how many ids one DELETE ... IN (...) binds. SQLite caps
// bind variables per statement (32766 by default); a backlog bigger than that
// would fail every attempt and never be deleted, so it goes in chunks.
const deleteRunsChunk = 10000

// DeleteRunsByIDs hard-deletes the given rows in a single transaction. Used by
// cleanup after removing the owned log files. A no-op for an empty slice.
func (db *SQLiteDatabase) DeleteRunsByIDs(ctx context.Context, ids []string) error {
	_, err := inChunkedTx(ctx, db, ids, func(q *sqlcdb.Queries, chunk []string) ([]RunRef, error) {
		return nil, q.DeleteRunsByIDs(ctx, chunk)
	})
	return err
}

// inChunkedTx runs fn over ids in deleteRunsChunk-sized slices inside one
// transaction, so the batch is all or nothing. A no-op for an empty slice.
func inChunkedTx[T any](ctx context.Context, db *SQLiteDatabase, ids []string, fn func(q *sqlcdb.Queries, chunk []string) ([]T, error)) ([]T, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	qtx := db.q.WithTx(tx)
	var out []T
	for chunk := range slices.Chunk(ids, deleteRunsChunk) {
		rows, err := fn(qtx, chunk)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// RunRef is the minimum identifying tuple needed to resolve a run's log path
// on disk. Returned by bulk-selector storage methods so callers can publish
// events or clean up logs without re-querying the run table.
type RunRef struct {
	ID        string
	TaskName  string
	CreatedAt time.Time
}

// runRefsFrom projects the sqlc rows of the bulk-selector queries, which all
// SELECT exactly id, task_name, created_at, into RunRefs.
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

// SoftDeleteRuns marks every run matched by sel (and currently terminal +
// not already soft-deleted) with the supplied deletion timestamp. Returns
// the affected rows as lightweight refs so callers can publish run.deleted
// events without a follow-up query.
func (db *SQLiteDatabase) SoftDeleteRuns(ctx context.Context, sel model.RunSelector, deletedAt time.Time) ([]RunRef, error) {
	deletedAt = deletedAt.UTC()
	if sel.MatchAll {
		args := buildRunFilterArgs(sel.Filter)
		rows, err := db.q.SoftDeleteRunsByFilter(ctx, sqlcdb.SoftDeleteRunsByFilterParams{
			DeletedAt:         &deletedAt,
			StatusPhase:       model.PhaseEnded,
			StatusSet:         args.StatusSet,
			TaskNameFilter:    args.TaskNameFilter,
			StreakFilter:      args.StreakFilter,
			SearchFilter:      args.SearchFilter,
			SearchTerm:        args.SearchTerm,
			CreatedAfter:      args.CreatedAfter,
			CreatedBefore:     args.CreatedBefore,
			TriggeredByFilter: args.TriggeredByFilter,
			ExitCodeMin:       args.ExitCodeMin,
			ExitCodeMax:       args.ExitCodeMax,
			RetriesOnly:       args.RetriesOnly,
			MatchFailure:      args.MatchFailure,
			ExceptIds:         exceptIDsForSlice(sel.ExceptIDs),
		})
		if err != nil {
			return nil, err
		}
		return runRefsFrom(rows), nil
	}
	return inChunkedTx(ctx, db, sel.IDs, func(q *sqlcdb.Queries, chunk []string) ([]RunRef, error) {
		rows, err := q.SoftDeleteRunsByIDs(ctx, sqlcdb.SoftDeleteRunsByIDsParams{
			DeletedAt:   &deletedAt,
			StatusPhase: model.PhaseEnded,
			Ids:         chunk,
		})
		return runRefsFrom(rows), err
	})
}

// RestoreRuns clears deleted_at for every soft-deleted run matched by sel
// and returns the full restored rows so the caller can re-emit run.updated
// events that bring the rows back in connected UIs.
func (db *SQLiteDatabase) RestoreRuns(ctx context.Context, sel model.RunSelector) ([]model.Run, error) {
	if sel.MatchAll {
		args := buildRunFilterArgs(sel.Filter)
		rows, err := db.q.RestoreRunsByFilter(ctx, sqlcdb.RestoreRunsByFilterParams{
			StatusSet:         args.StatusSet,
			TaskNameFilter:    args.TaskNameFilter,
			StreakFilter:      args.StreakFilter,
			SearchFilter:      args.SearchFilter,
			SearchTerm:        args.SearchTerm,
			CreatedAfter:      args.CreatedAfter,
			CreatedBefore:     args.CreatedBefore,
			TriggeredByFilter: args.TriggeredByFilter,
			ExitCodeMin:       args.ExitCodeMin,
			ExitCodeMax:       args.ExitCodeMax,
			RetriesOnly:       args.RetriesOnly,
			MatchFailure:      args.MatchFailure,
			ExceptIds:         exceptIDsForSlice(sel.ExceptIDs),
		})
		if err != nil {
			return nil, err
		}
		return runsFromRows(rows), nil
	}
	// Chunked like the delete: undoing a select-all delete restores every id.
	return inChunkedTx(ctx, db, sel.IDs, func(q *sqlcdb.Queries, chunk []string) ([]model.Run, error) {
		rows, err := q.RestoreRunsByIDs(ctx, chunk)
		return runsFromRows(rows), err
	})
}

// ResolveSelectorIDs returns the IDs of non-deleted runs matched by sel,
// optionally constrained to a status (use "" for any). Used by bulk
// cancel/rerun which need IDs to drive per-run actions.
func (db *SQLiteDatabase) ResolveSelectorIDs(ctx context.Context, sel model.RunSelector, statusFilter string) ([]RunRef, error) {
	if sel.MatchAll {
		args := buildRunFilterArgs(sel.Filter)
		rows, err := db.q.ResolveSelectorIDsByFilter(ctx, sqlcdb.ResolveSelectorIDsByFilterParams{
			StatusSet:         args.StatusSet,
			TaskNameFilter:    args.TaskNameFilter,
			StreakFilter:      args.StreakFilter,
			SearchFilter:      args.SearchFilter,
			SearchTerm:        args.SearchTerm,
			CreatedAfter:      args.CreatedAfter,
			CreatedBefore:     args.CreatedBefore,
			TriggeredByFilter: args.TriggeredByFilter,
			ExitCodeMin:       args.ExitCodeMin,
			ExitCodeMax:       args.ExitCodeMax,
			RetriesOnly:       args.RetriesOnly,
			MatchFailure:      args.MatchFailure,
			BulkStatusFilter:  nullable(statusFilter),
			ExceptIds:         exceptIDsForSlice(sel.ExceptIDs),
		})
		if err != nil {
			return nil, err
		}
		return runRefsFrom(rows), nil
	}
	rows, err := db.q.ResolveSelectorIDsByIDs(ctx, sqlcdb.ResolveSelectorIDsByIDsParams{
		Ids:              sel.IDs,
		BulkStatusFilter: nullable(statusFilter),
	})
	if err != nil {
		return nil, err
	}
	return runRefsFrom(rows), nil
}

// ClaimExpiredSoftDeletes claims expired runs before any filesystem changes.
// Already claimed rows are returned again so interrupted cleanup can finish.
func (db *SQLiteDatabase) ClaimExpiredSoftDeletes(ctx context.Context, ttl time.Duration) ([]RunRef, error) {
	cutoff := time.Now().UTC().Add(-ttl)
	rows, err := db.q.ClaimExpiredSoftDeletes(ctx, &cutoff)
	return runRefsFrom(rows), err
}

// ClaimRetentionDeletes reserves selected runs for cleanup, provided the
// operator hasn't soft-deleted them since selection.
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

// SelectOldRuns returns unclaimed runs eligible for age or count retention.
func (db *SQLiteDatabase) SelectOldRuns(ctx context.Context, task *model.Task) ([]model.Run, error) {
	uniqueRuns := make(map[string]model.Run)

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
		collectRunsByID(uniqueRuns, rows)
	}

	// keep_runs counts real runs; skipped runs (model.Run.IsSkip) are kept apart
	// so they never push real history out.
	if task.KeepRuns != nil {
		if err := db.collectOldRunsByCount(ctx, uniqueRuns, task.Name, false, *task.KeepRuns); err != nil {
			return nil, err
		}
		if err := db.collectRepliesBeforeOldestKeptRun(ctx, uniqueRuns, task.Name, *task.KeepRuns); err != nil {
			return nil, err
		}
	}
	switch {
	case task.KeepSkips != nil:
		if err := db.collectOldRunsByCount(ctx, uniqueRuns, task.Name, true, *task.KeepSkips); err != nil {
			return nil, err
		}
	case task.KeepRuns != nil:
		// By default a skipped run lives no longer than the real runs around it,
		// and a task that only skips keeps a bounded number.
		if err := db.collectOldRunsByCount(ctx, uniqueRuns, task.Name, true, model.SkipsPerKeptRun**task.KeepRuns); err != nil {
			return nil, err
		}
		if err := db.collectSkipsBeforeOldestKeptRun(ctx, uniqueRuns, task.Name, *task.KeepRuns); err != nil {
			return nil, err
		}
	}

	return slices.AppendSeq(make([]model.Run, 0, len(uniqueRuns)), maps.Values(uniqueRuns)), nil
}

// collectOldRunsByCount adds the task's ended runs of one kind (skipped or
// real) beyond the keep newest, within what's left of the retention batch.
func (db *SQLiteDatabase) collectOldRunsByCount(ctx context.Context, dst map[string]model.Run, task string, skipped bool, keep int) error {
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
	collectRunsByID(dst, rows)
	return nil
}

// collectSkipsBeforeOldestKeptRun adds the task's skipped runs older than the
// oldest real run keep_runs = keepRuns keeps. Until the task has that many
// real runs, nothing is trimmed and neither are its skips.
func (db *SQLiteDatabase) collectSkipsBeforeOldestKeptRun(ctx context.Context, dst map[string]model.Run, task string, keepRuns int) error {
	remaining := retentionBatchSize - len(dst)
	if remaining <= 0 || keepRuns <= 0 {
		// keep_runs = 0 keeps no real run, and its 10 × 0 cap already took every skip.
		return nil
	}
	oldest, ok, err := db.oldestKeptRun(ctx, task, keepRuns)
	if !ok || err != nil {
		return err
	}
	rows, err := db.q.SelectSkippedRunsBefore(ctx, sqlcdb.SelectSkippedRunsBeforeParams{TaskName: task, Before: oldest, Lim: int64(remaining)})
	if err != nil {
		return fmt.Errorf("query skipped runs for %s: %w", task, err)
	}
	collectRunsByID(dst, rows)
	return nil
}

// collectRepliesBeforeOldestKeptRun adds the task's agent chat replies older than
// the oldest real run keep_runs = keepRuns keeps: like a skip, a reply lives as
// long as the real runs around it and never pushes one out.
func (db *SQLiteDatabase) collectRepliesBeforeOldestKeptRun(ctx context.Context, dst map[string]model.Run, task string, keepRuns int) error {
	remaining := retentionBatchSize - len(dst)
	if remaining <= 0 {
		return nil
	}
	oldest, ok, err := db.oldestKeptRun(ctx, task, keepRuns)
	if !ok || err != nil {
		return err
	}
	rows, err := db.q.SelectRepliesBefore(ctx, sqlcdb.SelectRepliesBeforeParams{TaskName: task, Before: oldest, Lim: int64(remaining)})
	if err != nil {
		return fmt.Errorf("query chat replies for %s: %w", task, err)
	}
	collectRunsByID(dst, rows)
	return nil
}

// oldestKeptRun is when the oldest real run that keep_runs = keepRuns keeps was
// created, or now when it keeps none. ok is false while the task has fewer.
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

func (db *SQLiteDatabase) GetRunningRuns(ctx context.Context) ([]model.Run, error) {
	rows, err := db.q.GetRunningRuns(ctx)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
}

// MarkCrashedRuns flags runs that never completed (e.g., after a crash).
func (db *SQLiteDatabase) MarkCrashedRuns(ctx context.Context) (int64, error) {
	now := time.Now().UTC()
	return db.q.MarkCrashedRuns(ctx, &now)
}

func (db *SQLiteDatabase) GetPendingRuns(ctx context.Context) ([]model.Run, error) {
	rows, err := db.q.GetPendingRuns(ctx)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
}

func (db *SQLiteDatabase) EnsureTaskRegistered(ctx context.Context, taskName string, firstSeen time.Time, paused bool) (bool, error) {
	arg := sqlcdb.EnsureTaskRegisteredParams{TaskName: taskName, FirstSeenAt: firstSeen}
	if paused {
		arg.PausedAt = &firstSeen
	}
	n, err := db.q.EnsureTaskRegistered(ctx, arg)
	return n > 0, err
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

func (db *SQLiteDatabase) GetConfigValue(ctx context.Context, key string) (string, bool, error) {
	val, err := db.q.GetConfigValue(ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (db *SQLiteDatabase) SetConfigValue(ctx context.Context, key, value string) error {
	return db.q.SetConfigValue(ctx, sqlcdb.SetConfigValueParams{Key: key, Value: value})
}

func (db *SQLiteDatabase) Close() error {
	return db.db.Close()
}

// ShrinkMemory refreshes the query planner's statistics (PRAGMA optimize) and
// then releases heap held by SQLite's page cache back to the allocator (PRAGMA
// shrink_memory). The runtime MemoryReclaimer calls this periodically so idle
// RSS tracks the working set instead of the high-water mark. Cheap and safe:
// optimize only re-analyzes a table whose size changed a lot since the last
// run (bounded by analysis_limit), and shrink only drops clean cached pages.
func (db *SQLiteDatabase) ShrinkMemory(ctx context.Context) error {
	if _, err := db.db.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return err
	}
	_, err := db.db.ExecContext(ctx, "PRAGMA shrink_memory;")
	return err
}

func (db *SQLiteDatabase) UpsertPendingLogUpload(ctx context.Context, rec model.PendingLogUpload) error {
	return db.q.UpsertPendingLogUpload(ctx, sqlcdb.UpsertPendingLogUploadParams{
		ExecutionID:    rec.ExecutionID,
		InsertedAtUnix: rec.InsertedAt,
	})
}

func (db *SQLiteDatabase) DeletePendingLogUpload(ctx context.Context, executionID string) error {
	return db.q.DeletePendingLogUpload(ctx, executionID)
}

func (db *SQLiteDatabase) ListPendingLogUploads(ctx context.Context) ([]model.PendingLogUpload, error) {
	rows, err := db.q.ListPendingLogUploads(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.PendingLogUpload, 0, len(rows))
	for _, r := range rows {
		out = append(out, pendingLogUploadFromRow(r))
	}
	return out, nil
}
