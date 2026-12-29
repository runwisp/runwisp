// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

func TestStationUsageWaitsForTheStation(t *testing.T) {
	db := setupTestDB(t)
	ctx := t.Context()
	day := (24 * time.Hour).Milliseconds()
	report := func(at int64) model.UsageReport {
		return model.UsageReport{StartMs: at, Cores: 2, Seconds: []int64{60}, Series: []model.UsageReportLine{{Series: "host", CPUMs: []int64{5}}}}
	}
	for _, at := range []int64{day, 5 * day, 9 * day} {
		require.NoError(t, db.SaveStationUsage(ctx, report(at)))
	}
	id, got, ok, err := db.NextStationUsage(ctx)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, report(5*day), got, "the oldest within a week")
	require.NoError(t, db.DeleteStationUsage(ctx, id))
	_, got, _, _ = db.NextStationUsage(ctx)
	assert.Equal(t, 9*day, got.StartMs)

	require.NoError(t, db.ResetStationInstall(ctx, "k", "v"))
	_, _, ok, err = db.NextStationUsage(ctx)
	require.NoError(t, err)
	assert.False(t, ok)
}
