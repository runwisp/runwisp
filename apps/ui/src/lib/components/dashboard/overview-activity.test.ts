// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import {
    activityHours,
    activityWindowStart,
    successPercent,
    sumActivity,
    taskHealthSlices,
} from "./overview-activity.js";
import type { Run } from "@runwisp/common";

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

describe("taskHealthSlices", () => {
    it("counts only failing tasks as needing attention, like the number beside the ring", () => {
        const failed: Run = {
            id: "r",
            taskName: "t",
            createdAt: "2026-01-01T00:00:00Z",
            status: "ended",
            triggeredBy: "cron",
            exitCode: 1,
            instanceIndex: 0,
            retryAttempt: 0,
            isFailure: true,
        };
        const tasks = [undefined, undefined, failed, undefined].map((lastFailure) => ({
            lastFailure,
        }));
        expect(taskHealthSlices(tasks).map((s) => s.value)).toEqual([3, 1]);
    });
});
