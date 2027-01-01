// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package storage keeps runs, notifications and other state that survives a restart
// in SQLite. Migrations are forward-only and there is a single connection. Log
// bodies are files, not rows.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // registers the SQLite driver for database/sql

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

var ErrNotFound = errors.New("record not found")

const (
	ConfigKeyFingerprint         = "fingerprint"
	ConfigKeyDetectedExternalURL = "detected_external_url"

	maxSearchQueryLength = 100
	retentionBatchSize   = 1000
	sqliteBusyTimeout    = 5000
	sqliteMaxOpenConns   = 1
	// sqliteCacheSizeKiB caps the page cache at about 2 MiB (SQLite reads a
	// negative cache_size as KiB). Plenty for metadata; log bodies are files.
	sqliteCacheSizeKiB = -2000
	// sqliteSoftHeapLimitBytes makes SQLite spill its caches rather than grow
	// during big scans.
	sqliteSoftHeapLimitBytes = 16 << 20
)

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
	QueryRuns(ctx context.Context, q RunQuery) ([]model.Run, error)
	ListRuns(ctx context.Context, q RunQuery) ([]model.Run, int64, error)
	ListLogSearchRuns(ctx context.Context, task string, limit int, boundary LogSearchBoundary) ([]LogSearchRun, error)
	SelectOldRunIDs(ctx context.Context, task *model.Task) ([]string, error)
	DeleteRunsByIDs(ctx context.Context, ids []string) error
	// GetRunningRuns, called at boot before MarkCrashedRuns, returns the runs
	// the previous daemon left in flight.
	GetRunningRuns(ctx context.Context) ([]model.Run, error)
	MarkCrashedRuns(ctx context.Context, endedAt time.Time) (int64, error)
	GetPendingRuns(ctx context.Context) ([]model.Run, error)
	// GetRunsAwaitingRetry returns the failed runs whose retry never started.
	GetRunsAwaitingRetry(ctx context.Context) ([]model.Run, error)
	GetRunSummary(ctx context.Context) (*model.RunSummary, error)
	GetRunActivity(ctx context.Context, since time.Time, hours int) (*model.RunActivity, error)
	// EnsureTaskRegistered records the task's first-seen time and reports
	// whether it inserted a row. An existing row is never touched. paused starts
	// a new one paused at firstSeen.
	EnsureTaskRegistered(ctx context.Context, taskName string, firstSeen time.Time, paused bool) (inserted bool, err error)
	// MarkTaskUnscheduled records that the task's ticks are not RunWisp's to
	// fire for now. A no-op for an unregistered task.
	MarkTaskUnscheduled(ctx context.Context, taskName string) error
	// AdvanceTaskRegistrationAnchor clears that mark and moves the first-seen
	// anchor to at, keeping the pause. A no-op for a task that isn't marked.
	AdvanceTaskRegistrationAnchor(ctx context.Context, taskName string, at time.Time) error
	GetTaskRegistration(ctx context.Context, taskName string) (*model.TaskRegistration, error)
	// ForgetTaskRegistrationsExcept deletes the registrations of all tasks not
	// in keep, so a task that left the config starts fresh if it comes back.
	// Runs are kept.
	ForgetTaskRegistrationsExcept(ctx context.Context, keep []string) error
	// GetTaskBootID returns the boot a run_on_start = "boot" task last fired
	// in, "" for never.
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

// SQLiteDatabase goes through the generated sqlcdb.Queries for most queries.
type SQLiteDatabase struct {
	db *sql.DB
	q  *sqlcdb.Queries

	lastWrite time.Time
}

// New opens the database and applies pending migrations.
func New(dbPath string) (*SQLiteDatabase, error) {
	// Before opening it, which writes. Until a checkpoint, writes only touch the WAL.
	var lastWrite time.Time
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if st, err := os.Stat(p); err == nil && st.ModTime().After(lastWrite) {
			lastWrite = st.ModTime()
		}
	}

	// By default modernc writes a time.Time as Go's String(), whose zone name
	// SQLite's date functions can't parse: they silently treat every timestamp
	// as NULL. _time_format=sqlite writes a numeric offset, which they can.
	db, err := sql.Open("sqlite", dbPath+"?_time_format=sqlite")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// SQLite has a single writer.
	db.SetMaxOpenConns(sqliteMaxOpenConns)

	if _, err := db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		return nil, fmt.Errorf("failed to enable WAL mode: %w", err)
	}
	if _, err := db.Exec("PRAGMA busy_timeout=" + strconv.Itoa(sqliteBusyTimeout) + ";"); err != nil { // NOSONAR: concatenates compile-time constants only
		return nil, fmt.Errorf("failed to set busy timeout: %w", err)
	}
	// Bound SQLite's memory: cap the cache and the heap, and use no growing mmap.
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

	return &SQLiteDatabase{db: db, q: sqlcdb.New(db), lastWrite: lastWrite}, nil
}

