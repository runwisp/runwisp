// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	rdebug "runtime/debug"
	"sync/atomic"
	"time"

	"log/slog"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

// RetentionCleaner prunes old runs and their logs.
type RetentionCleaner struct {
	db           storage.RunRepository
	tasks        *TaskRegistry
	interval     time.Duration
	cancel       context.CancelFunc
	logDir       string
	maxTotalSize atomic.Int64 // swapped by SetMaxTotalSize on a config reload
	eventBus     *events.Bus
}

// NewRetentionCleaner reads tasks on every pass, so reloads are picked up.
// eventBus may be nil.
func NewRetentionCleaner(db storage.RunRepository, tasks *TaskRegistry, interval time.Duration, logDir string, maxTotalSize int64, eventBus *events.Bus) *RetentionCleaner {
	if interval == 0 {
		interval = time.Hour
	}

	cleaner := &RetentionCleaner{
		db:       db,
		tasks:    tasks,
		interval: interval,
		logDir:   logDir,
		eventBus: eventBus,
	}
	cleaner.maxTotalSize.Store(maxTotalSize)
	return cleaner
}

func (cleaner *RetentionCleaner) SetMaxTotalSize(n int64) {
	cleaner.maxTotalSize.Store(n)
}

// publishDeleted lets clients that count runs live, like the dashboard, stay in
// sync. It mirrors runService.publishDeleted in internal/server.
func (cleaner *RetentionCleaner) publishDeleted(runID, taskName string) {
	cleaner.eventBus.Publish(events.EventRunDeleted, events.RunDeletedEvent{
		RunID:    runID,
		TaskName: taskName,
	})
}

// deleteClaimedRuns finishes durable cleanup claims. Files go before rows, so a
// failed delete or a crash leaves a claim the next sweep can retry.
func deleteClaimedRuns(ctx context.Context, db storage.RunRepository, logDir string, refs []storage.RunRef) []storage.RunRef {
	var ids []string
	var removed []storage.RunRef
	for _, ref := range refs {
		if ctx.Err() != nil {
			break
		}
		if err := logutil.RemoveRunLogs(logDir, ref.TaskName, ref.ID, ref.CreatedAt); err != nil {
			slog.Warn("Failed to remove run logs", "id", ref.ID, "err", err)
			continue
		}
		ids = append(ids, ref.ID)
		removed = append(removed, ref)
	}
	if len(ids) == 0 {
		return nil
	}
	if err := db.DeleteRunsByIDs(ctx, ids); err != nil {
		slog.Error("Failed to delete run rows", "count", len(ids), "err", err)
		return nil
	}
	return removed
}

func (cleaner *RetentionCleaner) deleteAndPublish(ctx context.Context, refs []storage.RunRef) []storage.RunRef {
	deleted := deleteClaimedRuns(ctx, cleaner.db, cleaner.logDir, refs)
	if cleaner.eventBus != nil {
		for _, ref := range deleted {
			cleaner.publishDeleted(ref.ID, ref.TaskName)
		}
	}
	return deleted
}

func (cleaner *RetentionCleaner) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	cleaner.cancel = cancel
	// The first pass is synchronous, so a cleanup is complete when Start returns.
	cleaner.cleanOldRuns(ctx)
	startTicker(ctx, cleaner.interval, "Stopping retention cleaner", cleaner.cleanOldRuns)
}

func (cleaner *RetentionCleaner) Stop() {
	cleaner.cancel()
}

func (cleaner *RetentionCleaner) cleanOldRuns(ctx context.Context) {
	slog.Debug("Running retention cleanup")

	pending, err := cleaner.db.ListPendingRetentionDeletes(ctx)
	if err != nil {
		slog.Warn("Could not list pending retention deletes", "err", err)
		return
	}
	allIDs := cleaner.selectRetentionCandidates(ctx)

	var claimed []storage.RunRef
	if len(allIDs) > 0 {
		claimed, err = cleaner.db.ClaimRetentionDeletes(ctx, allIDs)
		if err != nil {
			slog.Error("Could not claim runs for retention", "err", err)
		}
	}
	deleted := cleaner.deleteAndPublish(ctx, append(pending, claimed...))
	counts := make(map[string]int)
	for _, ref := range deleted {
		counts[ref.TaskName]++
	}
	for task, count := range counts {
		slog.Info("Retention cleaned runs", "count", count, "task", task)
	}

	totalDeleted := len(deleted)
	if totalDeleted > 0 {
		slog.Info("Retention cleanup complete", "deleted", totalDeleted)
	}

	sizeDeleted := 0
	// Finish outstanding removals before choosing more runs for the size cap.
	if err == nil && totalDeleted == len(pending)+len(claimed) {
		sizeDeleted = cleaner.enforceMaxTotalSize(ctx)
	}

	// Only after an actual cleanup: MemoryReclaimer covers the idle case, and a
	// full GC on every empty pass gains nothing.
	if totalDeleted > 0 || sizeDeleted > 0 {
		rdebug.FreeOSMemory()
	}
}

