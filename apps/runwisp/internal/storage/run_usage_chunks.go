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

// SaveUsageChunks stores chunks of runs' usage history in one transaction. Each
// replaces the shorter version stored before.
func (db *SQLiteDatabase) SaveUsageChunks(ctx context.Context, chunks []model.UsageChunk) error {
	return db.inTx(ctx, func(q *sqlcdb.Queries) error {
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
		return nil
	})
}

// UsageChunks returns a run's stored history, oldest first. A running run has more
// in memory, which procstat.Sampler.Chunks adds.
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

// SaveUsageHistory stores the chunks and then expires old ones, in one
// transaction.
func (db *SQLiteDatabase) SaveUsageHistory(ctx context.Context, w model.UsageHistoryWrite) error {
	return db.inTx(ctx, func(q *sqlcdb.Queries) error {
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
		return nil
	})
}

// UsageHistory returns the machine history's chunks with buckets of intervalS
// seconds that start in [fromMs, toMs).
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
