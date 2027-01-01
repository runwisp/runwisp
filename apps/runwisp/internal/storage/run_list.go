// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// Queries that take a model.RunFilter build their WHERE here instead of in sqlc. A
// static `? IS NULL OR col = ?` is one statement for every filter, so SQLite plans
// it once and can never use an index: every filtered list would walk the whole
// table. With only the active predicates it picks a fitting index (migration
// 0014).
//
// Every fragment is a constant and values are always bound, so no caller's text
// reaches the SQL. The list query selects ids only; sqlc's GetRunsByIDs reads the
// rows.

// runListOrderBy has the ORDER BY per column and direction. Each has an index
// (migrations 0001, 0012, 0014), so the first page needs no sort.
//
// Pages of one list may use different plans, and ties must rank the same in all of
// them. SQLite ends every index in the rowid, so that tiebreak costs nothing.
// created_at goes without: its index ends in id, and nanosecond times don't tie.
var runListOrderBy = map[string]string{
	"createdAt_desc": "created_at DESC",
	"createdAt_asc":  "created_at ASC",
	"startedAt_desc": "COALESCE(started_at, created_at) DESC, created_at DESC, rowid DESC",
	"startedAt_asc":  "COALESCE(started_at, created_at) ASC, created_at ASC, rowid ASC",
	"taskName_desc":  "task_name DESC, rowid DESC",
	"taskName_asc":   "task_name ASC, rowid ASC",
	"status_desc":    "status DESC, rowid DESC",
	"status_asc":     "status ASC, rowid ASC",
	"exitCode_desc":  "exit_code DESC, rowid DESC",
	"exitCode_asc":   "exit_code ASC, rowid ASC",
	// Equal durations (every run that never started is 0) rank newest first in
	// both directions.
	"duration_desc": "COALESCE(julianday(ended_at) - julianday(started_at), 0) DESC, id DESC",
	"duration_asc":  "COALESCE(julianday(ended_at) - julianday(started_at), 0) ASC, id DESC",
}

// runListSortColumn is the column each sort's index leads with, for sorts that
// read one column directly.
var runListSortColumn = map[SortColumn]string{
	SortColumnDefault:   "created_at",
	SortColumnCreatedAt: "created_at",
	SortColumnTaskName:  "task_name",
	SortColumnStatus:    "status",
	SortColumnExitCode:  "exit_code",
}

// walkSortIndex decides whether to walk the sort's index and check each row
// against the filter, or to collect all matches and sort them. SQLite can't tell,
// since it doesn't know that "succeeded" is 3/4 of the table, and the wrong choice
// costs seconds on a large history.
//
// With matches spread evenly, the walk reads about (offset+limit) * rows/total rows
// until the page is full, the sort total rows. MAX(rowid) stands in for the row
// count; it can only overestimate, which favours the sort.
func (db *SQLiteDatabase) walkSortIndex(ctx context.Context, q RunQuery, total int64) (bool, error) {
	if (q.Filter == (model.RunFilter{}) && !q.CollapseSkips) || total == 0 {
		return false, nil
	}
	var rows int64
	if err := db.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(rowid), 0) FROM runs").Scan(&rows); err != nil {
		return false, err
	}
	return float64(q.Offset+q.Limit)*float64(rows) < float64(total)*float64(total), nil
}

type sqlPart struct {
	sql  string
	args []any
}

// runListPredicates is the predicates a RunFilter actually sets.
type runListPredicates struct {
	// and must all hold, starting with which rows count at all (deleted_at IS
	// NULL for the list).
	and []sqlPart
	// anyOf is the status filter: at least one must hold. Empty for no filter.
	anyOf []sqlPart
}

