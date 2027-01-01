// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// seedVariedRuns writes n runs with mixed phases, end reasons, triggers, exit
// codes, retries and timestamps, and soft-deletes some of them.
func seedVariedRuns(t *testing.T, db *SQLiteDatabase, n int) {
	t.Helper()
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(1, 2)) // NOSONAR: deterministic test data
	reasons := []model.EndReason{model.ReasonSuccess, model.ReasonSuccess, model.ReasonSuccess, model.ReasonFailed,
		model.ReasonTimeout, model.ReasonCrashed, model.ReasonSkipped, model.ReasonMissed, model.ReasonStopped}
	triggers := []model.TriggeredBy{model.TriggeredByCron, model.TriggeredByCron, model.TriggeredByUI, model.TriggeredByAPI, model.TriggeredByHook}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var deleted []string
	for i := range n {
		created := base.Add(time.Duration(i)*time.Minute + time.Duration(rng.IntN(50))*time.Second)
		r := &model.Run{
			ID:           ulid.MustNew(ulid.Timestamp(created), ulid.DefaultEntropy()).String(),
			TaskName:     fmt.Sprintf("%s-%d", []string{"backup_db", "sync", "Report"}[rng.IntN(3)], rng.IntN(4)),
			Status:       model.PhaseEnded,
			TriggeredBy:  triggers[rng.IntN(len(triggers))],
			CreatedAt:    created,
			RetryAttempt: max(0, rng.IntN(6)-4),
		}
		switch rng.IntN(10) {
		case 0:
			r.Status = model.PhaseRunning
		case 1:
			r.Status = model.PhasePending
		}
		if r.Status != model.PhasePending {
			start := created.Add(time.Duration(rng.IntN(3)) * time.Second)
			r.StartedAt = &start
		}
		if r.Status == model.PhaseEnded {
			reason := reasons[rng.IntN(len(reasons))]
			r.EndReason = &reason
			if reason == model.ReasonSkipped || reason == model.ReasonMissed {
				r.StartedAt = nil
				r.StreakID = new([]string{"streak-a", "streak-b", "streak-c"}[rng.IntN(3)])
			} else {
				end := r.StartedAt.Add(time.Duration(rng.IntN(600)) * time.Second)
				r.EndedAt = &end
			}
			r.IsFailure = reason == model.ReasonFailed || reason == model.ReasonTimeout || reason == model.ReasonCrashed ||
				(reason == model.ReasonMissed && rng.IntN(2) == 0)
			if reason != model.ReasonSuccess {
				r.Exit = new([]int{1, 2, 124, 137, -1}[rng.IntN(5)])
			}
		}
		require.NoError(t, db.CreateRun(ctx, r))
		if r.Status == model.PhaseEnded && rng.IntN(15) == 0 {
			deleted = append(deleted, r.ID)
		}
	}
	_, err := db.SoftDeleteRuns(ctx, model.RunSelector{IDs: deleted}, base)
	require.NoError(t, err)
}

func runListTestFilters() map[string]model.RunFilter {
	after := time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)
	before := time.Date(2026, 1, 1, 5, 0, 0, 0, time.UTC)
	one, onetwentyfour := 1, 124
	return map[string]model.RunFilter{
		"none":                   {},
		"phase":                  {Status: "running"},
		"phases":                 {Status: "running,pending"},
		"reason":                 {Status: "succeeded"},
		"phase+reasons":          {Status: "running, timeout,crashed"},
		"failure token":          {Status: model.FailureStatusToken},
		"failure token+reason":   {Status: model.FailureStatusToken + ",timeout,succeeded"},
		"failure+phase+reason":   {Status: "pending,missed", IsFailure: true},
		"unknown status":         {Status: "nope"},
		"blank status":           {Status: " , "},
		"task":                   {TaskName: "sync-1"},
		"task+status":            {TaskName: "sync-1", Status: "running,failed", IsFailure: true},
		"trigger":                {TriggeredBy: "ui"},
		"exit range":             {ExitCodeMin: &one, ExitCodeMax: &onetwentyfour},
		"retries":                {RetriesOnly: true},
		"time range":             {CreatedAfter: &after, CreatedBefore: &before},
		"search task":            {Search: "P_D"},
		"search id":              {Search: "01k"},
		"everything":             {Status: "ended,failed", IsFailure: true, TriggeredBy: "cron", ExitCodeMin: &one, CreatedAfter: &after, Search: "s"},
		"time range, other zone": {CreatedAfter: new(after.In(time.FixedZone("", 7*3600)))},
		"exit code zero":         {ExitCodeMax: new(int)},
		"active since":           {ActiveSince: &before},
		"streak":                 {StreakID: "streak-a"},
		"streak+status":          {StreakID: "streak-b", Status: "missed"},
		"time range+multi stat":  {Status: "running,succeeded", CreatedAfter: &after, CreatedBefore: &before},
	}
}

