-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: UpsertUsageChunk :exec
INSERT INTO run_usage_chunks (run_id, seq, start_ms, data)
VALUES (?, ?, ?, ?)
ON CONFLICT (run_id, seq) DO UPDATE SET data = excluded.data;

-- name: ListUsageChunks :many
SELECT run_id, seq, start_ms, data FROM run_usage_chunks
WHERE run_id = ?
ORDER BY seq;

-- name: DeleteUsageChunksByRunIDs :exec
DELETE FROM run_usage_chunks WHERE run_id IN (sqlc.slice('run_ids'));
