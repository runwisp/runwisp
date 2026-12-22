// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTerminalRun(taskName string) *model.Run {
	return &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    taskName,
		Status:      model.PhaseEnded,
		EndReason:   model.EndReasonPtr(model.ReasonSuccess),
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
}

// More explicit ids than SQLite accepts bind variables for must still be
// soft-deleted, with the refs of every chunk returned.
func TestSoftDeleteRunsByIDsBeyondSQLiteVariableLimit(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	first, last := newTerminalRun("task1"), newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, first))
	require.NoError(t, db.CreateRun(ctx, last))

	ids := []string{first.ID}
	for i := range 40000 {
		ids = append(ids, fmt.Sprintf("absent-%d", i))
	}
	ids = append(ids, last.ID)

	refs, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: ids}, time.Now())
	require.NoError(t, err)
	require.Len(t, refs, 2)
	assert.ElementsMatch(t, []string{first.ID, last.ID}, []string{refs[0].ID, refs[1].ID})
}

func TestSoftDeleteHidesRunFromReads(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	r1 := newTerminalRun("task1")
	r2 := newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, r1))
	require.NoError(t, db.CreateRun(ctx, r2))

	refs, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{r1.ID}}, time.Now())
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, r1.ID, refs[0].ID)
	assert.Equal(t, r1.TaskName, refs[0].TaskName)

	// GetRun: soft-deleted row is hidden.
	_, err = db.GetRun(ctx, r1.ID)
	assert.ErrorIs(t, err, ErrNotFound)

	// GetRun: peer row is still visible.
	got, err := db.GetRun(ctx, r2.ID)
	require.NoError(t, err)
	assert.Equal(t, r2.ID, got.ID)

	// QueryRuns: only the surviving run shows up.
	runs, err := db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{TaskName: "task1"}, Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 1)
	assert.Equal(t, r2.ID, runs[0].ID)

	// Counts ignore soft-deleted rows.
	countF, err := db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "task1"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), countF)
}

func TestSoftDeleteSkipsActiveRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	terminal := newTerminalRun("task1")
	running := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhaseRunning,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	pending := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhasePending,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	require.NoError(t, db.CreateRun(ctx, terminal))
	require.NoError(t, db.CreateRun(ctx, running))
	require.NoError(t, db.CreateRun(ctx, pending))

	refs, err := db.SoftDeleteRuns(ctx,
		model.RunSelector{IDs: []string{terminal.ID, running.ID, pending.ID}},
		time.Now(),
	)
	require.NoError(t, err)
	require.Len(t, refs, 1, "only the terminal run should be soft-deleted")
	assert.Equal(t, terminal.ID, refs[0].ID)

	// Active runs remain visible.
	_, err = db.GetRun(ctx, running.ID)
	require.NoError(t, err)
	_, err = db.GetRun(ctx, pending.ID)
	require.NoError(t, err)
}

func TestRestoreRunsReversesSoftDelete(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	r := newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, r))

	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{r.ID}}, time.Now())
	require.NoError(t, err)

	// Sanity: hidden.
	_, err = db.GetRun(ctx, r.ID)
	require.ErrorIs(t, err, ErrNotFound)

	restored, err := db.RestoreRuns(ctx, model.RunSelector{IDs: []string{r.ID}})
	require.NoError(t, err)
	require.Len(t, restored, 1)
	assert.Equal(t, r.ID, restored[0].ID)

	got, err := db.GetRun(ctx, r.ID)
	require.NoError(t, err)
	assert.Equal(t, r.ID, got.ID)
}

