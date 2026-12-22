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

// Queries that take a model.RunFilter have their WHERE clause assembled here
// instead of written out in a sqlc query. A static sqlc gate (`? IS NULL OR
// col = ?`) is one statement for every filter combination, so SQLite plans it
// once and can never use an index for a filter: on a large history every list
// or count with a filter walked the whole table. Rendering only the active
// predicates lets the planner pick the index that fits (migration 0014).
//
// Every fragment below is a constant; values only ever travel as bound
// parameters, so no caller-supplied text reaches the SQL. The list query
// selects ids and the full rows come back through the sqlc GetRunsByIDs, so
// column scanning stays generated.

// runListOrderBy maps each (column, direction) to its ORDER BY. Each one has
// an index that serves it (migrations 0001, 0012, 0014), so the first page is
// read straight off the index instead of sorting every matching row.
var runListOrderBy = map[string]string{
	"createdAt_desc": "created_at DESC",
	"createdAt_asc":  "created_at ASC",
	"startedAt_desc": "COALESCE(started_at, created_at) DESC, created_at DESC",
	"startedAt_asc":  "COALESCE(started_at, created_at) ASC, created_at ASC",
	"taskName_desc":  "task_name DESC",
	"taskName_asc":   "task_name ASC",
	"status_desc":    "status DESC",
	"status_asc":     "status ASC",
	"exitCode_desc":  "exit_code DESC",
	"exitCode_asc":   "exit_code ASC",
	// Equal durations (every run that never started is 0) rank newest first
	// in both directions so paging through them never repeats or drops a run.
	"duration_desc": "COALESCE(julianday(ended_at) - julianday(started_at), 0) DESC, id DESC",
	"duration_asc":  "COALESCE(julianday(ended_at) - julianday(started_at), 0) ASC, id DESC",
}

// runListSortColumn is the column each sort's index leads with, for sorts
// that read one column directly.
var runListSortColumn = map[SortColumn]string{
	SortColumnDefault:   "created_at",
	SortColumnCreatedAt: "created_at",
	SortColumnTaskName:  "task_name",
	SortColumnStatus:    "status",
	SortColumnExitCode:  "exit_code",
}

// walkSortIndex decides whether a page of q, whose filter matches total runs,
// is cheaper to read by walking the sort's index and checking each row
// against the filter than by collecting every match through a filter index
// and sorting it. SQLite can't tell (its statistics say how many rows a
// column value has on average, not that "succeeded" is 3/4 of the table), and
// guessing wrong costs seconds on a large history: sorting millions of
// matches for a common value, or scanning the whole index for a rare one.
// The exact match count settles it. Assuming matches are spread evenly, the
// walk reads about (offset+limit) * rows/total rows before the page is full,
// against total rows for the sort; MAX(rowid) stands in for the row count
// (it only ever overestimates, which errs toward the sort).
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

// sqlPart is one SQL fragment and the args its placeholders bind.
type sqlPart struct {
	sql  string
	args []any
}

// runListPredicates is a RunFilter rendered as the predicates it actually
// sets.
type runListPredicates struct {
	// and holds the predicates every row must satisfy, starting with which
	// rows are considered at all (deleted_at IS NULL for the list).
	and []sqlPart
	// anyOf is the status gate: a row must satisfy at least one. Empty when
	// no status is filtered.
	anyOf []sqlPart
}

// runListWhere renders f as runListPredicates.
//
// walk marks the filter columns with SQLite's unary + so no index serves
// them and the planner reads the sort's index instead (see walkSortIndex).
// created_at ranges and filters on the sort column itself stay indexable:
// those matches cluster along the sort order, so the even-spread estimate
// doesn't hold for them, and the index that serves them serves the order too.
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
		// A streak of skipped runs is listed once, as its newest run that
		// matches the filter. The inner WHERE is the same filter; its bare
		// column names bind to r2, the innermost table.
		inner := runListWhere(f, false, SortColumnDefault, false).where(false)
		p.add("(streak_id IS NULL OR id = (SELECT MAX(id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id AND "+inner.sql+"))", inner.args...)
	}
	return p
}

func (p *runListPredicates) add(pred string, args ...any) {
	p.and = append(p.and, sqlPart{pred, args})
}