// runListWhere renders f.
//
// walk marks the filter columns with SQLite's unary +, so the planner can't use
// their indexes and reads the sort's (see walkSortIndex). created_at ranges and
// filters on the sort column stay indexable: their matches cluster along the sort
// order, so the even-spread estimate doesn't hold for them.
func runListWhere(f model.RunFilter, walk bool, sortCol SortColumn, collapseSkips bool) runListPredicates {
	col := func(name string) string {
		if walk && name != runListSortColumn[sortCol] {
			return "+" + name
		}
		return name
	}
	p := runListPredicates{and: []sqlPart{{sql: "deleted_at IS NULL"}}}
	p.addFilter(f, col)
	if collapseSkips {
		// The inner WHERE is the same filter; its bare column names bind to r2, the
		// innermost table.
		inner := runListWhere(f, false, SortColumnDefault, false).where(false)
		p.add("(streak_id IS NULL OR id = (SELECT MAX(id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id AND "+inner.sql+"))", inner.args...)
	}
	return p
}

func (p *runListPredicates) add(pred string, args ...any) {
	p.and = append(p.and, sqlPart{pred, args})
}

// addFilter is the only place a RunFilter becomes SQL, so the runs list and the
// bulk actions always agree. col renders a column name (see runListWhere).
func (p *runListPredicates) addFilter(f model.RunFilter, col func(string) string) {
	p.anyOf = statusTerms(f, col)
	// Times are stored in UTC and compared as text, so the bounds must be UTC.
	if f.CreatedAfter != nil {
		p.add("created_at >= ?", f.CreatedAfter.UTC())
	}
	if f.CreatedBefore != nil {
		p.add("created_at <= ?", f.CreatedBefore.UTC())
	}
	if f.ActiveSince != nil {
		// Spelled as in idx_runs_grep_end; '9' stands for not ended yet.
		p.add("COALESCE(ended_at, '9') >= ?", f.ActiveSince.UTC())
	}
	if f.TriggeredBy != "" {
		p.add(col("triggered_by")+" = ?", f.TriggeredBy)
	}
	if f.ExitCodeMin != nil || f.ExitCodeMax != nil {
		// A run that hasn't ended is stored with exit code 0.
		p.add(col("status")+" = ?", string(model.PhaseEnded))
	}
	if f.ExitCodeMin != nil {
		p.add(col("exit_code")+" >= ?", *f.ExitCodeMin)
	}
	if f.ExitCodeMax != nil {
		p.add(col("exit_code")+" <= ?", *f.ExitCodeMax)
	}
	if f.RetriesOnly {
		p.add(col("retry_attempt") + " > 0")
	}
	if f.TaskName != "" {
		p.add(col("task_name")+" = ?", f.TaskName)
	}
	if f.StreakID != "" {
		p.add("streak_id = ?", f.StreakID)
	}
	if f.Search != "" {
		term := searchTerm(f.Search)
		p.add("(instr(lower(task_name), ?) > 0 OR instr(lower(id), ?) > 0)", term, term)
	}
}

// statusTerms renders the status filter as alternatives. Phases and end reasons
// are disjoint, so each token is tested against the one column it can match, which
// keeps each on a single index. No tokens means no filter.
func statusTerms(f model.RunFilter, col func(string) string) []sqlPart {
	var phases, reasons []any
	matchFailure := f.IsFailure
	for tok := range strings.SplitSeq(f.Status, ",") {
		tok = strings.TrimSpace(tok)
		switch {
		case tok == "":
		case tok == model.FailureStatusToken:
			matchFailure = true
		case isPhase(tok):
			phases = append(phases, tok)
		default:
			reasons = append(reasons, tok)
		}
	}
	var terms []sqlPart
	if len(phases) > 0 {
		terms = append(terms, sqlPart{col("status") + " IN (" + placeholders(len(phases)) + ")", phases})
	}
	if len(reasons) > 0 {
		terms = append(terms, sqlPart{col("end_reason") + " IN (" + placeholders(len(reasons)) + ")", reasons})
	}
	if matchFailure {
		terms = append(terms, sqlPart{sql: col("is_failure") + " = 1"})
	}
	return terms
}

func joinParts(parts []sqlPart, sep string) sqlPart {
	var out sqlPart
	sqls := make([]string, len(parts))
	for i, part := range parts {
		sqls[i] = part.sql
		out.args = append(out.args, part.args...)
	}
	out.sql = strings.Join(sqls, sep)
	return out
}

