// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import {
    activityHours,
    activityWindowStart,
    successPercent,
    sumActivity,
    taskHealth,
    taskHealthSlices,
} from "./overview-activity.js";
import { makeRun } from "../../../../test/fixtures";

describe("activityWindowStart", () => {
    it("starts on the local hour, hours-1 before the current one", () => {
        const start = activityWindowStart(new Date(2026, 11, 4, 14, 37, 12), 24);
        expect(start).toEqual(new Date(2026, 11, 3, 15, 0, 0));
    });
});

describe("activityHours", () => {
    it("dates each bucket an hour after the last and totals it", () => {
        const hours = activityHours({
            since: "2026-12-04T10:00:00Z",
            buckets: [
                { succeeded: 2, failed: 1, other: 0 },
                { succeeded: 0, failed: 0, other: 3 },
            ],
        });
        expect(hours.map((h) => h.start.toISOString())).toEqual([
            "2026-12-04T10:00:00.000Z",
            "2026-12-04T11:00:00.000Z",
        ]);
        expect(hours.map((h) => h.total)).toEqual([3, 3]);
        expect(sumActivity(hours)).toEqual({ succeeded: 2, failed: 1, other: 3 });
    });
});

describe("successPercent", () => {
    it("ignores runs that neither succeeded nor failed, and rounds down", () => {
        expect(successPercent({ succeeded: 199, failed: 1, other: 50 })).toBe(99);
        expect(successPercent({ succeeded: 0, failed: 0, other: 4 })).toBeUndefined();
    });
});

describe("taskHealth", () => {
    it("puts every task in one group, so the numbers add up", () => {
        const failed = makeRun("r", { status: "ended", isFailure: true });
        const health = taskHealth([
            { attention: undefined, state: "scheduled" },
            { attention: failed, state: "scheduled" },
            { attention: undefined, state: "paused" },
            { attention: undefined, state: "stopped" },
            // Paused after it failed: the failure is what needs a look.
            { attention: failed, state: "paused" },
        ]);
        expect(health).toEqual({ healthy: 1, attention: 2, idle: 2 });
        expect(taskHealthSlices(health).map((slice) => slice.value)).toEqual([1, 2, 2]);
    });
});
