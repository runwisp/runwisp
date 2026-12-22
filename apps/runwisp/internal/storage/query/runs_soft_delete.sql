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

-- name: RestoreRunsByIDs :many
UPDATE runs SET deleted_at = NULL
WHERE deleted_at IS NOT NULL AND purge_pending = 0
  AND id IN (sqlc.slice('ids'))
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
