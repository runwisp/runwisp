// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// SaveUsageChunk stores a chunk of a run's CPU and memory history, replacing the
// shorter version of it stored before.
func (db *SQLiteDatabase) SaveUsageChunk(ctx context.Context, c model.UsageChunk) error {
	return db.q.UpsertUsageChunk(ctx, sqlcdb.UpsertUsageChunkParams{
		RunID:   c.RunID,
		Seq:     int64(c.Seq),
		StartMs: c.StartMs,
		Data:    c.Data,
	})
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
		chunks[i] = model.UsageChunk{RunID: r.RunID, Seq: int(r.Seq), StartMs: r.StartMs, Data: r.Data}
	}
	return chunks, nil
}
