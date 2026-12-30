// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeParams_NullAndEmptyYieldNil(t *testing.T) {
	assert.Nil(t, decodeParams(nil, "run-1"))
	empty := ""
	assert.Nil(t, decodeParams(&empty, "run-1"))
}

func TestDecodeParams_ValidRoundTrips(t *testing.T) {
	raw := `{"--region":"eu","source":"/data"}`
	got := decodeParams(&raw, "run-1")
	assert.Equal(t, map[string]string{"--region": "eu", "source": "/data"}, got)
}

func TestDecodeParams_CorruptDegradesToNil(t *testing.T) {
	// A malformed params_json must never fail the row — the run still exists,
	// only its params are unreadable — so one corrupt row can't wedge a batch
	// like GetPendingRuns on boot.
	raw := `{not json`
	assert.Nil(t, decodeParams(&raw, "run-1"))
}

// dbUTC is UTC as the SQLite driver returns it, so whole runs compare equal. It
// parses a numeric offset, which gives time.Local on a machine that runs in UTC.
var dbUTC = func() *time.Location {
	t, err := time.Parse(time.RFC3339, "2026-01-02T00:00:00+00:00")
	if err != nil {
		panic(err)
	}
	return t.Location()
}()

// TestRunRoundTrip fills every field of a run, so a new one that is missing from the
// column lists or the converters fails here instead of reading back empty.
func TestRunRoundTrip(t *testing.T) {
	run := &model.Run{
		Status:    model.PhaseEnded,
		EndReason: new(model.ReasonFailed),
		Params:    map[string]string{"k": "v"},
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, dbUTC),
	}
	// Never stored; model.Run says why for each.
	memoryOnly := []string{"OutputMatched", "Reply", "SkipStreak", "Overlay", "MemoryKiBSeconds"}
	for field, f := range reflect.ValueOf(run).Elem().Fields() {
		if f.IsZero() && !slices.Contains(memoryOnly, field.Name) {
			fillField(t, field.Name, f)
		}
	}
	db := setupTestDB(t)

	// A run is created before its process starts, so these come with an update.
	created := run.Copy()
	created.Pgid, created.ProcessStart, created.WaitingSince, created.RetryAt = 0, "", nil, nil
	require.NoError(t, db.CreateRun(t.Context(), run))
	got, err := db.GetRun(t.Context(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, created, got)

	require.NoError(t, db.UpdateRun(t.Context(), run))
	got, err = db.GetRun(t.Context(), run.ID)
	require.NoError(t, err)
	assert.Equal(t, run, got)
}

func fillField(t *testing.T, name string, f reflect.Value) {
	t.Helper()
	if f.Kind() == reflect.Pointer {
		f.Set(reflect.New(f.Type().Elem()))
		f = f.Elem()
	}
	switch {
	case f.Type() == reflect.TypeFor[time.Time]():
		f.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, len(name), 0, dbUTC)))
	case f.Kind() == reflect.String:
		f.SetString(name)
	case f.CanInt():
		f.SetInt(int64(len(name)))
	case f.Kind() == reflect.Bool:
		f.SetBool(true)
	default:
		t.Fatalf("teach fillField about %s (%s)", name, f.Type())
	}
}
