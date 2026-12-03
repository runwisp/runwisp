-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- The number of the signal that killed a run's process. NULL when no signal
-- did (the process exited, never ran, or the backend has none) and for older
-- rows. Stored so an execution:update re-sent from a stored run still says
-- which signal ended it.
ALTER TABLE runs ADD COLUMN signal INTEGER;