// addFilter adds the predicates f sets. It is the only place a RunFilter
// becomes SQL, so the runs list and the bulk actions on "everything matching"
// always agree. col renders a column name (see runListWhere).
func (p *runListPredicates) addFilter(f model.RunFilter, col func(string) string) {
	p.anyOf = statusTerms(f, col)
	// Times are stored in UTC and compared as text, so the bounds must be too.
	if f.CreatedAfter != nil {
		p.add("created_at >= ?", f.CreatedAfter.UTC())
	}
	if f.CreatedBefore != nil {
		p.add("created_at <= ?", f.CreatedBefore.UTC())
	}
	if f.TriggeredBy != "" {
		p.add(col("triggered_by")+" = ?", f.TriggeredBy)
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

// statusTerms renders the status filter as its alternatives. A token matches a
// run's phase or its end reason; phases and end reasons are disjoint, so each
// token is tested against the one column it can match, which keeps each
// alternative on a single index. Blank tokens are skipped, and no tokens at
// all means no status filter.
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

// joinParts renders parts joined by sep, with their args in order.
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

// andWith is p.and plus extra, without aliasing p.and's backing array.
func (p runListPredicates) andWith(extra sqlPart) sqlPart {
	return joinParts(append(p.and[:len(p.and):len(p.and)], extra), " AND ")
}

// where renders the predicates as one WHERE body. SQLite won't serve an OR
// of status branches from their partial indexes, so for a sparse match it
// would walk the whole sort index. unionStatus moves two or more branches
// into a rowid subquery, one indexed lookup each; a walk keeps the plain OR,
// which it checks row by row anyway.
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

// count renders the COUNT query. Two or more status branches are counted as
// the distinct rowids of one lookup per branch, each carrying every other
// predicate, so each is served by its own index and a run matching two
// branches counts once. (A plain UNION would merge the branches in rowid
// order, which the failures index can't give, so SQLite scans the table.)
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

// ListRuns returns one page of live runs matching q.Filter in q's order,
// plus how many runs the filter matches in all: the runs list's read.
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

// QueryRuns returns one page of live runs matching q.Filter in q's order,
// leaving the plan to SQLite. Fine for the narrow internal reads (one task,
// retention batches); the runs list goes through ListRuns.
func (db *SQLiteDatabase) QueryRuns(ctx context.Context, q RunQuery) ([]model.Run, error) {
	return db.queryRuns(ctx, q, false)
}

// runListQuery renders the id query for one page of q.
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

// sqliteTimeLayout is how the driver (_time_format=sqlite) writes a time, so
// a timestamp an aggregate returns as text parses back.
const sqliteTimeLayout = "2006-01-02 15:04:05.999999999-07:00"

// summarizeSkipStreaks sets SkipStreak on each listed run that stands for a
// streak of more than one skipped run matching the filter.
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
		first, err1 := time.Parse(sqliteTimeLayout, firstAt)
		last, err2 := time.Parse(sqliteTimeLayout, lastAt)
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
	// A row soft-deleted between the two reads is simply left out.
	out := make([]model.Run, 0, len(ids))
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// countAllLive counts every live run. COUNT(*) with no WHERE walks the
// narrowest index without touching rows, and the soft-deleted rows come off
// their own small partial index: far cheaper on a large history than testing
// deleted_at on every row.
const countAllLive = "SELECT (SELECT COUNT(*) FROM runs) - (SELECT COUNT(*) FROM runs WHERE deleted_at IS NOT NULL)"

// CountRunsFiltered counts the live runs matching filter; with collapseSkips,
// a streak of skipped runs counts once, as ListRuns lists it.
func (db *SQLiteDatabase) CountRunsFiltered(ctx context.Context, filter model.RunFilter, collapseSkips bool) (int64, error) {
	c := sqlPart{sql: countAllLive}
	if filter != (model.RunFilter{}) || collapseSkips {
		c = runListWhere(filter, false, SortColumnDefault, collapseSkips).count()
	}
	var n int64
	err := db.db.QueryRowContext(ctx, c.sql, c.args...).Scan(&n) // NOSONAR: constant fragments, values are bound
	return n, err
}

// queryRunsSortKey collapses a (column, direction) tuple into a
// runListOrderBy key. The default column falls back to created_at, so the
// newest rows surface first, while an explicit direction (the runs-list sort
// toggle sets only the direction) still flips the order on that column.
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
