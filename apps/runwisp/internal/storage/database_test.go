// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTestDB(t testing.TB) *SQLiteDatabase {
	t.Helper()
	db, err := New(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newRun(taskName string, phase model.RunPhase) *model.Run {
	return &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    taskName,
		Status:      phase,
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   time.Now(),
	}
}

func TestCreateAndGetRun(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	run := newRun("test-task", model.PhasePending)

	err := db.CreateRun(ctx, run)
	require.NoError(t, err)

	fetched, err := db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, run.ID, fetched.ID)
	assert.Equal(t, run.TaskName, fetched.TaskName)
}

func TestUpdateRun(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	run := newRun("test-task", model.PhasePending)
	require.NoError(t, db.CreateRun(ctx, run))

	run.Status = model.PhaseRunning
	err := db.UpdateRun(ctx, run)
	require.NoError(t, err)

	fetched, err := db.GetRun(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, model.PhaseRunning, fetched.Status)
}

// TestUpdateRun_MissingRowReturnsErrNotFound is the bug-first regression for
// UpdateRun silently succeeding when its WHERE id = ? matches nothing (a
// generated sqlc :exec discards RowsAffected). The persistence hook that
// calls UpdateRun on every run status transition (cmd/runwisp/daemon_services.go)
// treats a nil error as "durably persisted" — a silent no-op there means a
// run's on-disk status can diverge from its in-memory state with no trace in
// the logs, violating "nothing silently fails".
func TestUpdateRun_MissingRowReturnsErrNotFound(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	run := newRun("test-task", model.PhaseRunning)

	err := db.UpdateRun(ctx, run)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestCountRunsFiltered(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhasePending, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task2", Status: model.PhaseEnded, EndReason: new(model.ReasonFailed), TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task3", Status: model.PhaseEnded, EndReason: new(model.ReasonLogOverflow), TriggeredBy: model.TriggeredByAPI}))

	count, err := db.CountRunsFiltered(ctx, model.RunFilter{}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(4), count)

	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: string(model.ReasonSuccess)}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)

	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: string(model.ReasonLogOverflow)}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)

	// A status set matches a run whose phase OR end reason is in the set, so
	// "pending" (a phase) and "failed" (an end reason) together select both.
	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: string(model.PhasePending) + "," + string(model.ReasonFailed)}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count)

	count, err = db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "task1"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count)

	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Search: "task2"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
}

func TestFilterByFailureClassification(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	// A promoted stopped (is_failure=1) and a demoted timeout (is_failure=0):
	// the point of the filter is that classification, not end reason, decides.
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "prod", Status: model.PhaseEnded, EndReason: new(model.ReasonStopped), IsFailure: true, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "prod", Status: model.PhaseEnded, EndReason: new(model.ReasonTimeout), IsFailure: false, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "prod", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), IsFailure: false, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "prod", Status: model.PhaseEnded, EndReason: new(model.ReasonFailed), IsFailure: true, TriggeredBy: model.TriggeredByAPI}))

	// Explicit IsFailure flag matches only the two classified failures.
	count, err := db.CountRunsFiltered(ctx, model.RunFilter{IsFailure: true}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count)

	// The reserved status token decodes to the same thing (the web UI's path).
	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: model.FailureStatusToken}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count, "the failure sentinel filters by is_failure")

	// It OR-combines with a plain status bucket: failures + succeeded = 3.
	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: model.FailureStatusToken + ",succeeded"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(3), count, "the sentinel OR-combines with other status buckets")

	// A plain end-reason filter is unaffected by the classification: the demoted
	// timeout still shows under a raw "timeout" filter.
	count, err = db.CountRunsFiltered(ctx, model.RunFilter{Status: string(model.ReasonTimeout)}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
}

func TestRunSummaryGroupsLogOverflowAsFailed(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "ok", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "bad", Status: model.PhaseEnded, EndReason: new(model.ReasonFailed), IsFailure: true, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "noisy", Status: model.PhaseEnded, EndReason: new(model.ReasonLogOverflow), IsFailure: true, TriggeredBy: model.TriggeredByAPI}))
	// Regression (Bug A): start_failed is classified as a failure (is_failure=1,
	// written once at termination), but the summary query used to omit it,
	// undercounting the "Failed" metric/counter and dropping it from
	// last_failure. Its end_at is the newest, so a correct query surfaces it as
	// the last failure. GetRunSummary now sums the persisted is_failure bit.
	startFailedAt := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "wontstart", Status: model.PhaseEnded, EndReason: new(model.ReasonStartFailed), IsFailure: true, EndedAt: &startFailedAt, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "skipped", Status: model.PhaseEnded, EndReason: new(model.ReasonSkipped), TriggeredBy: model.TriggeredByAPI}))
	// A failed reply to an agent chat is not a failed run of the task.
	replyAt := startFailedAt.Add(time.Hour)
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "ok", Status: model.PhaseEnded, EndReason: new(model.ReasonAgentFailed), IsFailure: true, EndedAt: &replyAt, Message: new("why?"), TriggeredBy: model.TriggeredByUI}))

	summary, err := db.GetRunSummary(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(5), summary.Total)
	assert.Equal(t, int64(1), summary.Success)
	assert.Equal(t, int64(3), summary.Failed,
		"log_overflow and start_failed must count as failures alongside failed/crashed/timeout")
	require.NotNil(t, summary.LastFailure, "a start_failed run must set last_failure")
	assert.Equal(t, startFailedAt.UTC(), summary.LastFailure.UTC())
}

func TestRunActivityFoldsMinutesIntoHoursFromSince(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	// A half-hour since, like a viewer's local hour in UTC+5:30.
	since := time.Date(2026, 7, 18, 9, 30, 0, 0, time.UTC)
	add := func(at time.Duration, reason model.EndReason, failure bool) {
		require.NoError(t, db.CreateRun(ctx, &model.Run{
			ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseEnded,
			EndReason: new(reason), IsFailure: failure,
			CreatedAt: since.Add(at), TriggeredBy: model.TriggeredByCron,
		}))
	}
	add(-time.Minute, model.ReasonSuccess, false) // before the window
	add(0, model.ReasonSuccess, false)
	add(59*time.Minute, model.ReasonFailed, true)
	add(time.Hour, model.ReasonSkipped, false)
	add(2*time.Hour+15*time.Minute, model.ReasonSuccess, false)
	add(2*time.Hour+20*time.Minute, model.ReasonMissed, true) // never ran: other, not failed
	add(3*time.Hour, model.ReasonSuccess, false)              // after the window

	require.NoError(t, db.CreateRun(ctx, &model.Run{
		ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess),
		CreatedAt: since, Message: new("a chat reply"), TriggeredBy: model.TriggeredByUI,
	}))

	activity, err := db.GetRunActivity(ctx, since, 3)
	require.NoError(t, err)
	assert.Equal(t, since, activity.Since)
	assert.Equal(t, []model.RunActivityBucket{
		{Succeeded: 1, Failed: 1},
		{Other: 1},
		{Succeeded: 1, Other: 1},
	}, activity.Buckets)
}

