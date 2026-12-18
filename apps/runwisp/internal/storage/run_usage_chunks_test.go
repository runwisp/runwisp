// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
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
	first := model.UsageChunk{RunID: ids[0], Seq: 0, StartMs: 1000, Data: []byte{1, 2}}
	second := model.UsageChunk{RunID: ids[0], Seq: 1, StartMs: 2000, Data: []byte{1, 4}}
	other := model.UsageChunk{RunID: ids[1], Seq: 0, StartMs: 3000, Data: []byte{1, 8}}
	for _, c := range []model.UsageChunk{second, first, other} {
		require.NoError(t, db.SaveUsageChunk(ctx, c))
	}
	first.Data = []byte{1, 2, 3, 4}
	require.NoError(t, db.SaveUsageChunk(ctx, first))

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
