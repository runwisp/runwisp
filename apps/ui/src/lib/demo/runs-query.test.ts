// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import type { Run } from "@runwisp/common";
import { listRuns, runActivity, runSummary, selectRuns } from "./runs-query";
import { shiftDates } from "./snapshot";

function run(id: string, over: Partial<Run> = {}): Run {
    return {
        id,
        taskName: "backup",
        status: "ended",
        isFailure: false,
        exitCode: 0,
        triggeredBy: "cron",
        createdAt: `2026-01-01T00:0${id}:00Z`,
        retryAttempt: 0,
        instanceIndex: 0,
        ...over,
    };
}

const runs = [
    run("1", { endReason: "succeeded" }),
    run("2", { endReason: "failed", isFailure: true, exitCode: 1 }),
    run("3", { taskName: "web", status: "running" }),
    run("4", { endReason: "skipped", streakId: "s" }),
    run("5", { endReason: "skipped", streakId: "s" }),
];
const ids = (list: Run[]) => list.map((r) => r.id);

describe("demo runs query", () => {
    it("filters, sorts and pages like the daemon", () => {
        expect(ids(listRuns(runs, new URLSearchParams()).items)).toEqual(["5", "4", "3", "2", "1"]);
        expect(ids(listRuns(runs, new URLSearchParams("status=running,failure")).items)).toEqual([
            "3",
            "2",
        ]);
        expect(ids(listRuns(runs, new URLSearchParams("taskName=web")).items)).toEqual(["3"]);
        const page = listRuns(runs, new URLSearchParams("sortDirection=asc&limit=2&offset=1"));
        expect([ids(page.items), page.total]).toEqual([["2", "3"], 5]);
    });

    it("lists a skip streak once, as its newest run", () => {
        const { items, total } = listRuns(runs, new URLSearchParams("collapseSkips=true"));
        expect(total).toBe(4);
        expect(items[0]?.skipStreak?.count).toBe(2);
    });

    it("selects by ids or by filter minus exceptions", () => {
        expect(ids(selectRuns(runs, { ids: ["1", "9"] }))).toEqual(["1"]);
        const picked = selectRuns(runs, {
            matchAll: true,
            filter: { taskName: "backup" },
            exceptIds: ["1"],
        });
        expect(ids(picked)).toEqual(["2", "4", "5"]);
    });

    it("summarises outcomes", () => {
        expect(runSummary(runs)).toMatchObject({ total: 5, success: 1, failed: 1, missed: 0 });
        const activity = runActivity(runs, new Date("2026-01-01T00:00:00Z"), 2);
        expect(activity.buckets).toEqual([
            { succeeded: 1, failed: 1, other: 3 },
            { succeeded: 0, failed: 0, other: 0 },
        ]);
    });

    it("shifts every timestamp in a snapshot", () => {
        expect(shiftDates({ a: ["2026-01-01T00:00:00Z", "x"], n: 1 }, 60_000)).toEqual({
            a: ["2026-01-01T00:01:00.000Z", "x"],
            n: 1,
        });
    });
});
