// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package dashboard

import (
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// phaseOrder ranks run phases so a merge never moves a run backwards.
func phaseOrder(p model.RunPhase) int {
	switch p {
	case model.PhaseRunning:
		return 1
	case model.PhaseEnded:
		return 2
	}
	return 0
}

// MergeRuns folds incoming runs (a live event or a fetched snapshot) into
// existing without ever regressing a run's phase: a snapshot fetched before a
// run ended still carries it as running, and must not undo the event that
// ended it. It returns the newest limit runs (by creation) that pass keep (nil
// keeps all). Mirrors the web's mergeRuns (apps/ui/src/lib/utils/overview-runs.ts).
func MergeRuns(existing, incoming []model.Run, limit int, keep func(model.Run) bool) []model.Run {
	merged := slices.Clone(existing)
	for _, run := range incoming {
		i := slices.IndexFunc(merged, func(r model.Run) bool { return r.ID == run.ID })
		switch {
		case i < 0:
			merged = append(merged, run)
		case phaseOrder(run.Status) >= phaseOrder(merged[i].Status):
			merged[i] = run
		}
	}
	slices.SortStableFunc(merged, func(a, b model.Run) int { return b.CreatedAt.Compare(a.CreatedAt) })
	if keep != nil {
		merged = slices.DeleteFunc(merged, func(r model.Run) bool { return !keep(r) })
	}
	return merged[:min(len(merged), limit)]
}

// IsRunning keeps running runs, for the Running now list.
func IsRunning(r model.Run) bool { return r.Status == model.PhaseRunning }