func TestQueryRunsByTask(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhasePending, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))

	runs, err := db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{TaskName: "task1"}, Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 2)

	runs, err = db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{Status: string(model.ReasonSuccess), TaskName: "task1"}, Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 1)
	assert.Equal(t, model.PhaseEnded, runs[0].Status)
	assert.Equal(t, new(model.ReasonSuccess), runs[0].EndReason)
}

func TestQueryAllRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhasePending, TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "task2", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))

	runs, err := db.QueryRuns(ctx, RunQuery{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 2)

	runs, err = db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{TaskName: "task1"}, Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 1)
	assert.Equal(t, "task1", runs[0].TaskName)
}

func TestDeleteOldRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	now := time.Now()
	old := now.Add(-25 * time.Hour)

	// Run to be deleted by hours retention (24h)
	run1 := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), CreatedAt: old, TriggeredBy: model.TriggeredByAPI}
	require.NoError(t, db.CreateRun(ctx, &run1))

	// Run to be kept
	run2 := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), CreatedAt: now, TriggeredBy: model.TriggeredByAPI}
	require.NoError(t, db.CreateRun(ctx, &run2))

	task := &model.Task{
		Name:    "task1",
		KeepFor: 24 * time.Hour,
	}

	selected, err := db.SelectOldRunIDs(ctx, task)
	require.NoError(t, err)
	assert.Len(t, selected, 1)
	assert.Equal(t, run1.ID, selected[0])

	// SelectOldRunIDs is select-only: both rows must still be present.
	_, err = db.GetRun(ctx, run1.ID)
	assert.NoError(t, err)
	_, err = db.GetRun(ctx, run2.ID)
	assert.NoError(t, err)

	require.NoError(t, db.DeleteRunsByIDs(ctx, []string{selected[0]}))

	_, err = db.GetRun(ctx, run1.ID)
	assert.Error(t, err)
	_, err = db.GetRun(ctx, run2.ID)
	assert.NoError(t, err)
}

// TestDeleteOldRunsSkipsNonTerminal guards the retention invariant: a run that
// is still pending or running must never be purged, even when it is older than
// the retention cutoff. A service that runs longer than keep_for would otherwise
// have its row (and, in production, its live log files) deleted mid-run.
func TestDeleteOldRunsSkipsNonTerminal(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	old := time.Now().Add(-25 * time.Hour)

	ended := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), CreatedAt: old, TriggeredBy: model.TriggeredByCron}
	require.NoError(t, db.CreateRun(ctx, &ended))
	// A long-lived service instance: created before the cutoff but still live.
	running := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseRunning, CreatedAt: old, TriggeredBy: model.TriggeredByService}
	require.NoError(t, db.CreateRun(ctx, &running))
	pending := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhasePending, CreatedAt: old, TriggeredBy: model.TriggeredByCron}
	require.NoError(t, db.CreateRun(ctx, &pending))

	selected, err := db.SelectOldRunIDs(ctx, &model.Task{Name: "task1", KeepFor: 24 * time.Hour})
	require.NoError(t, err)

	require.Len(t, selected, 1)
	assert.Equal(t, ended.ID, selected[0])

	require.NoError(t, db.DeleteRunsByIDs(ctx, []string{selected[0]}))

	// The non-terminal runs must survive.
	_, err = db.GetRun(ctx, running.ID)
	assert.NoError(t, err)
	_, err = db.GetRun(ctx, pending.ID)
	assert.NoError(t, err)
}

func TestDeleteOldRunsByCount(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	for i := 0; i < 3; i++ {
		require.NoError(t, db.CreateRun(ctx, &model.Run{
			ID:          ulid.Make().String(),
			TaskName:    "task1",
			Status:      model.PhaseEnded,
			EndReason:   new(model.ReasonSuccess),
			CreatedAt:   time.Now().Add(time.Duration(i) * time.Second),
			TriggeredBy: model.TriggeredByAPI,
		}))
	}

	task := &model.Task{
		Name:     "task1",
		KeepRuns: new(2),
	}

	selected, err := db.SelectOldRunIDs(ctx, task)
	require.NoError(t, err)
	assert.Len(t, selected, 1) // Should select the oldest one (1 out of 3, keeping 2)

	// Select-only: nothing has been deleted yet.
	count, err := db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "task1"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(3), count)

	require.NoError(t, db.DeleteRunsByIDs(ctx, selected))

	count, err = db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "task1"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(2), count)
}

// A purge of a big soft-deleted backlog (or a first retention pass over many
// tasks) hands DeleteRunsByIDs more ids than SQLite accepts bind variables for.
// It must still delete the rows rather than fail on every pass.
func TestDeleteRunsByIDsBeyondSQLiteVariableLimit(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	var ids []string
	for range 3 {
		run := &model.Run{ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseEnded, TriggeredBy: model.TriggeredByAPI, CreatedAt: time.Now()}
		require.NoError(t, db.CreateRun(ctx, run))
		ids = append(ids, run.ID)
	}
	for i := range 40000 {
		ids = append(ids, fmt.Sprintf("absent-%d", i))
	}

	require.NoError(t, db.DeleteRunsByIDs(ctx, ids))

	count, err := db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "t"}, false)
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestMarkCrashedRuns(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	run1 := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseRunning, TriggeredBy: model.TriggeredByAPI}
	require.NoError(t, db.CreateRun(ctx, &run1))
	run1.WaitingSince = new(time.Now()) // for an answer to its agent's question
	require.NoError(t, db.UpdateRun(ctx, &run1))

	run2 := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhasePending, TriggeredBy: model.TriggeredByAPI}
	require.NoError(t, db.CreateRun(ctx, &run2))

	// Ended/success run (should not be touched)
	run3 := model.Run{ID: ulid.Make().String(), TaskName: "task1", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), EndedAt: &time.Time{}, TriggeredBy: model.TriggeredByAPI}
	require.NoError(t, db.CreateRun(ctx, &run3))

	affected, err := db.MarkCrashedRuns(ctx, time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(1), affected)

	r1, _ := db.GetRun(ctx, run1.ID)
	assert.Equal(t, model.PhaseEnded, r1.Status)
	assert.Equal(t, new(model.ReasonCrashed), r1.EndReason)
	assert.Equal(t, -2, r1.ExitCode())
	assert.Equal(t, "crashed", r1.DisplayStatus())

	r2, _ := db.GetRun(ctx, run2.ID)
	assert.Equal(t, model.PhasePending, r2.Status)

	r3, _ := db.GetRun(ctx, run3.ID)
	assert.Equal(t, model.PhaseEnded, r3.Status)
	assert.Equal(t, new(model.ReasonSuccess), r3.EndReason)
}

