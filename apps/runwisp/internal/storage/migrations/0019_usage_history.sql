-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- The machine history: CPU and memory of the machine, of RunWisp and of each
-- task, in the chunks internal/procstat/series.go describes, once per bucket
-- length (internal/procstat/history.go). Each length expires on its own. The
-- unique key leads with the length and start, the way it is read and expired.
-- A rowid table, like run_usage_chunks.
CREATE TABLE usage_history (
    series TEXT NOT NULL,
    interval_s INTEGER NOT NULL,
    start_ms INTEGER NOT NULL,
    data BLOB NOT NULL,
    UNIQUE (interval_s, start_ms, series)
);
