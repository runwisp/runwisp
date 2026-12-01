-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: CreateRun :exec
INSERT INTO runs (id, execution_id, task_name, status, end_reason,
  exit_code, started_at, ended_at, triggered_by, created_at, retry_attempt,
  retry_of_run_id, instance_index, params_json, is_failure, peak_memory_bytes,
  cpu_time_ms, stdout_lines, stderr_lines, streak_id, skip_reason)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateRun :execrows
UPDATE runs SET execution_id = ?, task_name = ?, status = ?,
  end_reason = ?, exit_code = ?, started_at = ?, ended_at = ?, triggered_by = ?,
  created_at = ?, retry_attempt = ?, retry_of_run_id = ?, instance_index = ?,
  params_json = ?, is_failure = ?, peak_memory_bytes = ?, cpu_time_ms = ?,
  stdout_lines = ?, stderr_lines = ?, pgid = ?, process_start = ?,
  streak_id = ?, skip_reason = ?
WHERE id = ?;

-- name: GetRun :one
SELECT * FROM runs WHERE id = ? AND deleted_at IS NULL LIMIT 1;

-- name: GetLastRun :one
-- The newest run of a task that started or failed: a missed run counts when
-- it is classed as a failure, but pending and skipped rows never mask the
-- state of the run before them.
SELECT * FROM runs
WHERE task_name = ? AND deleted_at IS NULL
  AND (started_at IS NOT NULL OR is_failure = 1)
ORDER BY COALESCE(started_at, created_at) DESC, id DESC
LIMIT 1;

-- name: PreviousRunIsFailure :one
-- The failure bit of the task's newest ended run other than the given one,
-- counted the way GetLastRun counts: a missed run only when it is a failure.
SELECT is_failure FROM runs
WHERE task_name = ? AND id != ? AND deleted_at IS NULL AND status = 'ended'
  AND (started_at IS NOT NULL OR is_failure = 1)
ORDER BY COALESCE(started_at, created_at) DESC, id DESC
LIMIT 1;

-- name: GetRunByExecutionID :one
SELECT * FROM runs WHERE execution_id = ? AND deleted_at IS NULL LIMIT 1;

-- name: CountRunsFiltered :one
SELECT COUNT(*) FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))));

-- name: QueryRunsCreatedAtDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY created_at DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsCreatedAtAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY created_at ASC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsStartAtDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY COALESCE(started_at, created_at) DESC, created_at DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsStartAtAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY COALESCE(started_at, created_at) ASC, created_at ASC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsTaskNameDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY task_name DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsTaskNameAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY task_name ASC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsStatusDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY status DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsStatusAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY status ASC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsExitCodeDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY exit_code DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsExitCodeAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY exit_code ASC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsDurationDesc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY (COALESCE(julianday(ended_at) - julianday(started_at), 0)) DESC, id DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: QueryRunsDurationAsc :many
SELECT * FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Collapsed lists show a skip streak once, as its newest run that matches the filters.
  AND (sqlc.arg(collapse_skips) IS NULL OR streak_id IS NULL OR id = (
    SELECT MAX(r2.id) FROM runs r2 WHERE r2.task_name = runs.task_name AND r2.streak_id = runs.streak_id
      AND r2.deleted_at IS NULL
    AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
           OR instr(sqlc.arg(status_set), '|' || r2.status || '|') > 0
           OR (r2.end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || r2.end_reason || '|') > 0)
           OR (sqlc.arg(match_failure) = 1 AND r2.is_failure = 1))
      AND (sqlc.arg(created_after) IS NULL OR r2.created_at >= sqlc.arg(created_after))
      AND (sqlc.arg(created_before) IS NULL OR r2.created_at <= sqlc.arg(created_before))
      AND (sqlc.arg(triggered_by_filter) IS NULL OR r2.triggered_by = sqlc.arg(triggered_by_filter))
      AND (sqlc.arg(exit_code_min) IS NULL OR r2.exit_code >= sqlc.arg(exit_code_min))
      AND (sqlc.arg(exit_code_max) IS NULL OR r2.exit_code <= sqlc.arg(exit_code_max))
      AND (sqlc.arg(retries_only) IS NULL OR r2.retry_attempt > 0)
      AND (sqlc.arg(task_name_filter) IS NULL OR r2.task_name = sqlc.arg(task_name_filter))
      AND (sqlc.arg(streak_filter) IS NULL OR r2.streak_id = sqlc.arg(streak_filter))
      AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(r2.task_name), sqlc.arg(search_term)) > 0 OR instr(lower(r2.id), sqlc.arg(search_term)) > 0))))
ORDER BY (COALESCE(julianday(ended_at) - julianday(started_at), 0)) ASC, id DESC LIMIT sqlc.arg(rows_limit) OFFSET sqlc.arg(rows_offset);