func TestSearchAndSort(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "alpha", Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "beta", Status: model.PhaseEnded, EndReason: new(model.ReasonFailed), TriggeredBy: model.TriggeredByAPI}))

	runs, err := db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{Search: "alp"}, Limit: 10})
	require.NoError(t, err)
	assert.Len(t, runs, 1)
	assert.Equal(t, "alpha", runs[0].TaskName)

	runs, err = db.QueryRuns(ctx, RunQuery{Limit: 10, SortField: SortColumnTaskName, SortDirection: SortAsc})
	require.NoError(t, err)
	assert.Len(t, runs, 2)
	assert.Equal(t, "alpha", runs[0].TaskName)
	assert.Equal(t, "beta", runs[1].TaskName)

	runs, err = db.QueryRuns(ctx, RunQuery{Limit: 10, SortField: SortColumnTaskName, SortDirection: SortDesc})
	require.NoError(t, err)
	assert.Len(t, runs, 2)
	assert.Equal(t, "beta", runs[0].TaskName)
}

// TestSearchMatchesLikeMetacharactersLiterally guards searching for a task
// name that contains `_` (allowed by the task name pattern) or `%`: the
// characters must match themselves, not be dropped from the query or act as
// wildcards.
func TestSearchMatchesLikeMetacharactersLiterally(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	for _, name := range []string{"db_backup", "dbxbackup", "dbbackup"} {
		require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: name, Status: model.PhaseEnded, EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI}))
	}

	runs, err := db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{Search: "db_backup"}, Limit: 10})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "db_backup", runs[0].TaskName)

	count, err := db.CountRunsFiltered(ctx, model.RunFilter{Search: "b_b"}, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
}

// TestQueryRunsAllSortVariants exercises every (column, direction) tuple
// the dispatcher routes to a dedicated sqlc query. The assertion is that
// each variant returns rows in the expected order — proving the dispatch
// table maps to the right SQL and that each generated query is reachable.
func TestQueryRunsAllSortVariants(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	base := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	mk := func(id string, name string, status model.RunPhase, exit int, startOffset, durSec int) *model.Run {
		s := base.Add(time.Duration(startOffset) * time.Minute)
		e := s.Add(time.Duration(durSec) * time.Second)
		return &model.Run{
			ID:          id,
			TaskName:    name,
			Status:      status,
			EndReason:   new(model.ReasonSuccess),
			Exit:        new(exit),
			StartedAt:   &s,
			EndedAt:     &e,
			TriggeredBy: model.TriggeredByAPI,
			CreatedAt:   base.Add(time.Duration(startOffset) * time.Minute),
		}
	}
	// IDs are ULIDs that also sort lexicographically by creation time. We use
	// fabricated 26-char strings that are valid ULIDs and ordered the same way
	// the rows should appear when sorted by created_at ASC.
	a := mk("01J000000000000000000000A1", "alpha", model.PhaseEnded, 0, 0, 10)
	b := mk("01J000000000000000000000B2", "bravo", model.PhaseRunning, 2, 5, 20)
	c := mk("01J000000000000000000000C3", "charlie", model.PhasePending, 1, 10, 5)
	for _, r := range []*model.Run{a, b, c} {
		require.NoError(t, db.CreateRun(ctx, r))
		require.NoError(t, db.UpdateRun(ctx, r))
	}

	names := func(rs []model.Run) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.TaskName
		}
		return out
	}

	cases := []struct {
		name string
		col  SortColumn
		dir  SortDirection
		want []string
	}{
		{"created_at asc", SortColumnCreatedAt, SortAsc, []string{"alpha", "bravo", "charlie"}},
		{"created_at desc", SortColumnCreatedAt, SortDesc, []string{"charlie", "bravo", "alpha"}},
		// The runs-list sort toggle sends a direction with no explicit column.
		// The default column must still honor that direction (regression: it
		// used to collapse to created_at DESC and silently ignore the toggle).
		{"default column + asc", SortColumnDefault, SortAsc, []string{"alpha", "bravo", "charlie"}},
		{"default column + desc", SortColumnDefault, SortDesc, []string{"charlie", "bravo", "alpha"}},
		{"start_at asc", SortColumnStartedAt, SortAsc, []string{"alpha", "bravo", "charlie"}},
		{"start_at desc", SortColumnStartedAt, SortDesc, []string{"charlie", "bravo", "alpha"}},
		{"task_name asc", SortColumnTaskName, SortAsc, []string{"alpha", "bravo", "charlie"}},
		{"task_name desc", SortColumnTaskName, SortDesc, []string{"charlie", "bravo", "alpha"}},
		{"status asc", SortColumnStatus, SortAsc, []string{"alpha", "charlie", "bravo"}},
		{"status desc", SortColumnStatus, SortDesc, []string{"bravo", "charlie", "alpha"}},
		{"exit_code asc", SortColumnExitCode, SortAsc, []string{"alpha", "charlie", "bravo"}},
		{"exit_code desc", SortColumnExitCode, SortDesc, []string{"bravo", "charlie", "alpha"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, err := db.QueryRuns(ctx, RunQuery{Limit: 10, SortField: tc.col, SortDirection: tc.dir})
			require.NoError(t, err)
			assert.Equal(t, tc.want, names(rs))
		})
	}

	// Duration sort relies on julianday() over the persisted started_at/ended_at
	// timestamps. a/b/c above were built with durations 10s/20s/5s respectively.
	durationCases := []struct {
		name string
		dir  SortDirection
		want []string
	}{
		{"duration asc", SortAsc, []string{"charlie", "alpha", "bravo"}},
		{"duration desc", SortDesc, []string{"bravo", "alpha", "charlie"}},
	}
	for _, tc := range durationCases {
		t.Run(tc.name, func(t *testing.T) {
			rs, err := db.QueryRuns(ctx, RunQuery{Limit: 10, SortField: SortColumnDuration, SortDirection: tc.dir})
			require.NoError(t, err)
			assert.Equal(t, tc.want, names(rs))
		})
	}
}

// TestQueryRunsDurationTiesNewestFirst pins the tie-break of the duration sort:
// runs of equal duration (e.g. skipped runs, all zero) rank newest first in
// both directions, so paging through them never repeats or drops a run.
func TestQueryRunsDurationTiesNewestFirst(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	base := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	ids := []string{"01J000000000000000000000A1", "01J000000000000000000000B2", "01J000000000000000000000C3"}
	for i, id := range ids {
		require.NoError(t, db.CreateRun(ctx, &model.Run{
			ID:          id,
			TaskName:    "same",
			Status:      model.PhaseEnded,
			EndReason:   new(model.ReasonSkipped),
			TriggeredBy: model.TriggeredByCron,
			CreatedAt:   base.Add(time.Duration(i) * time.Minute),
		}))
	}

	for _, dir := range []SortDirection{SortAsc, SortDesc} {
		var got []string
		for offset := range ids {
			rs, err := db.QueryRuns(ctx, RunQuery{Limit: 1, Offset: offset, SortField: SortColumnDuration, SortDirection: dir})
			require.NoError(t, err)
			require.Len(t, rs, 1)
			got = append(got, rs[0].ID)
		}
		assert.Equal(t, []string{ids[2], ids[1], ids[0]}, got, "direction %s", dir)
	}
}

