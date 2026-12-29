// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

// stationUsageKeep is how long a report waits for a station that can't be reached.
const stationUsageKeep = 7 * 24 * time.Hour

// SaveStationUsage keeps a usage report until the station has it.
func (db *SQLiteDatabase) SaveStationUsage(ctx context.Context, r model.UsageReport) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return db.inTx(ctx, func(q *sqlcdb.Queries) error {
		if err := q.DeleteStationUsageBefore(ctx, r.StartMs-stationUsageKeep.Milliseconds()); err != nil {
			return err
		}
		return q.InsertStationUsage(ctx, sqlcdb.InsertStationUsageParams{StartMs: r.StartMs, Data: string(data)})
	})
}

// NextStationUsage returns the oldest report the station doesn't have; ok is false
// when it has them all.
func (db *SQLiteDatabase) NextStationUsage(ctx context.Context) (id int64, r model.UsageReport, ok bool, err error) {
	row, err := db.q.NextStationUsage(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, r, false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(row.Data), &r)
	}
	return row.ID, r, err == nil, err
}

func (db *SQLiteDatabase) DeleteStationUsage(ctx context.Context, id int64) error {
	return db.q.DeleteStationUsage(ctx, id)
}
