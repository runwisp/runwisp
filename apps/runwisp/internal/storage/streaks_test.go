// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var streakBase = time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)

// streakRun is one ended run of a test history: a real run (success), or a
// skip when skip is set; streak is the streak id the daemon would stamp.
type streakRun struct {
	skip, failure bool
	streak        string
}

// addRuns stores runs of task one minute apart, oldest first, and returns
// their IDs. A streak of "self" means the run's own ID.
func addRuns(t *testing.T, db RunRepository, task string, runs ...streakRun) []string {
	t.Helper()
	ids := make([]string, len(runs))
	for i, r := range runs {
		run := &model.Run{
			ID:          ulid.Make().String(),
			TaskName:    task,
			Status:      model.PhaseEnded,
			EndReason:   model.EndReasonPtr(model.ReasonSuccess),
			IsFailure:   r.failure,
			TriggeredBy: model.TriggeredByCron,
			CreatedAt:   streakBase.Add(time.Duration(i)*time.Minute + 123*time.Millisecond),
		}
		if r.skip {
			run.EndReason = model.EndReasonPtr(model.ReasonSkipped)
		}
		switch r.streak {
		case "":
		case "self":
			run.StreakID = &run.ID
		default:
			run.StreakID = new(ids[indexOf(t, r.streak)])
		}
		require.NoError(t, db.CreateRun(t.Context(), run))
		ids[i] = run.ID
	}
	return ids
}

// indexOf parses a streak reference "#n": the n-th run of the same call.
func indexOf(t *testing.T, ref string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
	require.NoError(t, err)
	return n
}

func selectedIDs(t *testing.T, db RunRepository, task *model.Task) map[string]bool {
	t.Helper()
	runs, err := db.SelectOldRuns(t.Context(), task)
	require.NoError(t, err)
	out := map[string]bool{}
	for _, r := range runs {
		out[r.ID] = true
	}
	return out
}

var (
	realRun = streakRun{}
	skipRun = streakRun{skip: true}
)

// Skips don't count toward keep_runs: before, ten skips pushed out all but
// the newest real runs. Skips older than the oldest kept real run go.
func TestKeepRunsCountsRealRunsOnly(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	// r s s r s s r s s r s s r s s
	var history []streakRun
	for range 5 {
		history = append(history, realRun, skipRun, skipRun)
	}
	ids := addRuns(t, db, "task1", history...)

	got := selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(2)})

	var want []string
	want = append(want, ids[0], ids[3], ids[6])                         // real runs past the newest two
	want = append(want, ids[1], ids[2], ids[4], ids[5], ids[7], ids[8]) // skips older than ids[9]
	assert.Len(t, got, len(want))
	for _, id := range want {
		assert.True(t, got[id], "run %s should go", id)
	}
	assert.False(t, got[ids[10]], "a skip newer than the oldest kept real run stays")
}

// A task that only skips keeps 10 × keep_runs of them.
func TestKeepRunsCapsSkipsOfAStuckTask(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	history := []streakRun{realRun}
	for range 50 {
		history = append(history, skipRun)
	}
	ids := addRuns(t, db, "task1", history...)

	got := selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(2)})

	assert.Len(t, got, 30)
	assert.False(t, got[ids[0]], "the only real run stays")
	assert.True(t, got[ids[30]])
	assert.False(t, got[ids[31]], "the newest 20 skips stay")
}

func TestKeepSkipsReplacesTheDefault(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	var history []streakRun
	for range 5 {
		history = append(history, realRun, skipRun, skipRun)
	}
	ids := addRuns(t, db, "task1", history...)

	got := selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(2), KeepSkips: intPtr(3)})
	assert.Len(t, got, 3+7)
	for _, id := range []string{ids[11], ids[13], ids[14]} {
		assert.False(t, got[id], "the newest 3 skips stay")
	}

	// keep_skips alone leaves real runs alone.
	got = selectedIDs(t, db, &model.Task{Name: "task1", KeepSkips: intPtr(0)})
	assert.Len(t, got, 10)
}