// TestQueryRunsFiltersAndPagination exercises the WHERE / LIMIT / OFFSET
// branches of the runs list query that the all-variants test glosses
// over: status filter, task name filter, search filter, paging.
func TestQueryRunsFiltersAndPagination(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	now := time.Now()
	mk := func(id, name string, status model.RunPhase, reason *model.EndReason) *model.Run {
		return &model.Run{
			ID: id, TaskName: name, Status: status,
			EndReason:   reason,
			StartedAt:   &now,
			EndedAt:     &now,
			TriggeredBy: model.TriggeredByAPI,
			CreatedAt:   now,
		}
	}
	for _, r := range []*model.Run{
		mk(ulid.Make().String(), "ingest-alpha", model.PhaseEnded, new(model.ReasonSuccess)),
		mk(ulid.Make().String(), "ingest-beta", model.PhaseEnded, new(model.ReasonSuccess)),
		mk(ulid.Make().String(), "build-gamma", model.PhaseRunning, nil),
	} {
		require.NoError(t, db.CreateRun(ctx, r))
		require.NoError(t, db.UpdateRun(ctx, r))
	}

	// Status filter (ended).
	rs, err := db.QueryRuns(ctx, RunQuery{
		Filter:        model.RunFilter{Status: "succeeded"},
		Limit:         10,
		SortField:     SortColumnTaskName,
		SortDirection: SortAsc,
	})
	require.NoError(t, err)
	assert.Len(t, rs, 2)

	// Task-name filter.
	rs, err = db.QueryRuns(ctx, RunQuery{
		Filter:        model.RunFilter{TaskName: "build-gamma"},
		Limit:         10,
		SortField:     SortColumnTaskName,
		SortDirection: SortAsc,
	})
	require.NoError(t, err)
	assert.Len(t, rs, 1)

	// Search.
	rs, err = db.QueryRuns(ctx, RunQuery{
		Filter:        model.RunFilter{Search: "ingest"},
		Limit:         10,
		SortField:     SortColumnTaskName,
		SortDirection: SortAsc,
	})
	require.NoError(t, err)
	assert.Len(t, rs, 2)

	// Pagination: limit + offset against task_name ASC ordering.
	rs, err = db.QueryRuns(ctx, RunQuery{
		Limit:         2,
		Offset:        1,
		SortField:     SortColumnTaskName,
		SortDirection: SortAsc,
	})
	require.NoError(t, err)
	assert.Len(t, rs, 2)
	assert.Equal(t, "ingest-alpha", rs[0].TaskName)

	// Defensive: feeding the dispatcher an unparsed (and therefore unknown)
	// sort column must surface as an error, not a silent default.
	_, err = db.QueryRuns(ctx, RunQuery{
		Limit:         10,
		SortField:     SortColumn("garbage"),
		SortDirection: SortAsc,
	})
	require.Error(t, err)
}

// TestQueryRunsNewGates exercises the time-range, triggered-by, exit-code, and
// retries-only gates added for the Web UI filter popover — every dimension that
// flows through buildRunFilterArgs into both QueryRuns and CountRunsFiltered.
func TestQueryRunsNewGates(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	base := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
	mk := func(name string, trig model.TriggeredBy, exit, retry, minOffset int) *model.Run {
		created := base.Add(time.Duration(minOffset) * time.Minute)
		return &model.Run{
			ID:           ulid.Make().String(),
			TaskName:     name,
			Status:       model.PhaseEnded,
			EndReason:    new(model.ReasonSuccess),
			Exit:         new(exit),
			TriggeredBy:  trig,
			RetryAttempt: retry,
			CreatedAt:    created,
		}
	}
	runs := []*model.Run{
		mk("cron-zero", model.TriggeredByCron, 0, 0, 0),        // t+0
		mk("api-137", model.TriggeredByAPI, 137, 0, 10),        // t+10
		mk("api-retry", model.TriggeredByAPI, 1, 2, 20),        // t+20, retried
		mk("station-neg", model.TriggeredByStation, -2, 0, 30), // t+30
	}
	for _, r := range runs {
		require.NoError(t, db.CreateRun(ctx, r))
		require.NoError(t, db.UpdateRun(ctx, r))
	}

	count := func(f model.RunFilter) int64 {
		t.Helper()
		// QueryRuns and CountRunsFiltered share buildRunFilterArgs, so they must
		// always agree on which rows the filter selects.
		n, err := db.CountRunsFiltered(ctx, f, false)
		require.NoError(t, err)
		rs, err := db.QueryRuns(ctx, RunQuery{Filter: f, Limit: 50})
		require.NoError(t, err)
		assert.Equal(t, int(n), len(rs), "count and query must agree")
		return n
	}

	mid := base.Add(15 * time.Minute)   // between t+10 and t+20
	upper := base.Add(25 * time.Minute) // between t+20 and t+30

	assert.Equal(t, int64(2), count(model.RunFilter{CreatedAfter: &mid}), "t+20 and t+30")
	assert.Equal(t, int64(2), count(model.RunFilter{CreatedBefore: &mid}), "t+0 and t+10")
	assert.Equal(t, int64(1), count(model.RunFilter{CreatedAfter: &mid, CreatedBefore: &upper}), "t+20 only")

	assert.Equal(t, int64(2), count(model.RunFilter{TriggeredBy: string(model.TriggeredByAPI)}))
	assert.Equal(t, int64(1), count(model.RunFilter{TriggeredBy: string(model.TriggeredByStation)}))

	// Exit codes present: 0 (cron-zero), 137 (api-137), 1 (api-retry), -2 (station-neg).
	// Exact code = an inclusive [n, n] range.
	assert.Equal(t, int64(1), count(model.RunFilter{ExitCodeMin: new(137), ExitCodeMax: new(137)}))
	assert.Equal(t, int64(1), count(model.RunFilter{ExitCodeMin: new(-2), ExitCodeMax: new(-2)}), "negative exit codes round-trip")
	assert.Equal(t, int64(1), count(model.RunFilter{ExitCodeMin: new(0), ExitCodeMax: new(0)}), "exact 0 is distinct from a range")
	assert.Equal(t, int64(2), count(model.RunFilter{ExitCodeMin: new(1)}), ">=1 keeps 137 and 1")
	assert.Equal(t, int64(2), count(model.RunFilter{ExitCodeMin: new(1), ExitCodeMax: new(200)}), "1..200 keeps 137 and 1")
	assert.Equal(t, int64(3), count(model.RunFilter{ExitCodeMax: new(1)}), "<=1 keeps 0, 1, -2")

	assert.Equal(t, int64(1), count(model.RunFilter{RetriesOnly: true}), "only api-retry")

	// Composite AND across dimensions: an API-triggered, retried run.
	assert.Equal(t, int64(1), count(model.RunFilter{
		TriggeredBy: string(model.TriggeredByAPI),
		RetriesOnly: true,
	}))
	// A composite that no single row satisfies.
	assert.Equal(t, int64(0), count(model.RunFilter{
		TriggeredBy: string(model.TriggeredByStation),
		RetriesOnly: true,
	}))
}

