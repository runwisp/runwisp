-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- A run's CPU and memory history, encoded as internal/procstat/series.go
-- describes. A chunk is rewritten in place as it grows, up to about 3.9 KB, then
-- the next seq begins. Kept a rowid table on purpose: its leaf pages hold nearly
-- a whole page per row, while a WITHOUT ROWID table would move most of each blob
-- to overflow pages.
CREATE TABLE run_usage_chunks (
    run_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    start_ms INTEGER NOT NULL,
    data BLOB NOT NULL,
    UNIQUE (run_id, seq)
);