func TestClaimExpiredSoftDeletesThenDeleteHardDeletesPastTTL(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	old := newTerminalRun("task1")
	fresh := newTerminalRun("task1")
	// A coarse clock (macOS) can stamp both runs identically, and the
	// CreatedBefore bound is inclusive, so keep fresh strictly newer.
	fresh.CreatedAt = old.CreatedAt.Add(time.Second)
	require.NoError(t, db.CreateRun(ctx, old))
	require.NoError(t, db.CreateRun(ctx, fresh))

	// Old: soft-deleted 10s ago. Fresh: just now.
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{old.ID}}, time.Now().Add(-10*time.Second))
	require.NoError(t, err)
	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{fresh.ID}}, time.Now())
	require.NoError(t, err)

	// TTL=5s: old is past it, fresh is not.
	refs, err := db.ClaimExpiredSoftDeletes(ctx, 5*time.Second)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, old.ID, refs[0].ID)

	// Either restore selector must respect the claim.
	restored, err := db.RestoreRuns(ctx, model.RunSelector{IDs: []string{old.ID}})
	require.NoError(t, err)
	require.Empty(t, restored)
	restored, err = db.RestoreRuns(ctx, model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: old.TaskName, CreatedBefore: &old.CreatedAt}})
	require.NoError(t, err)
	require.Empty(t, restored)

	require.NoError(t, db.DeleteRunsByIDs(ctx, []string{refs[0].ID}))

	// Restoring the fresh run should still work — it was never selected.
	restored, err = db.RestoreRuns(ctx, model.RunSelector{IDs: []string{fresh.ID}})
	require.NoError(t, err)
	require.Len(t, restored, 1)

	// Restoring the old run finds nothing — it's hard-deleted now.
	restored, err = db.RestoreRuns(ctx, model.RunSelector{IDs: []string{old.ID}})
	require.NoError(t, err)
	assert.Empty(t, restored)
}

func TestRestoreRunsMatchAllReversesSoftDelete(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	r1 := newTerminalRun("task1")
	r2 := newTerminalRun("task1")
	r3 := newTerminalRun("task2")
	for _, r := range []*model.Run{r1, r2, r3} {
		require.NoError(t, db.CreateRun(ctx, r))
	}

	// Soft-delete all three runs.
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{r1.ID, r2.ID, r3.ID}}, time.Now())
	require.NoError(t, err)

	// MatchAll for task1 restores both r1 and r2 (task2's r3 is untouched).
	restored, err := db.RestoreRuns(ctx, model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: "task1"}})
	require.NoError(t, err)
	require.Len(t, restored, 2)

	// r3 is still soft-deleted.
	_, err = db.GetRun(ctx, r3.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

// TestRestoreRunsMatchAllReturnsOnlyRestoredRows guards the regression where
// RestoreRuns (MatchAll) re-selected every non-deleted run matching the filter
// instead of only the rows it restored — inflating the affected count and
// triggering a run.updated event storm for runs that were never soft-deleted.
func TestRestoreRunsMatchAllReturnsOnlyRestoredRows(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	// One soft-deleted run and several live runs, all matching the filter.
	deleted := newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, deleted))
	var live []*model.Run
	for i := 0; i < 5; i++ {
		r := newTerminalRun("task1")
		require.NoError(t, db.CreateRun(ctx, r))
		live = append(live, r)
	}

	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{deleted.ID}}, time.Now())
	require.NoError(t, err)

	restored, err := db.RestoreRuns(ctx, model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: "task1"}})
	require.NoError(t, err)
	require.Len(t, restored, 1, "restore must return only the row it actually restored")
	assert.Equal(t, deleted.ID, restored[0].ID)

	// Sanity: the live rows were never touched and are still visible.
	for _, r := range live {
		_, err := db.GetRun(ctx, r.ID)
		require.NoError(t, err)
	}
}

func TestPurgeAllOnBoot(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	r := newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, r))
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{r.ID}}, time.Now())
	require.NoError(t, err)

	// TTL=0 selects everything currently soft-deleted (boot-time scenario).
	refs, err := db.ClaimExpiredSoftDeletes(ctx, 0)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, r.ID, refs[0].ID)

	require.NoError(t, db.DeleteRunsByIDs(ctx, []string{refs[0].ID}))

	restored, err := db.RestoreRuns(ctx, model.RunSelector{IDs: []string{r.ID}})
	require.NoError(t, err)
	assert.Empty(t, restored)
}

func TestResolveSelectorIDsHonorsStatusFilter(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	terminal := newTerminalRun("task1")
	running := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhaseRunning,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	other := newTerminalRun("task2")
	require.NoError(t, db.CreateRun(ctx, terminal))
	require.NoError(t, db.CreateRun(ctx, running))
	require.NoError(t, db.CreateRun(ctx, other))

	// MatchAll for task1 without status filter resolves both.
	refs, err := db.ResolveSelectorIDs(ctx,
		model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: "task1"}},
		"",
	)
	require.NoError(t, err)
	assert.Len(t, refs, 2)

	// Status filter narrows to running rows only.
	refs, err = db.ResolveSelectorIDs(ctx,
		model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: "task1"}},
		string(model.PhaseRunning),
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, running.ID, refs[0].ID)

	// Soft-deleted rows are excluded.
	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{terminal.ID}}, time.Now())
	require.NoError(t, err)
	refs, err = db.ResolveSelectorIDs(ctx,
		model.RunSelector{MatchAll: true, Filter: model.RunFilter{TaskName: "task1"}},
		"",
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, running.ID, refs[0].ID)
}