// TestListRuns_CreatedAfterFilterAcrossTimezoneOffsets exercises the
// created_at range gate (shared by QueryRuns/CountRunsFiltered via
// buildRunFilterArgs) with a non-UTC offset on the stored row, which is how a
// real daemon persists CreatedAt (converters.go never normalizes to UTC
// before insert, and nullableTime in run_selector.go never normalizes the
// filter bound either). SQLite's created_at >= ? is a plain TEXT comparison
// (see runs.sql: no julianday()/strftime() wrapping, unlike the duration
// sort), so two timestamps naming the same or a later absolute instant can
// still compare as "less than" if one carries a numerically smaller offset
// digit sequence.
func TestListRuns_CreatedAfterFilterAcrossTimezoneOffsets(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	est := time.FixedZone("EST", -4*60*60)
	// Wall clock 2026-09-18 20:00:00-04:00 == 2026-09-19T00:00:00Z.
	createdAt := time.Date(2026, 9, 18, 20, 0, 0, 0, est)

	run := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "tz-task",
		Status:      model.PhaseEnded,
		EndReason:   new(model.ReasonSuccess),
		TriggeredBy: model.TriggeredByAPI,
		CreatedAt:   createdAt,
	}
	require.NoError(t, db.CreateRun(ctx, run))

	// 30 minutes before the run's absolute instant, expressed in UTC.
	createdAfter := time.Date(2026, 9, 18, 23, 30, 0, 0, time.UTC)
	require.True(t, createdAt.After(createdAfter), "test setup: run must be chronologically after the bound")

	filter := model.RunFilter{CreatedAfter: &createdAfter}

	count, err := db.CountRunsFiltered(ctx, filter, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count, "run's absolute instant is after createdAfter, so it must be counted")

	runs, err := db.QueryRuns(ctx, RunQuery{Filter: filter, Limit: 10})
	require.NoError(t, err)
	require.Len(t, runs, 1, "run's absolute instant is after createdAfter, so it must be returned")
	assert.Equal(t, run.ID, runs[0].ID)
}

