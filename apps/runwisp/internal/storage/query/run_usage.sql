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

-- name: UpsertUsageHistory :exec
INSERT INTO usage_history (series, interval_s, start_ms, seq, data)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (interval_s, start_ms, series, seq) DO UPDATE SET data = excluded.data;

-- name: ListUsageHistory :many
SELECT series, start_ms, seq, data FROM usage_history
WHERE interval_s = ? AND start_ms >= ? AND start_ms < ?;

-- name: DeleteUsageHistoryBefore :exec
DELETE FROM usage_history WHERE interval_s = ? AND start_ms < ?;
