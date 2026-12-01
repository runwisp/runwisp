// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun_ResourceUsageRoundTrip(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	run := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "backup",
		Status:      model.PhaseRunning,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	require.NoError(t, db.CreateRun(ctx, run))

	fetched, err := db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Nil(t, fetched.PeakMemoryBytes, "unmeasured stays nil")
	assert.Nil(t, fetched.CPUTimeMs)
	assert.Nil(t, fetched.StdoutLines)
	assert.Nil(t, fetched.StderrLines)

	peak, cpu := int64(48<<20), int64(1200)
	run.PeakMemoryBytes, run.CPUTimeMs = &peak, &cpu
	run.StdoutLines, run.StderrLines = new(int64(12)), new(int64(3))
	require.NoError(t, db.UpdateRun(ctx, run))

	fetched, err = db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, &peak, fetched.PeakMemoryBytes)
	assert.Equal(t, &cpu, fetched.CPUTimeMs)
	assert.Equal(t, new(int64(12)), fetched.StdoutLines)
	assert.Equal(t, new(int64(3)), fetched.StderrLines)

	listed, err := db.QueryRuns(ctx, RunQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, &peak, listed[0].PeakMemoryBytes, "list queries carry the columns too")
	assert.Equal(t, &cpu, listed[0].CPUTimeMs)
	assert.Equal(t, new(int64(3)), listed[0].StderrLines)
}

// The killing signal survives a store round trip, so an execution:update
// re-sent for a stored run still carries it; no signal stores NULL and reads
// back as 0.
func TestRun_SignalRoundTrip(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	run := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "backup",
		Status:      model.PhaseRunning,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	require.NoError(t, db.CreateRun(ctx, run))

	var raw *int64
	require.NoError(t, db.(*SQLiteDatabase).db.QueryRowContext(ctx, `SELECT signal FROM runs WHERE id = ?`, run.ID).Scan(&raw))
	assert.Nil(t, raw, "no signal stores NULL")

	run.End(&model.Task{Name: "backup"}, model.ReasonStopped, -1, time.Now())
	run.Signal = 15
	require.NoError(t, db.UpdateRun(ctx, run))

	fetched, err := db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, 15, fetched.Signal)

	run.Signal = 0
	require.NoError(t, db.UpdateRun(ctx, run))
	fetched, err = db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Zero(t, fetched.Signal)
}
