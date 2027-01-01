// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package model

import (
	"errors"
	"time"
)

// RunFilter is the runs list's filter, reused by RunSelector so a bulk operation
// hits the runs the user sees. The zero value selects every run not deleted.
type RunFilter struct {
	// Status is a comma-separated set of phases and end reasons; a run matches if
	// either of its two is in the set.
	Status        string     `json:"status,omitempty"            doc:"Comma-separated run statuses (phase or end reason); a run matches any listed value"`
	TaskName      string     `json:"taskName,omitempty"         doc:"Filter by task name"`
	StreakID      string     `json:"streakId,omitempty"         doc:"Only the runs of this streak of consecutive skipped runs"`
	Search        string     `json:"search,omitempty"            doc:"Search query against task_name / id"`
	CreatedAfter  *time.Time `json:"createdAfter,omitempty"     doc:"Only runs created at or after this time"`
	CreatedBefore *time.Time `json:"createdBefore,omitempty"    doc:"Only runs created at or before this time"`
	ActiveSince   *time.Time `json:"activeSince,omitempty"      doc:"Only runs still going, or ended at or after this time"`
	TriggeredBy   string     `json:"triggeredBy,omitempty"   doc:"Filter by what triggered the run (cron/api/ui/cli/station/service/startup/hook)"`
	// Inclusive bounds; either may be set alone.
	ExitCodeMin *int `json:"exitCodeMin,omitempty" doc:"Only runs whose exit code is >= this (inclusive)"`
	ExitCodeMax *int `json:"exitCodeMax,omitempty" doc:"Only runs whose exit code is <= this (inclusive)"`
	RetriesOnly bool `json:"retriesOnly,omitempty"  doc:"Only runs that are a retry (retry_attempt > 0)"`
	// IsFailure also matches runs stored as a failure, ORed with Status. The web
	// UI asks for it with FailureStatusToken inside Status.
	IsFailure bool `json:"isFailure,omitempty" doc:"Also match runs classified as a failure (per-task failures policy)"`
}

// FailureStatusToken inside Status means IsFailure=true. It rides that list so it
// ORs with the other statuses; the storage filter builder decodes it. Keep it in
// sync with FAILURE_STATUS_TOKEN in
// packages/ui/src/lib/components/dashboard/run-filters.ts.
const FailureStatusToken = "failure"

// RunStatuses lists everything Status takes.
func RunStatuses() []string {
	all := []string{FailureStatusToken, string(PhasePending), string(PhaseRunning), string(PhaseEnded)}
	for _, r := range AllEndReasons {
		all = append(all, string(r))
	}
	return all
}

// RunSelector picks the runs of a bulk operation, in exactly one of two modes:
//
//	MatchAll = true:  every run matching Filter, minus ExceptIDs.
//	MatchAll = false: only the runs in IDs.
type RunSelector struct {
	MatchAll  bool      `json:"matchAll,omitempty"  doc:"When true, selects every run matching Filter except those listed in ExceptIDs"`
	Filter    RunFilter `json:"filter,omitempty"     doc:"Filter to apply when MatchAll is true"`
	IDs       []string  `json:"ids,omitempty"        doc:"Explicit run IDs to select when MatchAll is false"`
	ExceptIDs []string  `json:"exceptIds,omitempty" doc:"IDs to exclude when MatchAll is true"`
}

func (s RunSelector) Validate() error {
	if s.MatchAll {
		if len(s.IDs) > 0 {
			return errors.New("ids must be empty when match_all is true")
		}
		return nil
	}
	if len(s.IDs) == 0 {
		return errors.New("ids must be non-empty when match_all is false")
	}
	if len(s.ExceptIDs) > 0 {
		return errors.New("except_ids must be empty when match_all is false")
	}
	return nil
}