-- name: SummarizeSkipStreaks :many
-- How many runs of each listed streak match the filters, and when the first
-- and last of them were created: what a collapsed list shows for a streak.
SELECT streak_id, COUNT(*) AS run_count, CAST(MIN(created_at) AS TEXT) AS first_at, CAST(MAX(created_at) AS TEXT) AS last_at
FROM runs WHERE deleted_at IS NULL
  AND ((sqlc.arg(status_set) IS NULL AND sqlc.arg(match_failure) = 0)
       OR instr(sqlc.arg(status_set), '|' || status || '|') > 0
       OR (end_reason IS NOT NULL AND instr(sqlc.arg(status_set), '|' || end_reason || '|') > 0)
       OR (sqlc.arg(match_failure) = 1 AND is_failure = 1))
  AND (sqlc.arg(created_after) IS NULL OR created_at >= sqlc.arg(created_after))
  AND (sqlc.arg(created_before) IS NULL OR created_at <= sqlc.arg(created_before))
  AND (sqlc.arg(triggered_by_filter) IS NULL OR triggered_by = sqlc.arg(triggered_by_filter))
  AND (sqlc.arg(exit_code_min) IS NULL OR exit_code >= sqlc.arg(exit_code_min))
  AND (sqlc.arg(exit_code_max) IS NULL OR exit_code <= sqlc.arg(exit_code_max))
  AND (sqlc.arg(retries_only) IS NULL OR retry_attempt > 0)
  AND (sqlc.arg(task_name_filter) IS NULL OR task_name = sqlc.arg(task_name_filter))
  AND (sqlc.arg(streak_filter) IS NULL OR streak_id = sqlc.arg(streak_filter))
  AND (sqlc.arg(search_filter) IS NULL OR (instr(lower(task_name), sqlc.arg(search_term)) > 0 OR instr(lower(id), sqlc.arg(search_term)) > 0))
  -- Last: sqlc expands the slice into plain ?, which must follow the numbered params.
  AND streak_id IN (sqlc.slice('streak_ids'))
GROUP BY streak_id;

-- name: GetRunSummary :one
-- 'missed' is counted on its own and deliberately excluded from 'failed':
-- a missed run never executed, so folding it into the execution-failure
-- count (and last_failure timestamp) would skew failure metrics.
-- 'failed' and last_failure read the persisted is_failure bit (each run's
-- `failures` policy, resolved at termination) rather than a hardcoded end_reason
-- set, so this metric can never drift from the rest of the failure readouts.
SELECT
  CAST(COUNT(*) AS INTEGER) AS total,
  CAST(COALESCE(SUM(CASE WHEN end_reason = 'succeeded' THEN 1 ELSE 0 END), 0) AS INTEGER) AS success,
  CAST(COALESCE(SUM(CASE WHEN is_failure = 1 AND end_reason != 'missed'
                         THEN 1 ELSE 0 END), 0) AS INTEGER) AS failed,
  CAST(COALESCE(SUM(CASE WHEN end_reason = 'missed' THEN 1 ELSE 0 END), 0) AS INTEGER) AS missed,
  (SELECT ended_at FROM runs
   WHERE is_failure = 1 AND end_reason != 'missed'
     AND deleted_at IS NULL
   ORDER BY ended_at DESC LIMIT 1) AS ended_at
FROM runs WHERE deleted_at IS NULL;

-- name: GetRunningRuns :many
SELECT * FROM runs WHERE status = 'running' AND ended_at IS NULL AND deleted_at IS NULL;

-- name: MarkCrashedRuns :execrows
-- Boot-time crash recovery marks these orphans is_failure=1 using the default
-- classification: a task that demoted 'crashed' from its `failures` would
-- mis-tag its own boot-marked orphans, but that combination is exotic and the
-- alternative (loading every task's policy in the recovery path) is not worth it.
UPDATE runs SET status = 'ended', end_reason = 'crashed', ended_at = ?, exit_code = -2, is_failure = 1
WHERE status = 'running' AND ended_at IS NULL AND deleted_at IS NULL;

-- name: GetPendingRuns :many
SELECT * FROM runs WHERE status = 'pending' AND deleted_at IS NULL
ORDER BY created_at ASC;

-- name: DeleteRunsByIDs :exec
DELETE FROM runs WHERE id IN (sqlc.slice('ids'));

-- name: ListLogSearchRuns :many
-- Keep SQLite's stored timestamp as the cursor key, including its original
-- precision and offset. A NULL key starts at a BLOB, which sorts above text.
SELECT id, task_name, created_at, CAST(created_at AS TEXT) AS creation_key
FROM runs
WHERE task_name = sqlc.arg(task_name) AND deleted_at IS NULL
  AND (created_at, id) <= (COALESCE(CAST(sqlc.narg(creation_key) AS TEXT), X'FF'), CAST(sqlc.arg(boundary_id) AS TEXT))
  AND (CAST(sqlc.arg(include_boundary) AS INTEGER) = 1 OR id != sqlc.arg(boundary_id))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg(rows_limit);
