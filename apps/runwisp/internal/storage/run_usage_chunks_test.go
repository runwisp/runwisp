// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func TestUsageChunksGrowInPlaceAndGoWithTheirRun(t *testing.T) {
	ctx := t.Context()
	db, err := New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	var ids []string
	for range 2 {
		run := &model.Run{ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseEnded, TriggeredBy: model.TriggeredByAPI, CreatedAt: time.Now()}
		require.NoError(t, db.CreateRun(ctx, run))
		ids = append(ids, run.ID)
	}
	first := model.UsageChunk{Series: ids[0], Seq: 0, StartMs: 1000, Data: []byte{1, 2}}
	second := model.UsageChunk{Series: ids[0], Seq: 1, StartMs: 2000, Data: []byte{1, 4}}
	other := model.UsageChunk{Series: ids[1], Seq: 0, StartMs: 3000, Data: []byte{1, 8}}
	require.NoError(t, db.SaveUsageChunks(ctx, []model.UsageChunk{second, first, other}))
	first.Data = []byte{1, 2, 3, 4}
	require.NoError(t, db.SaveUsageChunks(ctx, []model.UsageChunk{first}))

	got, err := db.UsageChunks(ctx, ids[0])
	require.NoError(t, err)
	assert.Equal(t, []model.UsageChunk{first, second}, got)

	require.NoError(t, db.DeleteRunsByIDs(ctx, ids[:1]))
	got, err = db.UsageChunks(ctx, ids[0])
	require.NoError(t, err)
	assert.Empty(t, got)
	got, err = db.UsageChunks(ctx, ids[1])
	require.NoError(t, err)
	assert.Equal(t, []model.UsageChunk{other}, got)
}

func TestUsageHistoryIsKeptPerLengthAndExpires(t *testing.T) {
	ctx := t.Context()
	db, err := New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	// [version][interval in ms][cores] then the buckets.
	chunk := func(series string, interval time.Duration, start int64, buckets ...byte) model.UsageChunk {
		data := binary.AppendUvarint([]byte{2}, uint64(interval.Milliseconds()))
		data = binary.AppendUvarint(data, 1)
		return model.UsageChunk{Series: series, StartMs: start, Data: append(data, buckets...)}
	}
	require.NoError(t, db.SaveUsageHistory(ctx, model.UsageHistoryWrite{Chunks: []model.UsageChunk{
		chunk("host", 5*time.Second, 1000, 2, 2), chunk("host", 15*time.Second, 1000, 2, 2), chunk("task:a", 5*time.Second, 2000, 2, 2),
	}}))
	// A longer version replaces the shorter one; old 5s chunks expire.
	require.NoError(t, db.SaveUsageHistory(ctx, model.UsageHistoryWrite{
		Chunks: []model.UsageChunk{chunk("task:a", 5*time.Second, 2000, 2, 2, 0, 0)},
		Expire: map[int64]int64{5: 1500},
	}))

	got, err := db.UsageHistory(ctx, 5, 0, 10_000)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "task:a", got[0].Series)
	assert.Len(t, got[0].Data, 8)

	got, err = db.UsageHistory(ctx, 15, 0, 1000)
	require.NoError(t, err)
	assert.Empty(t, got, "only chunks starting in the range")
	got, err = db.UsageHistory(ctx, 15, 1000, 1001)
	require.NoError(t, err)
	assert.Len(t, got, 1)

	// The same bucket from another daemon start is kept beside it.
	later := chunk("host", 15*time.Second, 1000, 2, 2)
	later.Seq = 1
	require.NoError(t, db.SaveUsageHistory(ctx, model.UsageHistoryWrite{Chunks: []model.UsageChunk{later}}))
	got, err = db.UsageHistory(ctx, 15, 1000, 1001)
	require.NoError(t, err)
	assert.Len(t, got, 2)
}
