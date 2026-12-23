// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/storage/sqlcdb"
)

const grepRunsPage = 500

// storedTimeLayout is how _time_format=sqlite writes a time.Time (see New). Stored
// times are UTC, so text order is time order.
const storedTimeLayout = "2006-01-02 15:04:05.999999999-07:00"

// GrepRunsQuery selects the runs log:search scans: station executions, not deleted,
// that overlap [Since, Before), of the tasks in TaskNames. A run that never started
// counts from its creation. Zero times and empty TaskNames don't filter.
//
// A station execution is a run the station hears of: one it dispatched (with an
// execution id), a run of one of ServiceTasks, or one whose log archive is still
// pending.
type GrepRunsQuery struct {
	Since        time.Time
	Before       time.Time
	TaskNames    []string
	ServiceTasks []string
}

// GrepRun's ExecutionID is nil for a service instance's run.
type GrepRun struct {
	ID          string
	ExecutionID *string
	TaskName    string
	CreatedAt   time.Time
}

// GrepRuns yields the runs q selects, newest start first, until yield returns
// false. It reads one page at a time, so memory stays small and each query short,
// as the daemon has a single SQLite connection. The runs that started before Since
// but overlap it come last, in one query.
func (db *SQLiteDatabase) GrepRuns(ctx context.Context, q GrepRunsQuery, yield func(GrepRun) bool) error {
	before, since := q.bounds()
	beforeID := ""
	p := sqlcdb.ListGrepRunsParams{
		BeforeStart: &before, BeforeID: &beforeID, Since: &since,
		AllTasks: len(q.TaskNames) == 0, TaskNames: q.TaskNames, ServiceTasks: q.ServiceTasks,
	}
	for {
		page, err := db.q.ListGrepRuns(ctx, p)
		if err != nil {
			return err
		}
		for _, r := range page {
			if !yield(GrepRun{ID: r.ID, ExecutionID: r.ExecutionID, TaskName: r.TaskName, CreatedAt: r.CreatedAt}) {
				return nil
			}
		}
		if len(page) < grepRunsPage {
			break
		}
		last := page[len(page)-1]
		p.BeforeStart, p.BeforeID = &last.SortKey, &last.ID
	}
	earlier, err := db.grepRunsStartedBefore(ctx, q)
	for _, r := range earlier {
		if !yield(GrepRun{ID: r.ID, ExecutionID: r.ExecutionID, TaskName: r.TaskName, CreatedAt: r.CreatedAt}) {
			return nil
		}
	}
	return err
}

// grepRunsStartedBefore lists the selected runs that started before q.Since,
// newest first; none without a Since.
func (db *SQLiteDatabase) grepRunsStartedBefore(ctx context.Context, q GrepRunsQuery) ([]sqlcdb.ListGrepRunsStartedBeforeRow, error) {
	before, since := q.bounds()
	if since == "" {
		return nil, nil
	}
	before = min(before, since)
	return db.q.ListGrepRunsStartedBefore(ctx, sqlcdb.ListGrepRunsStartedBeforeParams{
		Since: &since, Before: &before, AllTasks: len(q.TaskNames) == 0, TaskNames: q.TaskNames, ServiceTasks: q.ServiceTasks,
	})
}

// CountGrepRuns counts what GrepRuns yields. It reads only index entries, except
// for the few runs that started before the range.
func (db *SQLiteDatabase) CountGrepRuns(ctx context.Context, q GrepRunsQuery) (int, error) {
	before, since := q.bounds()
	n, err := db.q.CountGrepRuns(ctx, sqlcdb.CountGrepRunsParams{
		BeforeStart: &before, Since: &since, AllTasks: len(q.TaskNames) == 0, TaskNames: q.TaskNames, ServiceTasks: q.ServiceTasks,
	})
	if err != nil {
		return 0, err
	}
	earlier, err := db.grepRunsStartedBefore(ctx, q)
	return int(n) + len(earlier), err
}

// bounds returns the range as stored text: "9" sorts after every time, "" before.
func (q GrepRunsQuery) bounds() (before, since string) {
	before = "9"
	if !q.Before.IsZero() {
		before = q.Before.UTC().Format(storedTimeLayout)
	}
	if !q.Since.IsZero() {
		since = q.Since.UTC().Format(storedTimeLayout)
	}
	return before, since
}
