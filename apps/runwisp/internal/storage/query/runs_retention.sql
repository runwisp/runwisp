-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: SelectOldRunsByAge :many
-- Only terminal (ended) runs are eligible for retention: a run that is still
-- pending or running must never have its row or live log files removed.
-- ORDER BY created_at ASC so a backlog larger than the retention batch size
-- evicts the oldest runs first, rather than an arbitrary LIMIT slice.
SELECT id FROM runs
WHERE task_name = ? AND created_at < ? AND status = 'ended' AND deleted_at IS NULL AND purge_pending = 0
ORDER BY created_at ASC
LIMIT ?;

-- name: SelectOldRunsByCount :many
-- Count-based retention likewise ranges over ended runs only, so in-flight
-- runs neither count against the cap nor get purged. Skipped runs (see
-- model.IsSkipBucket) and real runs are counted apart, so skips never push
-- real history out. Replies to an agent chat (message IS NOT NULL) don't count
-- at all; see SelectRepliesBefore.
SELECT id FROM runs
WHERE task_name = sqlc.arg(task_name) AND status = 'ended' AND deleted_at IS NULL AND purge_pending = 0
  AND message IS NULL
  AND COALESCE(end_reason IN ('skipped', 'dst_skipped', 'queue_full') AND is_failure = 0, 0) = sqlc.arg(skipped)
ORDER BY created_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: NthNewestRealRunCreatedAt :one
-- When the Nth newest real (not skipped, not a reply) ended run was created:
-- the oldest one keep_runs = N + 1 keeps.
SELECT created_at FROM runs
WHERE task_name = sqlc.arg(task_name) AND status = 'ended' AND deleted_at IS NULL AND purge_pending = 0
  AND message IS NULL
  AND COALESCE(end_reason IN ('skipped', 'dst_skipped', 'queue_full') AND is_failure = 0, 0) = 0
ORDER BY created_at DESC
LIMIT 1 OFFSET sqlc.arg(off);

-- name: SelectSkippedRunsBefore :many
-- Skipped runs older than the oldest kept real run.
SELECT id FROM runs
WHERE task_name = sqlc.arg(task_name) AND status = 'ended' AND deleted_at IS NULL AND purge_pending = 0
  AND COALESCE(end_reason IN ('skipped', 'dst_skipped', 'queue_full') AND is_failure = 0, 0) = 1
  AND created_at < sqlc.arg(before)
ORDER BY created_at ASC
LIMIT sqlc.arg(lim);

-- name: SelectRepliesBefore :many
-- Replies to agent chats older than the oldest kept real run.
SELECT id FROM runs
WHERE task_name = sqlc.arg(task_name) AND status = 'ended' AND deleted_at IS NULL AND purge_pending = 0
  AND message IS NOT NULL AND created_at < sqlc.arg(before)
ORDER BY created_at ASC
LIMIT sqlc.arg(lim);

-- name: ListPendingRetentionDeletes :many
SELECT id, task_name, created_at FROM runs
WHERE purge_pending = 1 AND deleted_at IS NULL;

-- name: ClaimRetentionDeletes :many
UPDATE runs SET purge_pending = 1
WHERE deleted_at IS NULL AND purge_pending = 0 AND status = 'ended'
  AND id IN (sqlc.slice('ids'))
RETURNING id, task_name, created_at;
