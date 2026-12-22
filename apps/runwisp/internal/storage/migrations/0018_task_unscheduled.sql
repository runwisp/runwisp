-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- 1 while the task's ticks are not RunWisp's to fire (a system cron holds it,
-- or it has no schedule). Persisted so that when the task becomes schedulable
-- across a restart, missed-tick catch-up starts from that boot instead of
-- counting the ticks cron ran.
ALTER TABLE task_registrations ADD COLUMN unscheduled BOOLEAN NOT NULL DEFAULT 0;
