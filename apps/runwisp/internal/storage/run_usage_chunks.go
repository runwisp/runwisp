// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/procstat"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// SaveUsageChunks stores chunks of runs' CPU and memory history in one
// transaction, each replacing the shorter version of it stored before.
func (db *SQLiteDatabase) SaveUsageChunks(ctx context.Context, chunks []model.UsageChunk) error {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := db.q.WithTx(tx)
	for _, c := range chunks {
		if err := q.UpsertUsageChunk(ctx, sqlcdb.UpsertUsageChunkParams{
			RunID:   c.Series,
			Seq:     int64(c.Seq),
			StartMs: c.StartMs,
			Data:    c.Data,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UsageChunks returns the stored chunks of a run's history, oldest first. A
// running run has more in memory: procstat.Sampler.Chunks adds it.
func (db *SQLiteDatabase) UsageChunks(ctx context.Context, runID string) ([]model.UsageChunk, error) {
	rows, err := db.q.ListUsageChunks(ctx, runID)
	if err != nil {
		return nil, err
	}
	chunks := make([]model.UsageChunk, len(rows))
	for i, r := range rows {
		chunks[i] = model.UsageChunk{Series: r.RunID, Seq: int(r.Seq), StartMs: r.StartMs, Data: r.Data}
	}
	return chunks, nil
}

// SaveUsageHistory stores a write of the machine history in one transaction:
// its chunks, then the expiry of old ones.
func (db *SQLiteDatabase) SaveUsageHistory(ctx context.Context, w model.UsageHistoryWrite) error {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := db.q.WithTx(tx)
	for _, c := range w.Chunks {
		interval, ok := procstat.Interval(c)
		if !ok {
			continue
		}
		if err := q.UpsertUsageHistory(ctx, sqlcdb.UpsertUsageHistoryParams{
			Series:    c.Series,
			IntervalS: int64(interval / time.Second),
			StartMs:   c.StartMs,
			Seq:       int64(c.Seq),
			Data:      c.Data,
		}); err != nil {
			return err
		}
	}
	for intervalS, before := range w.Expire {
		if err := q.DeleteUsageHistoryBefore(ctx, sqlcdb.DeleteUsageHistoryBeforeParams{IntervalS: intervalS, StartMs: before}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UsageHistory returns the stored chunks of the machine history with buckets
// intervalS seconds long that start in [fromMs, toMs).
func (db *SQLiteDatabase) UsageHistory(ctx context.Context, intervalS, fromMs, toMs int64) ([]model.UsageChunk, error) {
	rows, err := db.q.ListUsageHistory(ctx, sqlcdb.ListUsageHistoryParams{IntervalS: intervalS, StartMs: fromMs, StartMs_2: toMs})
	if err != nil {
		return nil, err
	}
	chunks := make([]model.UsageChunk, len(rows))
	for i, r := range rows {
		chunks[i] = model.UsageChunk{Series: r.Series, Seq: int(r.Seq), StartMs: r.StartMs, Data: r.Data}
	}
	return chunks, nil
}
