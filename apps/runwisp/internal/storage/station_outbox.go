// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"

	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// OutboxUpdate is an execution update waiting for the station's ack. Payload is its
// JSON without the seq, which is the row key.
type OutboxUpdate struct {
	Seq         int64
	ExecutionID string
	Finished    bool
	Payload     []byte
}

// OutboxExecution has updates still in the outbox. Finished means one of them
// reports its end.
type OutboxExecution struct {
	ExecutionID string
	Finished    bool
}

// StationOutboxRepository keeps execution updates until the station acks them. Seq
// numbers only ever grow, across deletes and restarts.
type StationOutboxRepository interface {
	// AppendOutboxUpdate returns the update's seq.
	AppendOutboxUpdate(ctx context.Context, executionID string, finished bool, payload []byte) (int64, error)
	// ListOutboxUpdates returns up to limit updates with seq > after, in order.
	ListOutboxUpdates(ctx context.Context, after int64, limit int) ([]OutboxUpdate, error)
	// AckOutboxUpdates deletes every update up to and including seq.
	AckOutboxUpdates(ctx context.Context, seq int64) error
	// ListOutboxExecutions goes by each execution's first stored update, oldest
	// first.
	ListOutboxExecutions(ctx context.Context) ([]OutboxExecution, error)
	// FirstOutboxSeq returns the lowest stored seq of executionID, 0 for none.
	FirstOutboxSeq(ctx context.Context, executionID string) (int64, error)
}

func (db *SQLiteDatabase) AppendOutboxUpdate(ctx context.Context, executionID string, finished bool, payload []byte) (int64, error) {
	return db.q.InsertOutboxUpdate(ctx, sqlcdb.InsertOutboxUpdateParams{
		ExecutionID: executionID,
		Finished:    boolToInt64(finished),
		Payload:     string(payload),
	})
}

func (db *SQLiteDatabase) ListOutboxUpdates(ctx context.Context, after int64, limit int) ([]OutboxUpdate, error) {
	rows, err := db.q.ListOutboxUpdates(ctx, sqlcdb.ListOutboxUpdatesParams{Seq: after, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]OutboxUpdate, len(rows))
	for i, r := range rows {
		out[i] = OutboxUpdate{Seq: r.Seq, ExecutionID: r.ExecutionID, Finished: r.Finished != 0, Payload: []byte(r.Payload)}
	}
	return out, nil
}

func (db *SQLiteDatabase) AckOutboxUpdates(ctx context.Context, seq int64) error {
	return db.q.DeleteOutboxUpdatesThrough(ctx, seq)
}

func (db *SQLiteDatabase) ListOutboxExecutions(ctx context.Context) ([]OutboxExecution, error) {
	rows, err := db.q.ListOutboxExecutions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]OutboxExecution, len(rows))
	for i, r := range rows {
		out[i] = OutboxExecution{ExecutionID: r.ExecutionID, Finished: r.Finished != 0}
	}
	return out, nil
}

func (db *SQLiteDatabase) FirstOutboxSeq(ctx context.Context, executionID string) (int64, error) {
	return db.q.FirstOutboxSeq(ctx, executionID)
}

// ResetStationInstall stores installID under key and, in the same transaction,
// forgets what the old install owed its station: unacked updates, usage reports, pending log
// uploads and the runs' execution ids.
func (db *SQLiteDatabase) ResetStationInstall(ctx context.Context, key, installID string) error {
	return db.inTx(ctx, func(q *sqlcdb.Queries) error {
		for _, step := range []func(context.Context) error{q.DeleteAllOutboxUpdates, q.DeleteAllPendingLogUploads, q.DeleteAllStationUsage, q.ClearExecutionIDs} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		return q.SetConfigValue(ctx, sqlcdb.SetConfigValueParams{Key: key, Value: installID})
	})
}