// filterMatches is what a RunFilter means, written without SQL.
func filterMatches(f model.RunFilter, r model.Run) bool {
	statusWanted, statusOK := f.IsFailure, f.IsFailure && r.IsFailure
	for tok := range strings.SplitSeq(f.Status, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		statusWanted = true
		statusOK = statusOK || tok == string(r.Status) || (r.EndReason != nil && tok == string(*r.EndReason)) ||
			(tok == model.FailureStatusToken && r.IsFailure)
	}
	search := strings.ToLower(f.Search)
	return (!statusWanted || statusOK) &&
		(f.TaskName == "" || f.TaskName == r.TaskName) &&
		(f.StreakID == "" || (r.StreakID != nil && f.StreakID == *r.StreakID)) &&
		(f.TriggeredBy == "" || f.TriggeredBy == string(r.TriggeredBy)) &&
		(f.CreatedAfter == nil || !r.CreatedAt.Before(*f.CreatedAfter)) &&
		(f.CreatedBefore == nil || !r.CreatedAt.After(*f.CreatedBefore)) &&
		(f.ActiveSince == nil || r.EndedAt == nil || !r.EndedAt.Before(*f.ActiveSince)) &&
		(f.ExitCodeMin == nil || (r.Status == model.PhaseEnded && r.ExitCode() >= *f.ExitCodeMin)) &&
		(f.ExitCodeMax == nil || (r.Status == model.PhaseEnded && r.ExitCode() <= *f.ExitCodeMax)) &&
		(!f.RetriesOnly || r.RetryAttempt > 0) &&
		(strings.Contains(strings.ToLower(r.TaskName), search) || strings.Contains(strings.ToLower(r.ID), search))
}