func TestGetRunByExecutionID(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	extID := "ext-exec-abc123"
	run := &model.Run{
		ID:          ulid.Make().String(),
		TaskName:    "task1",
		Status:      model.PhasePending,
		TriggeredBy: model.TriggeredByAPI,
		ExecutionID: &extID,
	}
	require.NoError(t, db.CreateRun(ctx, run))

	fetched, err := db.GetRunByExecutionID(ctx, extID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.Equal(t, run.ID, fetched.ID)
	assert.Equal(t, run.TaskName, fetched.TaskName)
	require.NotNil(t, fetched.ExecutionID)
	assert.Equal(t, extID, *fetched.ExecutionID)

	// Non-existent external execution ID returns ErrNotFound.
	_, err = db.GetRunByExecutionID(ctx, "does-not-exist")
	assert.ErrorIs(t, err, ErrNotFound)
}

// TestForgetTaskRegistrationsExcept checks that registrations of tasks not in
// keep are deleted, runs are kept, and an empty keep forgets every task rather
// than none (sqlc renders an empty slice as NOT IN (NULL)).
func TestForgetTaskRegistrationsExcept(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	at := time.Date(2026, 4, 7, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"kept", "gone"} {
		_, err := db.EnsureTaskRegistered(ctx, name, at, false)
		require.NoError(t, err)
	}
	require.NoError(t, db.CreateRun(ctx, &model.Run{
		ID: ulid.Make().String(), TaskName: "gone", Status: model.PhaseEnded,
		TriggeredBy: model.TriggeredByCron, CreatedAt: at,
	}))

	require.NoError(t, db.ForgetTaskRegistrationsExcept(ctx, []string{"kept"}))
	reg, err := db.GetTaskRegistration(ctx, "gone")
	require.NoError(t, err)
	assert.Nil(t, reg)
	reg, err = db.GetTaskRegistration(ctx, "kept")
	require.NoError(t, err)
	assert.NotNil(t, reg)
	runs, err := db.CountRunsFiltered(ctx, model.RunFilter{}, false)
	require.NoError(t, err)
	assert.EqualValues(t, 1, runs, "runs are kept")

	require.NoError(t, db.ForgetTaskRegistrationsExcept(ctx, nil))
	reg, err = db.GetTaskRegistration(ctx, "kept")
	require.NoError(t, err)
	assert.Nil(t, reg)
}

func TestEnsureTaskRegistered(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	firstSeen := time.Now().Truncate(time.Second)

	// First call inserts the record.
	inserted, err := db.EnsureTaskRegistered(ctx, "my-task", firstSeen, false)
	require.NoError(t, err)
	assert.True(t, inserted)

	// Second call with a different time is idempotent (INSERT OR IGNORE), and
	// paused does not touch the existing row.
	inserted, err = db.EnsureTaskRegistered(ctx, "my-task", firstSeen.Add(time.Hour), true)
	require.NoError(t, err)
	assert.False(t, inserted)

	reg, err := db.GetTaskRegistration(ctx, "my-task")
	require.NoError(t, err)
	require.NotNil(t, reg)
	assert.Equal(t, "my-task", reg.TaskName)
	// The stored value is the original firstSeen, not the later time.
	assert.WithinDuration(t, firstSeen, reg.FirstSeenAt, time.Second)
	assert.Nil(t, reg.PausedAt)

	// A new row registered paused starts paused at its first-seen time.
	inserted, err = db.EnsureTaskRegistered(ctx, "held-back", firstSeen, true)
	require.NoError(t, err)
	assert.True(t, inserted)
	reg, err = db.GetTaskRegistration(ctx, "held-back")
	require.NoError(t, err)
	require.NotNil(t, reg.PausedAt)
	assert.True(t, reg.PausedAt.Equal(firstSeen))
}

func TestAdvanceTaskRegistrationAnchor(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	firstSeen := time.Date(2026, 7, 30, 10, 0, 0, 0, time.UTC)
	_, err := db.EnsureTaskRegistered(ctx, "backup", firstSeen, true)
	require.NoError(t, err)

	// A task that was schedulable all along keeps its anchor.
	later := firstSeen.Add(4 * time.Hour)
	require.NoError(t, db.AdvanceTaskRegistrationAnchor(ctx, "backup", later))
	reg, err := db.GetTaskRegistration(ctx, "backup")
	require.NoError(t, err)
	assert.True(t, reg.FirstSeenAt.Equal(firstSeen))

	require.NoError(t, db.MarkTaskUnscheduled(ctx, "backup"))
	require.NoError(t, db.AdvanceTaskRegistrationAnchor(ctx, "backup", later))
	reg, err = db.GetTaskRegistration(ctx, "backup")
	require.NoError(t, err)
	require.NotNil(t, reg)
	assert.True(t, reg.FirstSeenAt.Equal(later), "anchor moves forward to the new time")
	require.NotNil(t, reg.PausedAt, "pause state is preserved")
	assert.True(t, reg.PausedAt.Equal(firstSeen))

	// Advancing cleared the mark, so the next boot leaves the anchor alone.
	require.NoError(t, db.AdvanceTaskRegistrationAnchor(ctx, "backup", later.Add(time.Hour)))
	reg, err = db.GetTaskRegistration(ctx, "backup")
	require.NoError(t, err)
	assert.True(t, reg.FirstSeenAt.Equal(later))

	// Unknown task is a no-op.
	require.NoError(t, db.MarkTaskUnscheduled(ctx, "missing"))
	require.NoError(t, db.AdvanceTaskRegistrationAnchor(ctx, "missing", later))
}

func TestGetTaskRegistration(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	// Non-existent task returns nil, nil.
	reg, err := db.GetTaskRegistration(ctx, "not-registered")
	require.NoError(t, err)
	assert.Nil(t, reg)

	// After registering, returns a populated record.
	firstSeen := time.Now().Truncate(time.Second)
	_, err = db.EnsureTaskRegistered(ctx, "reg-task", firstSeen, false)
	require.NoError(t, err)

	reg, err = db.GetTaskRegistration(ctx, "reg-task")
	require.NoError(t, err)
	require.NotNil(t, reg)
	assert.Equal(t, "reg-task", reg.TaskName)
	assert.WithinDuration(t, firstSeen, reg.FirstSeenAt, time.Second)
}

func TestTaskSchedulePause(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	at := time.Date(2026, 9, 29, 14, 0, 0, 0, time.UTC)

	// Pausing a task with no registration row upserts one.
	require.NoError(t, db.PauseTaskSchedule(ctx, "fresh", at))
	reg, err := db.GetTaskRegistration(ctx, "fresh")
	require.NoError(t, err)
	require.NotNil(t, reg)
	require.NotNil(t, reg.PausedAt)
	assert.True(t, reg.PausedAt.Equal(at))
	assert.Nil(t, reg.ResumedAt)

	// Re-pausing keeps the first pause time; first_seen_at is untouched.
	_, err = db.EnsureTaskRegistered(ctx, "known", at.Add(-time.Hour), false)
	require.NoError(t, err)
	require.NoError(t, db.PauseTaskSchedule(ctx, "known", at))
	require.NoError(t, db.PauseTaskSchedule(ctx, "known", at.Add(time.Hour)))
	reg, err = db.GetTaskRegistration(ctx, "known")
	require.NoError(t, err)
	assert.True(t, reg.PausedAt.Equal(at))
	assert.True(t, reg.FirstSeenAt.Equal(at.Add(-time.Hour)))

	paused, err := db.ListPausedTaskSchedules(ctx)
	require.NoError(t, err)
	assert.Len(t, paused, 2)
	assert.True(t, paused["known"].Equal(at))

	// Resume clears the pause and stamps resumed_at; resuming again is a no-op
	// that keeps the first resume time.
	resumed := at.Add(2 * time.Hour)
	require.NoError(t, db.ResumeTaskSchedule(ctx, "known", resumed))
	require.NoError(t, db.ResumeTaskSchedule(ctx, "known", resumed.Add(time.Hour)))
	reg, err = db.GetTaskRegistration(ctx, "known")
	require.NoError(t, err)
	assert.Nil(t, reg.PausedAt)
	require.NotNil(t, reg.ResumedAt)
	assert.True(t, reg.ResumedAt.Equal(resumed))

	paused, err = db.ListPausedTaskSchedules(ctx)
	require.NoError(t, err)
	assert.Len(t, paused, 1)
	assert.Contains(t, paused, "fresh")
}

func TestUpsertPendingLogUpload(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	rec := model.PendingLogUpload{ExecutionID: "exec-upsert-1", InsertedAt: 1234567890}

	require.NoError(t, db.UpsertPendingLogUpload(ctx, rec))

	// Upsert again with a new time: must not error and must update.
	rec.InsertedAt = 1234567999
	require.NoError(t, db.UpsertPendingLogUpload(ctx, rec))

	uploads, err := db.ListPendingLogUploads(ctx)
	require.NoError(t, err)
	require.Len(t, uploads, 1)
	assert.Equal(t, int64(1234567999), uploads[0].InsertedAt)
}

func TestDeletePendingLogUpload(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	rec := model.PendingLogUpload{ExecutionID: "exec-delete-1", InsertedAt: 111}
	require.NoError(t, db.UpsertPendingLogUpload(ctx, rec))

	require.NoError(t, db.DeletePendingLogUpload(ctx, "exec-delete-1"))

	uploads, err := db.ListPendingLogUploads(ctx)
	require.NoError(t, err)
	assert.Empty(t, uploads)

	// Deleting a non-existent record is not an error.
	require.NoError(t, db.DeletePendingLogUpload(ctx, "does-not-exist"))
}

func TestListPendingLogUploads(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	// Empty table returns nil/empty slice.
	uploads, err := db.ListPendingLogUploads(ctx)
	require.NoError(t, err)
	assert.Empty(t, uploads)

	for i := range 3 {
		rec := model.PendingLogUpload{
			ExecutionID: ulid.Make().String(),
			InsertedAt:  int64(i),
		}
		require.NoError(t, db.UpsertPendingLogUpload(ctx, rec))
	}

	uploads, err = db.ListPendingLogUploads(ctx)
	require.NoError(t, err)
	assert.Len(t, uploads, 3)
}

func TestGetPendingRuns_EmptyDatabase(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	runs, err := db.GetPendingRuns(ctx)
	require.NoError(t, err)
	assert.Empty(t, runs)
}

func TestGetPendingRuns_ReturnsOnlyPendingOrderedByCreatedAt(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	now := time.Now()
	for i, p := range []struct {
		status  model.RunPhase
		created time.Time
	}{
		{model.PhasePending, now.Add(-3 * time.Minute)},
		{model.PhaseRunning, now.Add(-2 * time.Minute)}, // excluded
		{model.PhasePending, now.Add(-time.Minute)},
		{model.PhaseEnded, now}, // excluded
	} {
		require.NoError(t, db.CreateRun(ctx, &model.Run{
			ID:          ulid.Make().String(),
			TaskName:    "t",
			Status:      p.status,
			TriggeredBy: model.TriggeredByAPI,
			CreatedAt:   p.created,
		}), "create run %d", i)
	}

	runs, err := db.GetPendingRuns(ctx)
	require.NoError(t, err)
	assert.Len(t, runs, 2)
	assert.True(t, runs[0].CreatedAt.Before(runs[1].CreatedAt), "expected ascending order")
}

func TestGetConfigValue_MissingKeyReturnsFalse(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	val, ok, err := db.GetConfigValue(ctx, "nonexistent")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "", val)
}

