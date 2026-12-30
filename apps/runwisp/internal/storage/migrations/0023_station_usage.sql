-- SPDX-FileCopyrightText: PoppyCake, s.r.o.
-- SPDX-License-Identifier: GPL-3.0-or-later

-- Reports of what every task used (model.UsageReport as JSON) that the station
-- hasn't got yet. Each is deleted once it has, so the table is usually empty.
CREATE TABLE station_usage (
    id INTEGER PRIMARY KEY,
    start_ms INTEGER NOT NULL,
    data TEXT NOT NULL
);
