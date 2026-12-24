-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- When a failed run is to be tried again; NULL once that is settled. A daemon
-- that boots with one set still owes the task its retry. NULL for older rows.
ALTER TABLE runs ADD COLUMN retry_at DATETIME;
CREATE INDEX idx_runs_retry_at ON runs (retry_at) WHERE retry_at IS NOT NULL;