func TestSetConfigValue_RoundTrips(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.SetConfigValue(ctx, "fingerprint", "abc-123"))
	val, ok, err := db.GetConfigValue(ctx, "fingerprint")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "abc-123", val)
}

func TestSetConfigValue_UpsertsOnConflict(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	require.NoError(t, db.SetConfigValue(ctx, "k", "first"))
	require.NoError(t, db.SetConfigValue(ctx, "k", "second"))

	val, ok, err := db.GetConfigValue(ctx, "k")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "second", val)
}

// TestSQLiteDatabase_ErrorPathsAfterClose closes the underlying SQLite
// connection and walks every read/write method to exercise the `if err != nil`
// branches that the happy-path tests skip. Every method should surface an
// error rather than panic or return zero values silently.
func TestSQLiteDatabase_ErrorPathsAfterClose(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	require.NoError(t, db.Close())

	run := newRun("t", model.PhaseRunning)

	assert.Error(t, db.CreateRun(ctx, run))
	assert.Error(t, db.UpdateRun(ctx, run))

	_, err := db.GetRun(ctx, "any-id")
	assert.Error(t, err)

	_, err = db.GetRunByExecutionID(ctx, "any-ext")
	assert.Error(t, err)

	_, err = db.GetRunSummary(ctx)
	assert.Error(t, err)

	_, err = db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "t"}, false)
	assert.Error(t, err)

	_, err = db.QueryRuns(ctx, RunQuery{
		Filter:        model.RunFilter{TaskName: "t"},
		Limit:         10,
		SortField:     SortColumnCreatedAt,
		SortDirection: SortDesc,
	})
	assert.Error(t, err)

	_, err = db.SelectOldRunIDs(ctx, &model.Task{Name: "t", KeepFor: 24 * time.Hour})
	assert.Error(t, err)

	_, err = db.SelectOldRunIDs(ctx, &model.Task{Name: "t", KeepRuns: new(5)})
	assert.Error(t, err)

	assert.Error(t, db.DeleteRunsByIDs(ctx, []string{"x"}))

	_, err = db.MarkCrashedRuns(ctx, time.Now())
	assert.Error(t, err)

	_, err = db.GetPendingRuns(ctx)
	assert.Error(t, err)

	assert.Error(t, db.ForgetTaskRegistrationsExcept(ctx, []string{"t"}))

	_, err = db.EnsureTaskRegistered(ctx, "t", time.Now(), false)
	assert.Error(t, err)

	_, err = db.GetTaskRegistration(ctx, "t")
	assert.Error(t, err)

	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{"x"}}, time.Now())
	assert.Error(t, err)

	_, err = db.SoftDeleteRuns(ctx, model.RunSelector{MatchAll: true}, time.Now())
	assert.Error(t, err)

	_, err = db.RestoreRuns(ctx, model.RunSelector{IDs: []string{"x"}})
	assert.Error(t, err)

	_, err = db.RestoreRuns(ctx, model.RunSelector{MatchAll: true})
	assert.Error(t, err)

	_, err = db.ResolveSelectorIDs(ctx, model.RunSelector{IDs: []string{"x"}}, "")
	assert.Error(t, err)

	_, err = db.ResolveSelectorIDs(ctx, model.RunSelector{MatchAll: true}, "")
	assert.Error(t, err)

	_, err = db.ClaimExpiredSoftDeletes(ctx, time.Hour)
	assert.Error(t, err)

	_, _, err = db.GetConfigValue(ctx, "k")
	assert.Error(t, err)

	assert.Error(t, db.SetConfigValue(ctx, "k", "v"))

	assert.Error(t, db.UpsertPendingLogUpload(ctx, model.PendingLogUpload{
		ExecutionID: "ext",
		InsertedAt:  time.Now().Unix(),
	}))
	assert.Error(t, db.DeletePendingLogUpload(ctx, "ext"))

	_, err = db.ListPendingLogUploads(ctx)
	assert.Error(t, err)
}

// TestNew_InvalidDBPathFails covers the `failed to migrate` branch by pointing
// at an unwritable path so the WAL pragma or schema migration fails.
func TestNew_InvalidDBPathFails(t *testing.T) {
	// SQLite gracefully creates files, but a path inside a non-existent dir
	// fails at Open or PRAGMA time.
	_, err := New("/proc/runwisp-nonexistent-dir/foo.db")
	require.Error(t, err)
}

// TestSelectOldRunsByAgeOrdersOldestFirst pins that age-based retention selects
// the OLDEST eligible runs first when the backlog exceeds the batch limit.
// Without an ORDER BY the LIMIT slice is arbitrary (insertion order), so the
// newest row could survive while older ones are skipped — undermining
// oldest-first eviction under storage pressure.
func TestSelectOldRunsByAgeOrdersOldestFirst(t *testing.T) {
	ctx := t.Context()
	db, err := New(":memory:")
	require.NoError(t, err)
	defer db.Close()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Inserted in non-sorted order so insertion order != age order.
	const newest, oldest, middle = "newest", "oldest", "middle"
	for _, run := range []struct {
		id string
		at time.Time
	}{{newest, base.Add(2 * time.Hour)}, {oldest, base}, {middle, base.Add(time.Hour)}} {
		require.NoError(t, db.CreateRun(ctx, &model.Run{
			ID:          run.id,
			TaskName:    "t",
			Status:      model.PhaseEnded,
			EndReason:   new(model.ReasonSuccess),
			TriggeredBy: model.TriggeredByAPI,
			CreatedAt:   run.at,
		}))
	}

	// Take only 2 of the 3 eligible rows; the newest must be the one left behind.
	rows, err := db.q.SelectOldRunsByAge(ctx, sqlcdb.SelectOldRunsByAgeParams{
		TaskName:  "t",
		CreatedAt: base.Add(24 * time.Hour), // cutoff after all three
		Limit:     2,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{oldest, middle}, rows, "oldest runs must come first and the newest must stay")
}

// TestCreateRun_RejectsDuplicateLiveExecutionID pins the partial UNIQUE index
// on execution_id: two live runs must never share one execution_id (the key
// every station lookup resolves by), but the id may be reused once the prior run
// is soft-deleted, since the index — like every execution_id query — is scoped
// to deleted_at IS NULL.
func TestCreateRun_RejectsDuplicateLiveExecutionID(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)

	eid := "01EXEC0000000000000000000"
	mk := func() *model.Run {
		return &model.Run{
			ID:          ulid.Make().String(),
			TaskName:    "t",
			Status:      model.PhaseEnded,
			EndReason:   new(model.ReasonSuccess),
			TriggeredBy: model.TriggeredByAPI,
			CreatedAt:   time.Now(),
			ExecutionID: &eid,
		}
	}

	first := mk()
	require.NoError(t, db.CreateRun(ctx, first))

	// A second live row with the same execution_id must be rejected.
	require.Error(t, db.CreateRun(ctx, mk()),
		"duplicate live execution_id must violate the UNIQUE index")

	// A run with NULL execution_id is unaffected by the partial index.
	require.NoError(t, db.CreateRun(ctx, &model.Run{
		ID: ulid.Make().String(), TaskName: "t", Status: model.PhaseEnded,
		EndReason: new(model.ReasonSuccess), TriggeredBy: model.TriggeredByAPI,
		CreatedAt: time.Now(),
	}))

	// Once the first is soft-deleted, the execution_id is free to reuse.
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: []string{first.ID}}, time.Now())
	require.NoError(t, err)
	require.NoError(t, db.CreateRun(ctx, mk()),
		"execution_id must be reusable after the prior run is soft-deleted")
}

