-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- A skipped run (skipped, dst_skipped or queue_full, not a failure) carries the
-- id of the first run of its streak: the consecutive skipped runs of its task.
-- Real runs leave it NULL. The list API groups a streak into one entry.
ALTER TABLE runs ADD COLUMN streak_id TEXT;
-- Why the app skipped the run, as the SDK reported it. NULL for daemon skips.
ALTER TABLE runs ADD COLUMN skip_reason TEXT;
CREATE INDEX idx_runs_streak ON runs(task_name, streak_id) WHERE streak_id IS NOT NULL;

-- Backfill: number each task's runs by how many real runs came before them,
-- so consecutive skipped runs share a number, then name each streak by its
-- first (smallest ULID) run. The skip set is a frozen snapshot of
-- model.IsSkipBucket at the time of writing.
WITH ordered AS (
    SELECT id, task_name,
        COALESCE(status = 'ended' AND end_reason IN ('skipped', 'dst_skipped', 'queue_full') AND is_failure = 0, 0) AS skip
    FROM runs
),
islands AS (
    SELECT id, task_name, skip,
        SUM(1 - skip) OVER (PARTITION BY task_name ORDER BY id ROWS UNBOUNDED PRECEDING) AS island
    FROM ordered
),
streaks AS (
    SELECT id, MIN(id) OVER (PARTITION BY task_name, island) AS streak
    FROM islands WHERE skip = 1
)
UPDATE runs SET streak_id = (SELECT streak FROM streaks WHERE streaks.id = runs.id)
WHERE id IN (SELECT id FROM streaks);