// inTx commits unless fn fails.
func (db *SQLiteDatabase) inTx(ctx context.Context, fn func(q *sqlcdb.Queries) error) error {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(db.q.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateRun also moves the task's last_run_at forward, in the same transaction.
// Catch-up anchors on that, so it must outlive the row.
func (db *SQLiteDatabase) CreateRun(ctx context.Context, run *model.Run) error {
	params := runToCreateParams(run)
	return db.inTx(ctx, func(q *sqlcdb.Queries) error {
		if err := q.CreateRun(ctx, params); err != nil {
			return err
		}
		return q.BumpTaskLastRun(ctx, sqlcdb.BumpTaskLastRunParams{CreatedAt: &params.CreatedAt, TaskName: params.TaskName})
	})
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

// PreviousRunFailed reports whether the task's newest ended run other than runID
// failed; false when there is none.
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

// GetRunActivity counts the runs created per hour, by outcome, for hours hours from
// since. SQL groups them by minute, so since may be any minute, such as an hour in
// a half-hour timezone.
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

// LogSearchBoundary is the newest key allowed in the next log-search window, and
// the times the whole search is limited to (zero for no limit), as in RunFilter.
type LogSearchBoundary struct {
	CreationKey string
	ID          string
	Include     bool

	ActiveSince, CreatedBefore time.Time
}

type LogSearchRun struct {
	RunRef
	CreationKey string
}

// boundTime is a query bound: stored times are compared as UTC text.
func boundTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return utcPtr(&t)
}

func (db *SQLiteDatabase) ListLogSearchRuns(ctx context.Context, task string, limit int, boundary LogSearchBoundary) ([]LogSearchRun, error) {
	var key *string
	if boundary.ID != "" {
		key = &boundary.CreationKey
	}
	rows, err := db.q.ListLogSearchRuns(ctx, sqlcdb.ListLogSearchRunsParams{
		TaskName: task, CreationKey: key, BoundaryID: boundary.ID, IncludeBoundary: boolToInt64(boundary.Include), RowsLimit: int64(limit),
		ActiveSince: boundTime(boundary.ActiveSince), CreatedBefore: boundTime(boundary.CreatedBefore),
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

func (db *SQLiteDatabase) GetRunningRuns(ctx context.Context) ([]model.Run, error) {
	rows, err := db.q.GetRunningRuns(ctx)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
}

// MarkCrashedRuns ends the runs a dead daemon left running, at the time it died.
func (db *SQLiteDatabase) MarkCrashedRuns(ctx context.Context, endedAt time.Time) (int64, error) {
	return db.q.MarkCrashedRuns(ctx, utcPtr(&endedAt))
}

// LastWrite is when the previous process last wrote to the database, zero for a
// new one.
func (db *SQLiteDatabase) LastWrite() time.Time { return db.lastWrite }

func (db *SQLiteDatabase) GetRunsAwaitingRetry(ctx context.Context) ([]model.Run, error) {
	rows, err := db.q.GetRunsAwaitingRetry(ctx)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
}

func (db *SQLiteDatabase) GetPendingRuns(ctx context.Context) ([]model.Run, error) {
	rows, err := db.q.GetPendingRuns(ctx)
	if err != nil {
		return nil, err
	}
	return runsFromRows(rows), nil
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

// ShrinkMemory updates the query planner's statistics and returns SQLite's page
// cache to the allocator. Cheap: optimize only looks at tables that changed a lot,
// and only clean pages are dropped.
func (db *SQLiteDatabase) ShrinkMemory(ctx context.Context) error {
	if _, err := db.db.ExecContext(ctx, "PRAGMA optimize;"); err != nil {
		return err
	}
	_, err := db.db.ExecContext(ctx, "PRAGMA shrink_memory;")
	return err
}
