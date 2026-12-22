-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: ClaimExpiredSoftDeletes :many
-- Claim and select in one write. A restore that commits first clears
-- deleted_at; a purge that claims first owns cleanup across retries.
UPDATE runs SET purge_pending = 1
WHERE deleted_at IS NOT NULL AND (purge_pending = 1 OR deleted_at <= ?)
RETURNING id, task_name, created_at;

-- name: SoftDeleteRunsByIDs :many
UPDATE runs SET deleted_at = sqlc.arg(deleted_at)
WHERE deleted_at IS NULL AND purge_pending = 0
  AND status = sqlc.arg(status_phase)
  AND id IN (sqlc.slice('ids'))
RETURNING id, task_name, created_at;

-- name: SoftDeleteRunsByFilter :many
UPDATE runs SET deleted_at = sqlc.arg(deleted_at)
WHERE deleted_at IS NULL AND purge_pending = 0
  AND status = sqlc.arg(status_phase)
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
  AND id NOT IN (sqlc.slice('except_ids'))
RETURNING id, task_name, created_at;

-- name: RestoreRunsByIDs :many
UPDATE runs SET deleted_at = NULL
WHERE deleted_at IS NOT NULL AND purge_pending = 0
  AND id IN (sqlc.slice('ids'))
RETURNING id, execution_id, task_name, status, end_reason, exit_code,
  started_at, ended_at, triggered_by, created_at, retry_attempt, retry_of_run_id,
  instance_index, params_json, deleted_at, is_failure, peak_memory_bytes,
  cpu_time_ms, stdout_lines, stderr_lines, pgid, process_start, purge_pending,
  streak_id, skip_reason, signal, chat_id, agent_session, message, waiting_since;

-- name: RestoreRunsByFilter :many
UPDATE runs SET deleted_at = NULL
WHERE deleted_at IS NOT NULL AND purge_pending = 0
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
  AND id NOT IN (sqlc.slice('except_ids'))
RETURNING id, execution_id, task_name, status, end_reason, exit_code,
  started_at, ended_at, triggered_by, created_at, retry_attempt, retry_of_run_id,
  instance_index, params_json, deleted_at, is_failure, peak_memory_bytes,
  cpu_time_ms, stdout_lines, stderr_lines, pgid, process_start, purge_pending,
  streak_id, skip_reason, signal, chat_id, agent_session, message, waiting_since;

-- name: ResolveSelectorIDsByIDs :many
-- Slice must come AFTER scalar args. sqlc emits `?N` for named scalars and
-- positional `?` for slices; it appends scalar params to queryParams first,
-- then expands the slice. Putting `id IN (?, ?...)` first would shift the
-- `?N` positions, so the slice is placed at the end.
SELECT id, task_name, created_at FROM runs
WHERE deleted_at IS NULL
  AND (sqlc.arg(bulk_status_filter) IS NULL OR status = sqlc.arg(bulk_status_filter))
  AND id IN (sqlc.slice('ids'));

-- name: ResolveSelectorIDsByFilter :many
SELECT id, task_name, created_at FROM runs
WHERE deleted_at IS NULL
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
  AND (sqlc.arg(bulk_status_filter) IS NULL OR status = sqlc.arg(bulk_status_filter))
  AND id NOT IN (sqlc.slice('except_ids'));