func TestResolveSelectorIDsByExplicitIDs(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	terminal := newTerminalRun("task1")
	running := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhaseRunning,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
	require.NoError(t, db.CreateRun(ctx, terminal))
	require.NoError(t, db.CreateRun(ctx, running))

	// Explicit IDs path without a status filter resolves both rows.
	refs, err := db.ResolveSelectorIDs(ctx,
		model.RunSelector{IDs: []string{terminal.ID, running.ID}},
		"",
	)
	require.NoError(t, err)
	assert.Len(t, refs, 2)

	// Status filter narrows the explicit-ID set.
	refs, err = db.ResolveSelectorIDs(ctx,
		model.RunSelector{IDs: []string{terminal.ID, running.ID}},
		string(model.PhaseRunning),
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, running.ID, refs[0].ID)

	// Soft-deleted rows drop out of the IDs path too.
	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{terminal.ID}}, time.Now())
	require.NoError(t, err)
	refs, err = db.ResolveSelectorIDs(ctx,
		model.RunSelector{IDs: []string{terminal.ID, running.ID}},
		"",
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, running.ID, refs[0].ID)
}

func TestSelectorMatchAllRespectsExceptIDs(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	keep := newTerminalRun("task1")
	skip := newTerminalRun("task1")
	require.NoError(t, db.CreateRun(ctx, keep))
	require.NoError(t, db.CreateRun(ctx, skip))

	refs, err := db.SoftDeleteRuns(ctx,
		model.RunSelector{
			MatchAll:  true,
			Filter:    model.RunFilter{TaskName: "task1"},
			ExceptIDs: []string{skip.ID},
		},
		time.Now(),
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, keep.ID, refs[0].ID)

	// skip is still visible.
	_, err = db.GetRun(ctx, skip.ID)
	require.NoError(t, err)
}

// TestSelectorMatchAllNewGateWithExceptIDs proves the new named filter gates
// (here triggered_by) compose with the trailing `except_ids` slice: sqlc
// appends the slice's bind params after every named scalar, so a new gate must
// not disturb that ordering. A regression here surfaces as a SQL bind mismatch.
func TestSelectorMatchAllNewGateWithExceptIDs(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	apiKeep := newTerminalRun("task1")
	apiSkip := newTerminalRun("task1")
	cronRun := newTerminalRun("task1")
	cronRun.TriggeredBy = model.TriggeredByCron
	for _, r := range []*model.Run{apiKeep, apiSkip, cronRun} {
		require.NoError(t, db.CreateRun(ctx, r))
	}

	// MatchAll api-triggered runs, excepting apiSkip — cronRun is filtered out
	// by the gate, apiSkip by the slice, leaving only apiKeep.
	refs, err := db.SoftDeleteRuns(ctx,
		model.RunSelector{
			MatchAll:  true,
			Filter:    model.RunFilter{TriggeredBy: string(model.TriggeredByAPI)},
			ExceptIDs: []string{apiSkip.ID},
		},
		time.Now(),
	)
	require.NoError(t, err)
	require.Len(t, refs, 1)
	assert.Equal(t, apiKeep.ID, refs[0].ID)

	// The excepted run and the gate-filtered run both survive.
	_, err = db.GetRun(ctx, apiSkip.ID)
	require.NoError(t, err)
	_, err = db.GetRun(ctx, cronRun.ID)
	require.NoError(t, err)
}

func TestLastRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	at := func(min int) *time.Time {
		ts := time.Date(2026, 10, 9, 3, min, 0, 0, time.UTC)
		return &ts
	}
	older := newTerminalRun("job")
	older.StartedAt = at(0)
	newest := newTerminalRun("job")
	newest.StartedAt = at(5)
	deleted := newTerminalRun("job")
	deleted.StartedAt = at(9)
	pending := newTerminalRun("job") // never started: skipped, missed and queued rows
	pending.Status = model.PhasePending
	pending.EndReason = nil
	for _, r := range []*model.Run{older, newest, deleted, pending} {
		require.NoError(t, db.CreateRun(ctx, r))
	}
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{deleted.ID}}, time.Now())
	require.NoError(t, err)

	got, err := db.LastRuns(ctx, []string{"job", "never-ran"})
	require.NoError(t, err)
	require.Len(t, got, 1, "tasks without a started run are absent")
	assert.Equal(t, newest.ID, got["job"].ID)
}

