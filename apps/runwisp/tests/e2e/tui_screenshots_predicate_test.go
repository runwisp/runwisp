//go:build !windows

// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package e2e

import "testing"

// These run unconditionally — unlike TestCaptureTUIScreenshots, which is gated on
// RUNWISP_TUI_SHOOT_DIR and therefore never runs in `bun run ci`. That gate is why
// the home shot's readiness check could sit broken from the day it was written: it
// waited for the literal "executions", which appears only in the *empty*-table
// message ("No executions yet…"), so against a demo-seeded daemon it could never
// match and the shot always timed out. Keeping the predicate pure and testing it
// here means the sentinel can't rot unnoticed again.

// dashboardScreenPopulated is a capture of the demo-seeded dashboard, trimmed to
// the task list. Note the sidebar on the left and the panel on the right.
const dashboardScreenPopulated = `
 ⟡ RunWisp                    Dashboard
 ▸ Dashboard                ┌─ Tasks ────────────────────────────────────────────── 24 of 24 ─┐
   Runs                     │  All 24   Attention 1   Running 2   Scheduled 14   Manual 7     │
 Backups                    │   NAME                    SCHEDULE         LAST RUN    NEXT RUN │
     backup-postgres        │ ✗ backup-restore-test     daily 03:30      2h ago      in 9h    │
     backup-restore-test    │ ● queue-worker            service          9s ago      service  │
`

// dashboardScreenEmpty is the same screen before any runs have landed: the
// header is painted, and the rows have no last run yet.
const dashboardScreenEmpty = `
 ⟡ RunWisp                    Dashboard
 ▸ Dashboard                ┌─ Tasks ────────────────────────────────────────────── 24 of 24 ─┐
   Runs                     │   NAME                    SCHEDULE         LAST RUN    NEXT RUN │
 Backups                    │ · backup-postgres         daily 02:00      no runs yet in 8h    │
`

// dashboardScreenLoading is the screen before the task list has rendered.
const dashboardScreenLoading = `
 ⟡ RunWisp                    Dashboard
 ▸ Dashboard                  Web UI  https://runwisp.acme-notes.example
   Runs                       Password  ••••••••••••••••••••••
`

func TestDashboardPopulated(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		screen string
		want   bool
	}{
		{"populated list", dashboardScreenPopulated, true},
		{"header but no runs", dashboardScreenEmpty, false},
		{"list not yet rendered", dashboardScreenLoading, false},
		{"blank screen", "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := dashboardPopulated(tc.screen); got != tc.want {
				t.Errorf("dashboardPopulated() = %v, want %v", got, tc.want)
			}
		})
	}
}

// A relative time above the header must not count: the panels above the task
// list (Recent activity, Needs attention) are outside the region inspected.
func TestDashboardPopulatedIgnoresRowsAboveHeader(t *testing.T) {
	t.Parallel()
	screen := `
 ▸ Dashboard                │ backup-postgres     success   4m ago │
   Runs                     │   NAME          SCHEDULE    LAST RUN    NEXT RUN │
     backup-postgres        │ · backup-postgres  daily    no runs yet in 8h    │
`
	if dashboardPopulated(screen) {
		t.Error("dashboardPopulated() = true, want false: ' ago' above the header is not a task row")
	}
}

// The right pane shares each screen line with the sidebar, so a task name in
// the pane (the Notifications page lists them) beside the selected page must
// not count as that task being selected.
func TestSelectedSidebarRowHas(t *testing.T) {
	t.Parallel()
	screen := `
 ⟡ RunWisp                    Notifications
   Dashboard                ▸ ● cache-prewarm-probe timed out    3h ago
 ▸ Notifications (5)          ● healthcheck-api recovered        4h ago
     healthcheck-api ✗
   ▸ reindex-search
`
	tests := []struct {
		name string
		want bool
	}{
		{"Notifications", true},
		{"reindex-search", true},
		{"healthcheck-api", false},
		{"cache-prewarm-probe", false},
		{"Dashboard", false},
	}
	for _, tc := range tests {
		if got := selectedSidebarRowHas(screen, tc.name); got != tc.want {
			t.Errorf("selectedSidebarRowHas(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}
