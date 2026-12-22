-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: EnsureTaskRegistered :execrows
-- A new row may start paused (autostart = false). An existing row is left
-- untouched, so 0 rows affected means the task was already registered.
INSERT OR IGNORE INTO task_registrations (task_name, first_seen_at, paused_at)
VALUES (?, ?, ?);

-- name: AdvanceTaskRegistrationAnchor :exec
-- Moves the catch-up anchor of a task marked unscheduled to the moment it
-- became schedulable again. The pause state is untouched. A no-op for a task
-- that was schedulable all along.
UPDATE task_registrations
SET first_seen_at = sqlc.arg(first_seen_at), unscheduled = 0
WHERE task_name = sqlc.arg(task_name) AND unscheduled = 1;

-- name: MarkTaskUnscheduled :exec
UPDATE task_registrations SET unscheduled = 1 WHERE task_name = ?;

-- name: GetTaskRegistration :one
SELECT * FROM task_registrations WHERE task_name = ?;

-- name: PauseTaskSchedule :exec
-- Upsert: the registration row normally exists, but a failed registration
-- write must not make a pause silently disappear. An already-paused task keeps
-- its original paused_at.
INSERT INTO task_registrations (task_name, first_seen_at, paused_at)
VALUES (sqlc.arg(task_name), sqlc.arg(paused_at), sqlc.arg(paused_at))
ON CONFLICT(task_name) DO UPDATE SET paused_at = COALESCE(task_registrations.paused_at, excluded.paused_at);

-- name: ResumeTaskSchedule :exec
UPDATE task_registrations SET paused_at = NULL, resumed_at = sqlc.arg(resumed_at)
WHERE task_name = sqlc.arg(task_name) AND paused_at IS NOT NULL;

-- name: ListPausedTaskSchedules :many
SELECT task_name, paused_at FROM task_registrations WHERE paused_at IS NOT NULL;

-- name: BumpTaskLastRun :exec
-- Only moves forward: a backdated row (a missed tick, a jittered run) must not
-- pull the anchor back behind a run already recorded.
UPDATE task_registrations SET last_run_at = sqlc.arg(created_at)
WHERE task_name = sqlc.arg(task_name)
  AND (last_run_at IS NULL OR last_run_at < sqlc.arg(created_at));

-- name: DeleteTaskRegistrationsExcept :exec
-- Forgets every task that left the config (first-seen time, last run, pause),
-- so one that comes back starts fresh. Its runs are kept.
DELETE FROM task_registrations WHERE task_name NOT IN (sqlc.slice('keep'));