// TestRunFilterMeansTheSameEverywhere checks that the list (every sort, both
// plans), the count, and the bulk actions on "everything matching" all cover
// exactly the runs a filter describes, less the ones a bulk action excepts.
func TestRunFilterMeansTheSameEverywhere(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	seedVariedRuns(t, db, 600)
	live, err := db.QueryRuns(ctx, RunQuery{Limit: 1000})
	require.NoError(t, err)

	idsWhere := func(f model.RunFilter, keep func(model.Run) bool) []string {
		ids := []string{}
		for _, r := range live {
			if filterMatches(f, r) && keep(r) {
				ids = append(ids, r.ID)
			}
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids []string) []string {
		slices.Sort(ids)
		return ids
	}

	for name, f := range runListTestFilters() {
		t.Run(name, func(t *testing.T) {
			want := idsWhere(f, func(model.Run) bool { return true })
			if name != "unknown status" {
				require.NotEmpty(t, want, "the filter must match something to prove anything")
			}

			count, err := db.CountRunsFiltered(ctx, f, false)
			require.NoError(t, err)
			assert.Equal(t, int64(len(want)), count, "count")

			for key := range runListOrderBy {
				col, dir, _ := strings.Cut(key, "_")
				for _, walk := range []bool{false, true} {
					q := RunQuery{Filter: f, Limit: 1000, SortField: SortColumn(col), SortDirection: SortDirection(dir)}
					runs, err := db.queryRuns(ctx, q, walk)
					require.NoError(t, err)
					assert.Equal(t, want, sorted(runIDs(runs)), "sort %s, walk %v", key, walk)
				}
			}

			sel := model.RunSelector{MatchAll: true, Filter: f, ExceptIDs: want[:min(1, len(want))]}
			kept := func(r model.Run) bool { return !slices.Contains(sel.ExceptIDs, r.ID) }
			ended := func(r model.Run) bool { return kept(r) && r.Status == model.PhaseEnded }

			refs, err := db.ResolveSelectorIDs(ctx, sel, "")
			require.NoError(t, err)
			assert.Equal(t, idsWhere(f, kept), sorted(refIDs(refs)), "resolve")
			refs, err = db.ResolveSelectorIDs(ctx, sel, string(model.PhaseEnded))
			require.NoError(t, err)
			assert.Equal(t, idsWhere(f, ended), sorted(refIDs(refs)), "resolve ended")

			alreadyDeleted, err := db.selectorRefs(ctx, sel, sqlPart{sql: "deleted_at IS NOT NULL"})
			require.NoError(t, err)
			refs, err = db.SoftDeleteRuns(ctx, sel, time.Now())
			require.NoError(t, err)
			assert.Equal(t, idsWhere(f, ended), sorted(refIDs(refs)), "delete")

			restored, err := db.RestoreRuns(ctx, sel)
			require.NoError(t, err)
			assert.Equal(t, sorted(append(refIDs(alreadyDeleted), refIDs(refs)...)), sorted(runIDs(restored)), "restore")
			for _, r := range restored {
				assert.True(t, filterMatches(f, r), "restored %s", r.ID)
			}

			// Put the seeded deletions back for the next filter.
			if len(alreadyDeleted) > 0 {
				_, err = db.SoftDeleteRuns(ctx, model.RunSelector{IDs: refIDs(alreadyDeleted)}, time.Now())
				require.NoError(t, err)
			}
		})
	}
}

func runIDs(runs []model.Run) []string {
	ids := make([]string, len(runs))
	for i, r := range runs {
		ids[i] = r.ID
	}
	return ids
}

// TestListRunsTotal pins ListRuns' total to CountRunsFiltered and its page to
// the requested window.
func TestListRunsTotal(t *testing.T) {
	ctx := t.Context()
	db := setupTestDB(t)
	seedVariedRuns(t, db, 200)

	for name, f := range runListTestFilters() {
		want, err := db.CountRunsFiltered(ctx, f, false)
		require.NoError(t, err)
		runs, total, err := db.ListRuns(ctx, RunQuery{Filter: f, Limit: 7, Offset: 3})
		require.NoError(t, err)
		assert.Equal(t, want, total, name)
		assert.Len(t, runs, int(min(7, max(0, want-3))), name)
	}
}

// TestRunListPlansUseIndexes is the regression test for the runs list on a
// large history: with no planner statistics (a daemon never runs ANALYZE),
// every sort must read its page straight off an index rather than sort the
// whole table, and a sparse filter must reach its rows through an index
// rather than scan for them. Either mistake costs seconds at millions of
// rows and nothing at test size, so the plan is what's asserted.
func TestRunListPlansUseIndexes(t *testing.T) {
	db := setupTestDB(t)

	plan := func(t *testing.T, query sqlPart) string {
		t.Helper()
		rows, err := db.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query.sql, query.args...)
		require.NoError(t, err)
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
			lines = append(lines, detail)
		}
		require.NoError(t, rows.Err())
		return strings.Join(lines, "\n")
	}
	page := func(t *testing.T, q RunQuery, walk bool) string {
		t.Helper()
		query, err := runListQuery(q, walk)
		require.NoError(t, err)
		return plan(t, query)
	}

	for key := range runListOrderBy {
		col, dir, _ := strings.Cut(key, "_")
		q := RunQuery{Limit: 50, SortField: SortColumn(col), SortDirection: SortDirection(dir)}
		t.Run("sort "+key, func(t *testing.T) {
			p := page(t, q, false)
			// duration desc may sort ties within one duration, never the table.
			assert.NotContains(t, p, "USE TEMP B-TREE FOR ORDER BY", p)
			assert.NotRegexp(t, `SCAN runs$`, p)
		})
		t.Run("walk "+key, func(t *testing.T) {
			q := q
			q.Filter = model.RunFilter{Status: "succeeded,failed", TriggeredBy: "cron", RetriesOnly: true}
			assert.NotContains(t, page(t, q, true), "USE TEMP B-TREE FOR ORDER BY")
		})
	}

	sparse := map[string]model.RunFilter{
		"phase":          {Status: "running"},
		"reason":         {Status: "crashed"},
		"failures":       {IsFailure: true},
		"phase+reason":   {Status: "running,crashed"},
		"phase+failures": {Status: "running", IsFailure: true},
		"task":           {TaskName: "t"},
		"trigger":        {TriggeredBy: "ui"},
		"retries":        {RetriesOnly: true},
		"exit code":      {ExitCodeMin: new(int)},
		"active since":   {ActiveSince: new(time.Now())},
	}
	// A full table scan, or a walk of an index that only serves an order.
	scansForRows := `(?m)^SCAN runs( USING (COVERING )?INDEX idx_runs_(created_at_desc|live_started|live_status|live_exit_code|live_duration|task_name|task_search))?$`
	for name, f := range sparse {
		t.Run("filter "+name, func(t *testing.T) {
			p := page(t, RunQuery{Filter: f, Limit: 50}, false)
			assert.NotRegexp(t, scansForRows, p)
			c := plan(t, runListWhere(f, false, SortColumnDefault, false).count())
			assert.NotRegexp(t, scansForRows, c)
		})
	}
	t.Run("count all", func(t *testing.T) {
		p := plan(t, sqlPart{sql: countAllLive})
		assert.NotContains(t, p, "SCAN runs\n")
		assert.Contains(t, p, "idx_runs_deleted_at")
	})
}

// TestPagingASortedListShowsEveryRunOnce walks the list like a script paging
// GET /api/runs?sortField=…. Runs that tie on the sort column must keep one order across pages.
func TestPagingASortedListShowsEveryRunOnce(t *testing.T) {
	db := setupTestDB(t)
	seedVariedRuns(t, db, 600)
	const pageSize = 50
	filter := model.RunFilter{Status: model.FailureStatusToken + ",timeout,succeeded"}
	for _, column := range []SortColumn{SortColumnTaskName, SortColumnStatus, SortColumnExitCode} {
		for _, direction := range []SortDirection{SortAsc, SortDesc} {
			t.Run(fmt.Sprintf("%s %s", column, direction), func(t *testing.T) {
				query := RunQuery{Filter: filter, SortField: column, SortDirection: direction, Limit: pageSize}
				seen := map[string]bool{}
				for {
					page, total, err := db.ListRuns(t.Context(), query)
					require.NoError(t, err)
					for _, r := range page {
						seen[r.ID] = true
					}
					query.Offset += pageSize
					if int64(query.Offset) >= total {
						assert.Equal(t, int(total), len(seen), "distinct runs over all pages")
						return
					}
				}
			})
		}
	}
}