// TestLastEndedRuns: while a run is in progress, the run that ended before it
// is the task's last ended run.
func TestLastEndedRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	at := func(min int) *time.Time {
		ts := time.Date(2026, 10, 9, 3, min, 0, 0, time.UTC)
		return &ts
	}
	failed := newTerminalRun("job")
	failed.StartedAt, failed.IsFailure = at(0), true
	running := newTerminalRun("job")
	running.StartedAt, running.Status, running.EndReason = at(5), model.PhaseRunning, nil
	// Talking with an agent about the failure doesn't end it.
	reply := newTerminalRun("job")
	reply.StartedAt, reply.ChatID, reply.Message = at(6), &failed.ID, new("why?")
	for _, r := range []*model.Run{failed, running, reply} {
		require.NoError(t, db.CreateRun(ctx, r))
	}

	last, err := db.LastRuns(ctx, []string{"job"})
	require.NoError(t, err)
	assert.Equal(t, running.ID, last["job"].ID)
	ended, err := db.LastEndedRuns(ctx, []string{"job", "never-ran"})
	require.NoError(t, err)
	require.Len(t, ended, 1)
	assert.Equal(t, failed.ID, ended["job"].ID)
}

// TestLastRuns_FailedMissedRunCounts: a missed run never starts, but when it is
// classed as a failure it is the task's last outcome and must not stay hidden
// behind the run before it. A skipped run that isn't a failure still doesn't
// mask anything.
func TestLastRuns_FailedMissedRunCounts(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()

	at := func(min int) time.Time { return time.Date(2026, 10, 9, 3, min, 0, 0, time.UTC) }
	ok := newTerminalRun("job")
	ok.CreatedAt, ok.StartedAt = at(0), new(at(0))
	missed := newTerminalRun("job")
	missed.CreatedAt, missed.EndReason, missed.IsFailure = at(5), model.EndReasonPtr(model.ReasonMissed), true
	skipped := newTerminalRun("job")
	skipped.CreatedAt, skipped.EndReason = at(9), model.EndReasonPtr(model.ReasonSkipped)
	for _, r := range []*model.Run{ok, missed, skipped} {
		require.NoError(t, db.CreateRun(ctx, r))
	}

	got, err := db.LastRuns(ctx, []string{"job"})
	require.NoError(t, err)
	assert.Equal(t, missed.ID, got["job"].ID)
}

// TestPreviousRunFailed: the run before a success decides whether it is a
// recovery. The run itself, unended and deleted rows, and a skipped run that
// isn't a failure are all looked past.
func TestPreviousRunFailed(t *testing.T) {
	ctx := t.Context()
	db, err := New(":memory:")
	require.NoError(t, err)
	defer db.Close()

	at := func(min int) time.Time { return time.Date(2026, 10, 9, 3, min, 0, 0, time.UTC) }
	failed := newTerminalRun("job")
	failed.CreatedAt, failed.StartedAt, failed.EndReason, failed.IsFailure = at(0), new(at(0)), model.EndReasonPtr(model.ReasonFailed), true
	skipped := newTerminalRun("job")
	skipped.CreatedAt, skipped.EndReason = at(2), model.EndReasonPtr(model.ReasonSkipped)
	deleted := newTerminalRun("job")
	deleted.CreatedAt, deleted.StartedAt = at(3), new(at(3))
	running := newTerminalRun("job")
	running.CreatedAt, running.StartedAt, running.Status, running.EndReason = at(4), new(at(4)), model.PhaseRunning, nil
	current := newTerminalRun("job")
	current.CreatedAt, current.StartedAt = at(5), new(at(5))
	for _, r := range []*model.Run{failed, skipped, deleted, running, current} {
		require.NoError(t, db.CreateRun(ctx, r))
	}
	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{deleted.ID}}, time.Now())
	require.NoError(t, err)

	got, err := db.PreviousRunFailed(ctx, "job", current.ID)
	require.NoError(t, err)
	assert.True(t, got, "the failed run is the one before the success")

	got, err = db.PreviousRunFailed(ctx, "job", failed.ID)
	require.NoError(t, err)
	assert.False(t, got, "the success after it is the newest other run")

	got, err = db.PreviousRunFailed(ctx, "never-ran", "x")
	require.NoError(t, err)
	assert.False(t, got)
}
