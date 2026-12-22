// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// nullable maps the empty-string "no filter" convention to a nil any value
// so the SQL gate `arg IS NULL OR field = arg` can short-circuit. Non-empty
// values box into the interface unchanged.
func nullable(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// matchAllWhere renders the WHERE body of a MatchAll selector over the runs
// base admits. Its filter predicates are the runs list's own (addFilter), so a
// bulk action touches exactly what the list showed.
func matchAllWhere(sel model.RunSelector, base sqlPart) (sqlPart, error) {
	p := runListPredicates{and: []sqlPart{base}}
	p.addFilter(sel.Filter, func(name string) string { return name })
	if len(sel.ExceptIDs) > 0 {
		// One JSON parameter, so the list can't exceed SQLite's variable limit.
		except, err := json.Marshal(sel.ExceptIDs)
		if err != nil {
			return sqlPart{}, err
		}
		p.add("id NOT IN (SELECT value FROM json_each(?))", string(except))
	}
	return p.where(false), nil
}

// queryRunRefs runs a statement that yields id, task_name and created_at.
func (db *SQLiteDatabase) queryRunRefs(ctx context.Context, stmt sqlPart) ([]RunRef, error) {
	rows, err := db.db.QueryContext(ctx, stmt.sql, stmt.args...) // NOSONAR: constant fragments, values are bound
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := []RunRef{}
	for rows.Next() {
		var ref RunRef
		if err := rows.Scan(&ref.ID, &ref.TaskName, &ref.CreatedAt); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// matchAllRefs lists the runs matchAllWhere covers.
func (db *SQLiteDatabase) matchAllRefs(ctx context.Context, sel model.RunSelector, base sqlPart) ([]RunRef, error) {
	w, err := matchAllWhere(sel, base)
	if err != nil {
		return nil, err
	}
	return db.queryRunRefs(ctx, sqlPart{"SELECT id, task_name, created_at FROM runs WHERE " + w.sql, w.args})
}

func refIDs(refs []RunRef) []string {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.ID
	}
	return ids
}

// searchTerm is the literal substring a search matches case-insensitively:
// the input lowercased, cut to maxSearchQueryLength bytes on a rune boundary.
// `%` and `_` (valid in task names) match themselves.
func searchTerm(s string) string {
	if len(s) > maxSearchQueryLength {
		cut := maxSearchQueryLength
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return strings.ToLower(s)
}

// exceptIDsForSlice prepends a never-matching sentinel so sqlc's slice
// expansion behaves as "no exclusions" when the list is empty. sqlc.slice on an
// empty []string renders `NOT IN (NULL)`, which evaluates to NULL for every
// row: "exclude everything", the opposite of the intent. The empty string
// matches no real id or task name, so with it the NOT IN matches all rows.
func exceptIDsForSlice(ids []string) []string {
	out := make([]string, 0, len(ids)+1)
	out = append(out, "")
	out = append(out, ids...)
	return out
}
