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

// selectorWhere renders the WHERE body of a selector over the runs base admits.
// A MatchAll selector's filter predicates are the runs list's own (addFilter),
// so a bulk action touches exactly what the list showed; explicit IDs ignore
// the filter.
func selectorWhere(sel model.RunSelector, base sqlPart) (sqlPart, error) {
	p := runListPredicates{and: []sqlPart{base}}
	pred, ids := "id IN", sel.IDs
	if sel.MatchAll {
		p.addFilter(sel.Filter, func(name string) string { return name })
		if len(sel.ExceptIDs) == 0 {
			return p.where(false), nil
		}
		pred, ids = "id NOT IN", sel.ExceptIDs
	}
	// One JSON parameter, so the list can't exceed SQLite's variable limit.
	list, err := json.Marshal(ids)
	if err != nil {
		return sqlPart{}, err
	}
	p.add(pred+" (SELECT value FROM json_each(?))", string(list))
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

// selectorRefs lists the runs selectorWhere covers.
func (db *SQLiteDatabase) selectorRefs(ctx context.Context, sel model.RunSelector, base sqlPart) ([]RunRef, error) {
	w, err := selectorWhere(sel, base)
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