// andWith returns p.and plus extra without aliasing its backing array.
func (p runListPredicates) andWith(extra sqlPart) sqlPart {
	return joinParts(append(p.and[:len(p.and):len(p.and)], extra), " AND ")
}

// where renders the predicates as one WHERE body. SQLite won't serve an OR of
// status branches from their partial indexes, so unionStatus moves them into a
// rowid subquery, one indexed lookup each. A walk checks row by row anyway and
// keeps the OR.
func (p runListPredicates) where(unionStatus bool) sqlPart {
	switch {
	case len(p.anyOf) == 0:
		return joinParts(p.and, " AND ")
	case len(p.anyOf) == 1:
		return p.andWith(p.anyOf[0])
	case unionStatus:
		branches := make([]sqlPart, len(p.anyOf))
		for i, alt := range p.anyOf {
			branches[i] = sqlPart{"SELECT rowid FROM runs WHERE deleted_at IS NULL AND " + alt.sql, alt.args}
		}
		u := joinParts(branches, " UNION ALL ")
		return p.andWith(sqlPart{"rowid IN (" + u.sql + ")", u.args})
	}
	or := joinParts(p.anyOf, " OR ")
	return p.andWith(sqlPart{"(" + or.sql + ")", or.args})
}

// count renders the COUNT query. Several status branches are counted as distinct
// rowids of one lookup per branch, so each uses its own index and a run matching
// two counts once. A plain UNION would merge in rowid order, which the failures
// index can't give, so SQLite would scan the table.
func (p runListPredicates) count() sqlPart {
	if len(p.anyOf) < 2 {
		w := p.where(false)
		return sqlPart{"SELECT COUNT(*) FROM runs WHERE " + w.sql, w.args}
	}
	branches := make([]sqlPart, len(p.anyOf))
	for i, alt := range p.anyOf {
		w := p.andWith(alt)
		branches[i] = sqlPart{"SELECT rowid AS r FROM runs WHERE " + w.sql, w.args}
	}
	u := joinParts(branches, " UNION ALL ")
	return sqlPart{"SELECT COUNT(DISTINCT r) FROM (" + u.sql + ")", u.args}
}

