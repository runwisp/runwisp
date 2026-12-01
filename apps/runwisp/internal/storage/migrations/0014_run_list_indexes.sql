-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- Indexes for the runs list (run_list.go), so every sort and filter it offers
-- reads its page off an index instead of scanning and sorting the whole
-- history. All but one cover live rows only, the set the list reads.

-- The plain deleted_at index matched `deleted_at IS NULL` on nearly every
-- row, yet the planner treated it as selective and preferred it to the
-- ordering indexes. Only purge and restore look up soft-deleted rows, so it
-- now holds just those.
DROP INDEX idx_runs_deleted_at;
CREATE INDEX idx_runs_deleted_at ON runs(deleted_at) WHERE deleted_at IS NOT NULL;

-- Sorts. created_at and task_name already have indexes (0001, 0012).
CREATE INDEX idx_runs_live_started ON runs(COALESCE(started_at, created_at), created_at) WHERE deleted_at IS NULL;
CREATE INDEX idx_runs_live_status ON runs(status) WHERE deleted_at IS NULL;
CREATE INDEX idx_runs_live_exit_code ON runs(exit_code) WHERE deleted_at IS NULL;
CREATE INDEX idx_runs_live_duration ON runs(COALESCE(julianday(ended_at) - julianday(started_at), 0), id DESC) WHERE deleted_at IS NULL;

-- Filters. status and exit_code reuse the sort indexes above.
CREATE INDEX idx_runs_live_end_reason ON runs(end_reason) WHERE deleted_at IS NULL;
CREATE INDEX idx_runs_live_triggered_by ON runs(triggered_by) WHERE deleted_at IS NULL;
CREATE INDEX idx_runs_live_failures ON runs(created_at) WHERE deleted_at IS NULL AND is_failure = 1;
CREATE INDEX idx_runs_live_retries ON runs(created_at) WHERE deleted_at IS NULL AND retry_attempt > 0;