func TestStationOutbox_SeqSurvivesAckAndReopen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runwisp.db")
	db, err := New(path)
	require.NoError(t, err)

	seqA, err := db.AppendOutboxUpdate(ctx, "e1", false, []byte(`{"a":1}`))
	require.NoError(t, err)
	seqB, err := db.AppendOutboxUpdate(ctx, "e1", true, []byte(`{"a":2}`))
	require.NoError(t, err)
	seqC, err := db.AppendOutboxUpdate(ctx, "e2", false, []byte(`{"a":3}`))
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2, 3}, []int64{seqA, seqB, seqC})

	execs, err := db.ListOutboxExecutions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []OutboxExecution{{ExecutionID: "e1", Finished: true}, {ExecutionID: "e2"}}, execs)

	after1, err := db.ListOutboxUpdates(ctx, 1, 10)
	require.NoError(t, err)
	require.Len(t, after1, 2)
	assert.Equal(t, int64(2), after1[0].Seq)
	assert.Equal(t, `{"a":2}`, string(after1[0].Payload))

	require.NoError(t, db.AckOutboxUpdates(ctx, 1))
	first, err := db.FirstOutboxSeq(ctx, "e1")
	require.NoError(t, err)
	assert.Equal(t, int64(2), first, "the lowest seq still stored")
	first, err = db.FirstOutboxSeq(ctx, "nope")
	require.NoError(t, err)
	assert.Zero(t, first)

	// The station acks everything; the seq counter must not fall back.
	require.NoError(t, db.AckOutboxUpdates(ctx, 3))
	rest, err := db.ListOutboxUpdates(ctx, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, rest)
	require.NoError(t, db.Close())

	db, err = New(path)
	require.NoError(t, err)
	defer db.Close()
	s4, err := db.AppendOutboxUpdate(ctx, "e3", false, []byte(`{}`))
	require.NoError(t, err)
	assert.Equal(t, int64(4), s4, "seq keeps growing across ack and restart")
}

// Executions come oldest first, by their first stored update, whatever
// their ids.
func TestStationOutbox_ExecutionsOldestFirst(t *testing.T) {
	ctx := t.Context()
	db, err := New(filepath.Join(t.TempDir(), "runwisp.db"))
	require.NoError(t, err)
	defer db.Close()
	for _, id := range []string{"zz", "aa", "zz"} {
		_, err = db.AppendOutboxUpdate(ctx, id, false, []byte(`{}`))
		require.NoError(t, err)
	}
	execs, err := db.ListOutboxExecutions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []OutboxExecution{{ExecutionID: "zz"}, {ExecutionID: "aa"}}, execs)
}

// A station install reset stores the new id and forgets what the old install
// owed: its unacked updates, pending uploads and execution ids, so an old
// executionId can be dispatched again.
func TestResetStationInstall(t *testing.T) {
	ctx := t.Context()
	db, err := New(filepath.Join(t.TempDir(), "runwisp.db"))
	require.NoError(t, err)
	defer db.Close()
	exec := "ex-1"
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "t", Status: model.PhasePending, ExecutionID: &exec}))
	_, err = db.AppendOutboxUpdate(ctx, exec, true, []byte(`{}`))
	require.NoError(t, err)
	require.NoError(t, db.UpsertPendingLogUpload(ctx, model.PendingLogUpload{ExecutionID: exec, InsertedAt: 1}))

	require.NoError(t, db.ResetStationInstall(ctx, "install", "new-id"))
	id, _, err := db.GetConfigValue(ctx, "install")
	require.NoError(t, err)
	assert.Equal(t, "new-id", id)
	rows, err := db.ListOutboxUpdates(ctx, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
	pending, err := db.ListPendingLogUploads(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
	_, err = db.GetRunByExecutionID(ctx, exec)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, db.CreateRun(ctx, &model.Run{ID: ulid.Make().String(), TaskName: "t", Status: model.PhasePending, ExecutionID: &exec}))
}

// Ending a crashed run at boot added the whole downtime to its duration.
func TestMarkCrashedRuns_EndsThemWhenTheDaemonDied(t *testing.T) {
	db := setupTestDB(t)
	died := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for id, started := range map[string]time.Time{"before": died.Add(-time.Hour), "after": died.Add(time.Second)} {
		require.NoError(t, db.CreateRun(t.Context(), &model.Run{ID: id, TaskName: "t", Status: model.PhaseRunning, StartedAt: &started}))
	}
	_, err := db.MarkCrashedRuns(t.Context(), died)
	require.NoError(t, err)

	before, err := db.GetRun(t.Context(), "before")
	require.NoError(t, err)
	assert.True(t, died.Equal(*before.EndedAt), before.EndedAt)
	after, err := db.GetRun(t.Context(), "after")
	require.NoError(t, err)
	assert.True(t, after.StartedAt.Equal(*after.EndedAt), "a run never ends before it started")
}

func TestLastWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runwisp.db")
	db, err := New(path)
	require.NoError(t, err)
	assert.Zero(t, db.LastWrite(), "a new database has no history")
	require.NoError(t, db.Close())

	wrote := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(path, wrote, wrote))
	db, err = New(path)
	require.NoError(t, err)
	defer db.Close()
	assert.True(t, wrote.Equal(db.LastWrite()), db.LastWrite())
}

func TestGetRunsAwaitingRetry(t *testing.T) {
	db := setupTestDB(t)
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	add := func(id string, retryAt *time.Time, retryOf *string) {
		run := &model.Run{ID: id, TaskName: "t", Status: model.PhaseEnded, EndReason: new(model.ReasonFailed), RetryOfRunID: retryOf}
		require.NoError(t, db.CreateRun(t.Context(), run))
		run.RetryAt = retryAt
		require.NoError(t, db.UpdateRun(t.Context(), run))
	}
	add("owed", &at, nil)
	add("settled", nil, nil)
	add("retried", &at, nil) // the daemon died before it cleared retry_at
	add("retry", nil, new("retried"))

	runs, err := db.GetRunsAwaitingRetry(t.Context())
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "owed", runs[0].ID)
	assert.True(t, at.Equal(*runs[0].RetryAt))
}