func isPhase(tok string) bool {
	switch model.RunPhase(tok) {
	case model.PhasePending, model.PhaseRunning, model.PhaseEnded:
		return true
	}
	return false
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// ListRuns returns one page of q and how many runs its filter matches in all.
func (db *SQLiteDatabase) ListRuns(ctx context.Context, q RunQuery) ([]model.Run, int64, error) {
	total, err := db.CountRunsFiltered(ctx, q.Filter, q.CollapseSkips)
	if err != nil {
		return nil, 0, err
	}
	walk, err := db.walkSortIndex(ctx, q, total)
	if err != nil {
		return nil, 0, err
	}
	runs, err := db.queryRuns(ctx, q, walk)
	return runs, total, err
}

// QueryRuns returns one page of q and leaves the plan to SQLite. That is fine for
// narrow internal reads; the runs list uses ListRuns.
func (db *SQLiteDatabase) QueryRuns(ctx context.Context, q RunQuery) ([]model.Run, error) {
	return db.queryRuns(ctx, q, false)
}

func runListQuery(q RunQuery, walk bool) (sqlPart, error) {
	orderBy, ok := runListOrderBy[queryRunsSortKey(q.SortField, q.SortDirection)]
	if !ok {
		return sqlPart{}, fmt.Errorf("unknown sort column %q", q.SortField)
	}
	w := runListWhere(q.Filter, walk, q.SortField, q.CollapseSkips).where(!walk)
	return sqlPart{
		"SELECT id FROM runs WHERE " + w.sql + " ORDER BY " + orderBy + " LIMIT ? OFFSET ?",
		append(w.args, q.Limit, q.Offset),
	}, nil
}

func (db *SQLiteDatabase) queryRuns(ctx context.Context, q RunQuery, walk bool) ([]model.Run, error) {
	runs, err := db.queryRunRows(ctx, q, walk)
	if err != nil || !q.CollapseSkips {
		return runs, err
	}
	return runs, db.summarizeSkipStreaks(ctx, q.Filter, runs)
}

// summarizeSkipStreaks sets SkipStreak on each run that stands for more than one
// skipped run matching the filter.
func (db *SQLiteDatabase) summarizeSkipStreaks(ctx context.Context, filter model.RunFilter, runs []model.Run) error {
	var ids []any
	for _, r := range runs {
		if r.StreakID != nil {
			ids = append(ids, *r.StreakID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	where := runListWhere(filter, false, SortColumnDefault, false)
	where.add("streak_id IN ("+placeholders(len(ids))+")", ids...)
	w := where.where(false)
	rows, err := db.db.QueryContext(ctx, "SELECT streak_id, COUNT(*), CAST(MIN(created_at) AS TEXT), CAST(MAX(created_at) AS TEXT) FROM runs WHERE "+w.sql+" GROUP BY streak_id", w.args...) // NOSONAR: constant fragments, values are bound
	if err != nil {
		return fmt.Errorf("summarize skip streaks: %w", err)
	}
	defer rows.Close()
	streaks := make(map[string]*model.SkipStreak, len(ids))
	for rows.Next() {
		var id, firstAt, lastAt string
		var count int64
		if err := rows.Scan(&id, &count, &firstAt, &lastAt); err != nil {
			return fmt.Errorf("summarize skip streaks: %w", err)
		}
		if count < 2 {
			continue
		}
		first, err1 := time.Parse(storedTimeLayout, firstAt)
		last, err2 := time.Parse(storedTimeLayout, lastAt)
		if err := errors.Join(err1, err2); err != nil {
			return fmt.Errorf("summarize skip streaks: %w", err)
		}
		streaks[id] = &model.SkipStreak{Count: count, FirstAt: first.UTC(), LastAt: last.UTC()}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("summarize skip streaks: %w", err)
	}
	for i := range runs {
		if runs[i].StreakID != nil {
			runs[i].SkipStreak = streaks[*runs[i].StreakID]
		}
	}
	return nil
}

func (db *SQLiteDatabase) queryRunRows(ctx context.Context, q RunQuery, walk bool) ([]model.Run, error) {
	query, err := runListQuery(q, walk)
	if err != nil {
		return nil, err
	}
	rows, err := db.db.QueryContext(ctx, query.sql, query.args...) // NOSONAR: constant fragments, values are bound
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []model.Run{}, nil
	}

	full, err := db.q.GetRunsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]model.Run, len(full))
	for _, r := range full {
		byID[r.ID] = runFromRow(r)
	}
	// A row deleted between the two reads is left out.
	out := make([]model.Run, 0, len(ids))
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// countAllLive subtracts the deleted runs, counted on their own partial index,
// from all of them. Testing deleted_at on every row would be far slower on a large
// history.
const countAllLive = "SELECT (SELECT COUNT(*) FROM runs) - (SELECT COUNT(*) FROM runs WHERE deleted_at IS NOT NULL)"

// CountRunsFiltered counts a streak of skipped runs once with collapseSkips, as
// ListRuns lists it.
func (db *SQLiteDatabase) CountRunsFiltered(ctx context.Context, filter model.RunFilter, collapseSkips bool) (int64, error) {
	c := sqlPart{sql: countAllLive}
	if filter != (model.RunFilter{}) || collapseSkips {
		c = runListWhere(filter, false, SortColumnDefault, collapseSkips).count()
	}
	var n int64
	err := db.db.QueryRowContext(ctx, c.sql, c.args...).Scan(&n) // NOSONAR: constant fragments, values are bound
	return n, err
}

// queryRunsSortKey returns a runListOrderBy key. The default column is created_at,
// and an explicit direction still applies to it.
func queryRunsSortKey(col SortColumn, dir SortDirection) string {
	column := col
	if column == SortColumnDefault {
		column = SortColumnCreatedAt
	}
	direction := "desc"
	if dir == SortAsc {
		direction = "asc"
	}
	return string(column) + "_" + direction
}
