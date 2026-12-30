-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- name: InsertStationUsage :exec
INSERT INTO station_usage (start_ms, data) VALUES (?, ?);

-- name: NextStationUsage :one
SELECT id, data FROM station_usage ORDER BY id LIMIT 1;

-- name: DeleteStationUsage :exec
DELETE FROM station_usage WHERE id = ?;

-- name: DeleteStationUsageBefore :exec
DELETE FROM station_usage WHERE start_ms < ?;

-- name: DeleteAllStationUsage :exec
DELETE FROM station_usage;