// A skip the task counts as a failure is a real run: it stays visible.
func TestFailedSkipCountsAsARealRun(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ids := addRuns(t, db, "task1", realRun, streakRun{skip: true, failure: true}, realRun)

	got := selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(2)})
	assert.Equal(t, map[string]bool{ids[0]: true}, got)
}

func TestCollapseSkips(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	defer db.Close()
	// r0, then s1..s3 in one streak, r4, s5 alone.
	ids := addRuns(t, db, "task1", realRun,
		streakRun{skip: true, streak: "self"}, streakRun{skip: true, streak: "#1"}, streakRun{skip: true, streak: "#1"},
		realRun, streakRun{skip: true, streak: "self"})
	addRuns(t, db, "other", realRun)
	at := func(i int) time.Time { return streakBase.Add(time.Duration(i)*time.Minute + 123*time.Millisecond) }

	list := func(f model.RunFilter, offset int) ([]model.Run, int64) {
		t.Helper()
		f.TaskName = "task1"
		runs, err := db.QueryRuns(ctx, RunQuery{Filter: f, CollapseSkips: true, Limit: 50, Offset: offset})
		require.NoError(t, err)
		total, err := db.CountRunsFiltered(ctx, f, true)
		require.NoError(t, err)
		return runs, total
	}
	runIDs := func(runs []model.Run) []string {
		out := make([]string, len(runs))
		for i, r := range runs {
			out[i] = r.ID
		}
		return out
	}

	runs, total := list(model.RunFilter{}, 0)
	assert.Equal(t, []string{ids[5], ids[4], ids[3], ids[0]}, runIDs(runs))
	assert.EqualValues(t, 4, total)
	assert.Nil(t, runs[0].SkipStreak, "a streak of one is a plain run")
	require.NotNil(t, runs[2].SkipStreak)
	assert.Equal(t, model.SkipStreak{Count: 3, FirstAt: at(1), LastAt: at(3)}, *runs[2].SkipStreak)

	// Filters apply before grouping.
	runs, total = list(model.RunFilter{Status: "skipped"}, 0)
	assert.Equal(t, []string{ids[5], ids[3]}, runIDs(runs))
	assert.EqualValues(t, 2, total)

	before := at(2)
	runs, total = list(model.RunFilter{CreatedBefore: &before}, 0)
	assert.Equal(t, []string{ids[2], ids[0]}, runIDs(runs))
	assert.EqualValues(t, 2, total)
	require.NotNil(t, runs[0].SkipStreak)
	assert.EqualValues(t, 2, runs[0].SkipStreak.Count)

	runs, _ = list(model.RunFilter{}, 2)
	assert.Equal(t, []string{ids[3], ids[0]}, runIDs(runs))

	// streakId lists each run of a streak.
	runs, err := db.QueryRuns(ctx, RunQuery{Filter: model.RunFilter{StreakID: ids[1]}, Limit: 50})
	require.NoError(t, err)
	assert.Equal(t, []string{ids[3], ids[2], ids[1]}, runIDs(runs))

	// Without collapseSkips every run is listed.
	total, err = db.CountRunsFiltered(ctx, model.RunFilter{TaskName: "task1"}, false)
	require.NoError(t, err)
	assert.EqualValues(t, 6, total)
}

// Talking about a run must not push real history out; a reply goes once the
// runs around it are gone.
func TestKeepRunsDoesNotCountReplies(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ids := addRuns(t, db, "task1", realRun, realRun, realRun, realRun, realRun, realRun)
	for _, i := range []int{1, 4, 5} { // replies: r R r r R R
		run, err := db.GetRun(t.Context(), ids[i])
		require.NoError(t, err)
		run.Message = new("why?")
		require.NoError(t, db.UpdateRun(t.Context(), run))
	}

	got := selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(2)})
	assert.Equal(t, map[string]bool{ids[0]: true, ids[1]: true}, got)
	assert.Len(t, selectedIDs(t, db, &model.Task{Name: "task1", KeepRuns: intPtr(0)}), 6)
}
