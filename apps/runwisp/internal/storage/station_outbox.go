// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"

	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// OutboxUpdate is one stored execution update waiting for the station's ack.
// Payload is the update's JSON without its seq, which is the row key.
type OutboxUpdate struct {
	Seq         int64
	ExecutionID string
	Finished    bool
	Payload     []byte
}

// OutboxExecution is one execution with updates still in the outbox; Finished
// is set when one of them reports it finished.
type OutboxExecution struct {
	ExecutionID string
	Finished    bool
}

// StationOutboxRepository stores execution updates until the station acks
// them. Seq numbers only ever grow, across deletes and restarts.
type StationOutboxRepository interface {
	// AppendOutboxUpdate stores an update and returns the seq it was assigned.
	AppendOutboxUpdate(ctx context.Context, executionID string, finished bool, payload []byte) (int64, error)
	// ListOutboxUpdates returns up to limit updates with seq > after, in order.
	ListOutboxUpdates(ctx context.Context, after int64, limit int) ([]OutboxUpdate, error)
	// AckOutboxUpdates deletes every update with seq <= seq.
	AckOutboxUpdates(ctx context.Context, seq int64) error
	// ListOutboxExecutions returns each execution with stored updates, oldest
	// (by its first stored update) first.
	ListOutboxExecutions(ctx context.Context) ([]OutboxExecution, error)
	// FirstOutboxSeq returns the lowest seq still stored for executionID, 0
	// when none is.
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

// ResetStationInstall stores installID under key and, in the same
// transaction, forgets everything the old install owed its station: the
// unacked updates, the pending log uploads and the runs' execution ids.
func (db *SQLiteDatabase) ResetStationInstall(ctx context.Context, key, installID string) error {
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	qtx := db.q.WithTx(tx)
	for _, step := range []func(context.Context) error{qtx.DeleteAllOutboxUpdates, qtx.DeleteAllPendingLogUploads, qtx.ClearExecutionIDs} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	if err := qtx.SetConfigValue(ctx, sqlcdb.SetConfigValueParams{Key: key, Value: installID}); err != nil {
		return err
	}
	return tx.Commit()
}
