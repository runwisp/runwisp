// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage"
)

func TestHumaGetRunUsage(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ms := start.UnixMilli()
	chunks := map[string][]model.UsageChunk{
		// Two 2 s buckets, then one more after a gap.
		"ended": {
			{Seq: 0, StartMs: ms, Data: []byte{2, 0xd0, 0x0f, 1, 20, 8, 0, 8}},
			{Seq: 1, StartMs: ms + 10_000, Data: []byte{2, 0xd0, 0x0f, 1, 0, 2}},
		},
		// A chunk that ends before since isn't decoded: this one would fail.
		"long": {
			{Seq: 0, StartMs: ms, Data: []byte{9}},
			{Seq: 1, StartMs: ms + 10_000, Data: []byte{2, 0xd0, 0x0f, 1, 0, 2}},
		},
	}
	srv, repo, _, _ := setupServerWithOpts(t, func(o *Options) {
		o.UsageChunks = func(_ context.Context, id string) ([]model.UsageChunk, error) { return chunks[id], nil }
	})
	ended := start.Add(11 * time.Second)
	repo.On("GetRun", mock.Anything, "ended").Return(&model.Run{ID: "ended", EndedAt: &ended}, nil)
	repo.On("GetRun", mock.Anything, "long").Return(&model.Run{ID: "long"}, nil)
	repo.On("GetRun", mock.Anything, "unmeasured").Return(&model.Run{ID: "unmeasured"}, nil)
	repo.On("GetRun", mock.Anything, "gone").Return(nil, storage.ErrNotFound)

	get := func(id string, since time.Time) ([]model.UsagePoint, error) {
		out, err := srv.humaGetRunUsage(t.Context(), &RunUsageInput{RunIDInput: RunIDInput{RunID: id}, Since: since})
		if err != nil {
			return nil, err
		}
		return out.Body.Points, nil
	}

	all := []model.UsagePoint{
		{StartAt: ms, EndAt: ms + 2000, CPUPercent: 1, MemoryBytes: 4096},
		{StartAt: ms + 2000, EndAt: ms + 4000, CPUPercent: 1, MemoryBytes: 8192},
		{StartAt: ms + 10_000, EndAt: ms + 11_000, MemoryBytes: 1024}, // cut at the run's end
	}
	got, err := get("ended", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, all, got)

	got, err = get("ended", start.Add(2*time.Second))
	require.NoError(t, err)
	assert.Equal(t, all[1:], got)

	got, err = get("long", start.Add(10*time.Second))
	require.NoError(t, err)
	assert.Equal(t, []model.UsagePoint{{StartAt: ms + 10_000, EndAt: ms + 12_000, MemoryBytes: 1024}}, got)

	got, err = get("unmeasured", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, []model.UsagePoint{}, got, "an empty list, not null")

	_, err = get("gone", time.Time{})
	var status huma.StatusError
	require.ErrorAs(t, err, &status)
	assert.Equal(t, http.StatusNotFound, status.GetStatus())
}