func (cleaner *RetentionCleaner) selectRetentionCandidates(ctx context.Context) []string {
	var allIDs []string
	cleaner.tasks.Range(func(_ string, task *model.Task) bool {
		// For KeepRuns and KeepSkips nil is no cap and 0 keeps none; for KeepFor 0
		// is no cap.
		if task.KeepFor <= 0 && task.KeepRuns == nil && task.KeepSkips == nil {
			return true
		}

		ids, err := cleaner.db.SelectOldRunIDs(ctx, task)
		if err != nil {
			slog.Error("Failed to select old runs", "task", task.Name, "err", err)
			return true
		}

		allIDs = append(allIDs, ids...)
		return true
	})

	return allIDs
}

// enforceMaxTotalSize deletes the oldest completed runs while the log directory
// exceeds the cap, and returns how many. When active runs' logs and stray files
// alone exceed it, deleting history wouldn't help, so it only warns.
func (cleaner *RetentionCleaner) enforceMaxTotalSize(ctx context.Context) int {
	limit := cleaner.maxTotalSize.Load()
	if limit <= 0 || cleaner.logDir == "" {
		return 0
	}

	totalSize := dirSize(cleaner.logDir)
	if totalSize <= limit {
		return 0
	}

	deletable, deletableBytes, err := cleaner.deletableRuns(ctx)
	if err != nil {
		slog.Warn("Could not list runs to enforce storage.max_size", "err", err)
		return 0
	}
	if totalSize-deletableBytes > limit {
		slog.Warn("Log storage exceeds storage.max_size, but completed runs are not the cause; keeping them. "+
			"Active runs' logs and files not attached to any run alone are over the limit: raise storage.max_size or remove the stray files",
			"current", config.FormatByteSize(totalSize), "limit", config.FormatByteSize(limit),
			"completed_runs", config.FormatByteSize(deletableBytes), "other", config.FormatByteSize(totalSize-deletableBytes))
		return 0
	}

	slog.Warn("Log storage exceeds storage.max_size, purging oldest runs",
		"current", config.FormatByteSize(totalSize), "limit", config.FormatByteSize(limit))

	// The shortest oldest-first prefix that gets under the cap.
	var ids []string
	for _, run := range deletable {
		if totalSize <= limit {
			break
		}
		ids = append(ids, run.id)
		totalSize -= run.bytes
	}
	claimed, err := cleaner.db.ClaimRetentionDeletes(ctx, ids)
	if err != nil {
		slog.Warn("Could not claim runs during size enforcement", "err", err)
		return 0
	}
	deleted := len(cleaner.deleteAndPublish(ctx, claimed))
	if deleted > 0 {
		slog.Info("Purged runs to enforce storage.max_size", "deleted", deleted)
	}
	return deleted
}

// sizedRun is a completed run and the bytes of its log files.
type sizedRun struct {
	id    string
	bytes int64
}

// deletableRuns lists the completed runs that still have log files, oldest first,
// and their total size.
func (cleaner *RetentionCleaner) deletableRuns(ctx context.Context) ([]sizedRun, int64, error) {
	const pageSize = 100
	var (
		runs  []sizedRun
		bytes int64
	)
	for offset := 0; ; offset += pageSize {
		page, err := cleaner.db.QueryRuns(ctx, storage.RunQuery{
			Limit:         pageSize,
			Offset:        offset,
			SortField:     storage.SortColumnCreatedAt,
			SortDirection: storage.SortAsc,
		})
		if err != nil {
			return nil, 0, err
		}
		for _, run := range page {
			if !run.Status.IsTerminal() {
				continue
			}
			if size := cleaner.runLogBytes(run); size > 0 {
				runs = append(runs, sizedRun{id: run.ID, bytes: size})
				bytes += size
			}
		}
		if len(page) < pageSize {
			return runs, bytes, nil
		}
	}
}

// runLogBytes counts exactly the files RemoveRunLogs deletes and dirSize counted.
func (cleaner *RetentionCleaner) runLogBytes(run model.Run) int64 {
	var total int64
	for _, p := range logutil.LogFiles(logutil.ResolveRunLogPath(cleaner.logDir, run.TaskName, run.ID, run.CreatedAt)) {
		if info, err := os.Lstat(p); err == nil && !info.IsDir() {
			total += info.Size()
		}
	}
	return total
}

func dirSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, e := d.Info(); e == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
