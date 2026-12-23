// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"fmt"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type RunQuery struct {
	Filter model.RunFilter
	// CollapseSkips lists each streak of consecutive skipped runs once, as its
	// newest run that matches Filter, with SkipStreak summarizing the rest.
	CollapseSkips bool
	Limit, Offset int
	SortField     SortColumn
	SortDirection SortDirection
}

// SortColumn comes from ParseSortColumn, so no raw column name reaches the storage
// layer.
type SortColumn string

const (
	SortColumnDefault   SortColumn = ""
	SortColumnCreatedAt SortColumn = "createdAt"
	SortColumnStartedAt SortColumn = "startedAt"
	SortColumnTaskName  SortColumn = "taskName"
	SortColumnStatus    SortColumn = "status"
	SortColumnExitCode  SortColumn = "exitCode"
	SortColumnDuration  SortColumn = "duration"
)

// SortDirection is empty for the column's default, always DESC.
type SortDirection string

const (
	SortDirectionDefault SortDirection = ""
	SortAsc              SortDirection = "asc"
	SortDesc             SortDirection = "desc"
)

// allowedSortColumns says which columns are known; runListOrderBy has the ORDER BY
// of each.
var allowedSortColumns = map[SortColumn]struct{}{
	SortColumnCreatedAt: {},
	SortColumnStartedAt: {},
	SortColumnTaskName:  {},
	SortColumnStatus:    {},
	SortColumnExitCode:  {},
	SortColumnDuration:  {},
}

// ParseSortColumn returns SortColumnDefault for an empty input.
func ParseSortColumn(raw string) (SortColumn, error) {
	if raw == "" {
		return SortColumnDefault, nil
	}
	col := SortColumn(raw)
	if _, ok := allowedSortColumns[col]; !ok {
		return SortColumnDefault, fmt.Errorf("unknown sort column %q", raw)
	}
	return col, nil
}

// ParseSortDirection accepts an empty input, the column's default.
func ParseSortDirection(raw string) (SortDirection, error) {
	switch SortDirection(raw) {
	case SortDirectionDefault:
		return SortDirectionDefault, nil
	case SortAsc:
		return SortAsc, nil
	case SortDesc:
		return SortDesc, nil
	default:
		return SortDirectionDefault, fmt.Errorf("unknown sort direction %q", raw)
	}
}
