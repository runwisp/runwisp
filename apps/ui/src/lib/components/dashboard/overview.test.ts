// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import type { Run, Task } from "@runwisp/common";
import {
    attentionNotifications,
    buildTaskOverviews,
    countTaskOverviews,
    filterTaskOverviews,
    inTaskGroup,
    listTaskGroups,
    sortRunsByStartDesc,
    type TaskOverview,
} from "./overview";
import { taskHealth } from "./overview-activity";
import { makeTask } from "../../../../test/fixtures";

function makeRun(taskName: string, overrides: Partial<Run> = {}): Run {
    return {
        id: `run-${taskName}`,
        taskName: taskName,
        createdAt: new Date().toISOString(),
        status: "ended",
        triggeredBy: "cron",
        exitCode: 0,
        instanceIndex: 0,
        retryAttempt: 0,
        isFailure: false,
        ...overrides,
    };
}

function makeOverview(
    name: string,
    state: TaskOverview["state"],
    opts: Partial<TaskOverview> = {},
): TaskOverview {
    return {
        task: makeTask(name),
        lastRun: undefined,
        lastStatus: undefined,
        attention: state === "attention" ? makeRun(name, { isFailure: true }) : undefined,
        state,
        nextRunMs: state === "scheduled" ? Date.now() + 3600000 : undefined,
        isApiOnly: state === "manual",
        ...opts,
    };
}

// ─── buildTaskOverviews ───────────────────────────────────────────────────────

describe("buildTaskOverviews", () => {
    it("returns idle state when no runs and no schedule", () => {
        const tasks = [makeTask("backup-db")];
        const result = buildTaskOverviews(tasks, [], []);
        expect(result).toHaveLength(1);
        expect(result.at(0)?.state).toBe("idle");
        expect(result.at(0)?.lastRun).toBeUndefined();
    });

    it("sets running state when there is an active run", () => {
        const tasks = [makeTask("backup-db")];
        const run = makeRun("backup-db", {
            status: "running",
            startedAt: new Date().toISOString(),
        });
        const result = buildTaskOverviews(tasks, [], [run]);
        expect(result.at(0)?.state).toBe("running");
        expect(result.at(0)?.lastRun).toBeDefined();
    });

    it("sets attention state when last run was failed", () => {
        const tasks = [makeTask("backup-db")];
        const run = makeRun("backup-db", { status: "ended", endReason: "failed", isFailure: true });
        const result = buildTaskOverviews(tasks, [run], []);
        expect(result.at(0)?.state).toBe("attention");
    });

    it("sets attention state for crashed", () => {
        const tasks = [makeTask("backup-db")];
        const run = makeRun("backup-db", {
            status: "ended",
            endReason: "crashed",
            isFailure: true,
        });
        const result = buildTaskOverviews(tasks, [run], []);
        expect(result.at(0)?.state).toBe("attention");
    });

    it("sets scheduled state when nextRunAt is set", () => {
        const nextRun = new Date(Date.now() + 3600000).toISOString();
        const tasks = [makeTask("cron-job", { nextRunAt: nextRun })];
        const result = buildTaskOverviews(tasks, [], []);
        expect(result.at(0)?.state).toBe("scheduled");
        expect(result.at(0)?.nextRunMs).toBeDefined();
    });

    it("sets stopped state for an operator-stopped service, not idle", () => {
        const tasks = [
            makeTask("web", { kind: "service", manualTrigger: true, serviceStopped: true }),
            makeTask("api", { kind: "service", manualTrigger: true }),
        ];
        const [stopped, running] = buildTaskOverviews(tasks, [], []);
        expect(stopped?.state).toBe("stopped");
        expect(running?.state).toBe("idle");
    });

    it("sets paused state for a paused cron task, which is neither scheduled nor manual", () => {
        const tasks = [
            makeTask("nightly", {
                cron: "0 3 * * *",
                manualTrigger: true,
                pausedAt: "2026-09-29T14:00:00Z",
            }),
        ];
        const [overview] = buildTaskOverviews(tasks, [], []);
        expect(overview?.state).toBe("paused");
        expect(overview?.isApiOnly).toBe(false);
        expect(overview && countTaskOverviews([overview])).toMatchObject({
            scheduled: 0,
            manual: 0,
        });
    });

    it("attention takes priority over paused (a failure stays visible)", () => {
        const tasks = [
            makeTask("nightly", {
                cron: "0 3 * * *",
                manualTrigger: true,
                pausedAt: "2026-09-29T14:00:00Z",
            }),
        ];
        const failedRun = makeRun("nightly", { endReason: "failed", isFailure: true });
        const result = buildTaskOverviews(tasks, [failedRun], []);
        expect(result.at(0)?.state).toBe("attention");
    });

    it("sets manual state when manualTrigger is true and no schedule", () => {
        const tasks = [makeTask("trigger-only", { manualTrigger: true })];
        const result = buildTaskOverviews(tasks, [], []);
        expect(result.at(0)?.state).toBe("manual");
        expect(result.at(0)?.isApiOnly).toBe(true);
    });

    it("running state takes priority over attention (active run wins)", () => {
        const tasks = [makeTask("backup-db")];
        const failedRun = makeRun("backup-db", {
            status: "ended",
            endReason: "failed",
            isFailure: true,
        });
        const activeRun = makeRun("backup-db", {
            status: "running",
            startedAt: new Date().toISOString(),
        });
        const result = buildTaskOverviews(tasks, [failedRun], [activeRun]);
        expect(result.at(0)?.state).toBe("running");
    });

    it("falls back to the task's lastRun when it is older than the recent-runs window", () => {
        const last = makeRun("nightly", {
            id: "older",
            startedAt: "2024-06-01T00:00:00Z",
            endReason: "failed",
            isFailure: true,
            exitCode: 2,
        });
        const [overview] = buildTaskOverviews(
            [makeTask("nightly", { lastRun: last, lastEndedRun: last })],
            [],
            [],
        );
        expect(overview?.lastRun?.id).toBe("older");
        expect(overview?.lastStatus).toBe("failed");
        expect(overview?.state).toBe("attention");
    });

    it("treats the task's running lastRun as running when the running-runs window omits it", () => {
        const running = makeRun("slow", {
            status: "running",
            startedAt: "2024-06-01T00:00:00Z",
        });
        const [overview] = buildTaskOverviews([makeTask("slow", { lastRun: running })], [], []);
        expect(overview?.state).toBe("running");
        expect(overview?.lastStatus).toBe("running");
    });

    it("prefers most recent run by timestamp when multiple runs for same task", () => {
        const tasks = [makeTask("backup-db")];
        const older = makeRun("backup-db", {
            id: "r-old",
            createdAt: "2024-01-01T00:00:00Z",
            status: "ended",
            endReason: "succeeded",
        });
        const newer = makeRun("backup-db", {
            id: "r-new",
            createdAt: "2024-06-01T00:00:00Z",
            status: "ended",
            endReason: "failed",
            isFailure: true,
        });
        const result = buildTaskOverviews(tasks, [older, newer], []);
        expect(result.at(0)?.lastRun?.id).toBe("r-new");
        expect(result.at(0)?.state).toBe("attention");
    });
});

// ─── countTaskOverviews ───────────────────────────────────────────────────────

describe("countTaskOverviews", () => {
    it("returns zero counts for empty list", () => {
        const counts = countTaskOverviews([]);
        expect(counts.all).toBe(0);
        expect(counts.attention).toBe(0);
    });

    it("counts manual tasks (api-only, no schedule)", () => {
        const task = makeTask("api-task", { manualTrigger: true });
        const overviews = buildTaskOverviews([task], [], []);
        const counts = countTaskOverviews(overviews);
        expect(counts.manual).toBe(1);
        expect(counts.scheduled).toBe(0);
    });
});

// ─── filterTaskOverviews ──────────────────────────────────────────────────────

describe("filterTaskOverviews", () => {
    it("returns all tasks for 'all' filter with empty search", () => {
        const overviews = [makeOverview("a", "running"), makeOverview("b", "idle")];
        const result = filterTaskOverviews(overviews, "", "all", "attention");
        expect(result).toHaveLength(2);
    });

    it("filters by running state", () => {
        const overviews = [makeOverview("a", "running"), makeOverview("b", "idle")];
        const result = filterTaskOverviews(overviews, "", "running", "attention");
        expect(result).toHaveLength(1);
        expect(result.at(0)?.task.name).toBe("a");
    });

    it("filters by attention state", () => {
        const overviews = [makeOverview("a", "attention"), makeOverview("b", "idle")];
        const result = filterTaskOverviews(overviews, "", "attention", "attention");
        expect(result).toHaveLength(1);
    });

    it("filters by manual state", () => {
        const overviews = [makeOverview("a", "manual"), makeOverview("b", "running")];
        const result = filterTaskOverviews(overviews, "", "manual", "attention");
        expect(result).toHaveLength(1);
    });

    it("filters by scheduled state", () => {
        const overviews = [makeOverview("a", "scheduled"), makeOverview("b", "idle")];
        const result = filterTaskOverviews(overviews, "", "scheduled", "attention");
        expect(result).toHaveLength(1);
    });

    it("applies search query to filter by name", () => {
        const overviews = [
            makeOverview("backup-db", "idle"),
            makeOverview("process-queue", "idle"),
        ];
        const result = filterTaskOverviews(overviews, "backup", "all", "name");
        expect(result).toHaveLength(1);
        expect(result.at(0)?.task.name).toBe("backup-db");
    });

    it("case-insensitive search query", () => {
        const overviews = [makeOverview("Backup-DB", "idle")];
        const result = filterTaskOverviews(overviews, "backup", "all", "name");
        expect(result).toHaveLength(1);
    });

    it("search query with no match returns empty", () => {
        const overviews = [makeOverview("backup-db", "idle")];
        const result = filterTaskOverviews(overviews, "nonexistent", "all", "name");
        expect(result).toHaveLength(0);
    });

    it("sorts by name when sortBy=name", () => {
        const overviews = [makeOverview("z-task", "idle"), makeOverview("a-task", "idle")];
        const result = filterTaskOverviews(overviews, "", "all", "name");
        expect(result.at(0)?.task.name).toBe("a-task");
        expect(result.at(1)?.task.name).toBe("z-task");
    });

    it("sorts by attention state first (default sort)", () => {
        const overviews = [
            makeOverview("idle-task", "idle"),
            makeOverview("att-task", "attention"),
        ];
        const result = filterTaskOverviews(overviews, "", "all", "attention");
        expect(result.at(0)?.task.name).toBe("att-task");
    });

    it("sorts by last_activity when sortBy=last_activity", () => {
        const overviews = [makeOverview("a", "idle"), makeOverview("b", "idle")];
        const result = filterTaskOverviews(overviews, "", "all", "last_activity");
        expect(result).toHaveLength(2);
    });

    it("sorts by next_run when sortBy=next_run", () => {
        const overviews = [makeOverview("a", "idle"), makeOverview("b", "scheduled")];
        const result = filterTaskOverviews(overviews, "", "all", "next_run");
        expect(result).toHaveLength(2);
    });
});

// ─── sortRunsByStartDesc ──────────────────────────────────────────────────────

describe("sortRunsByStartDesc", () => {
    it("sorts runs with startedAt by most recent first", () => {
        const old = makeRun("t", { id: "r-old", startedAt: "2024-01-01T00:00:00Z" });
        const recent = makeRun("t", { id: "r-new", startedAt: "2024-06-01T00:00:00Z" });
        const result = sortRunsByStartDesc([old, recent]);
        expect(result.at(0)?.id).toBe("r-new");
        expect(result.at(1)?.id).toBe("r-old");
    });

    it("sorts runs without startedAt by createdAt", () => {
        const old = makeRun("t", { id: "r-old", createdAt: "2024-01-01T00:00:00Z" });
        const recent = makeRun("t", { id: "r-new", createdAt: "2024-06-01T00:00:00Z" });
        const result = sortRunsByStartDesc([old, recent]);
        expect(result.at(0)?.id).toBe("r-new");
    });

    it("falls back to LOWEST_PRIORITY_TIME when both startedAt and createdAt are invalid", () => {
        // With two bad runs, V8's sort will eventually call compareFn(bad1, bad2) where
        // both left and right have invalid timestamps, triggering LOWEST_PRIORITY_TIME
        // for both leftTime (line 136) and rightTime (line 138).
        const bad1 = makeRun("t", { id: "r-bad1", startedAt: "x", createdAt: "x" });
        const bad2 = makeRun("t", { id: "r-bad2", startedAt: "x", createdAt: "x" });
        const good = makeRun("t", { id: "r-good", startedAt: "2024-06-01T00:00:00Z" });
        const result = sortRunsByStartDesc([good, bad1, bad2]);
        expect(result.at(0)?.id).toBe("r-good");
    });

    it("does not mutate the input array", () => {
        const runs = [makeRun("t", { id: "a" }), makeRun("t", { id: "b" })];
        const original = [...runs];
        sortRunsByStartDesc(runs);
        expect(runs).toEqual(original);
    });
});

// ─── buildTaskOverviews: ?? branches ─────────────────────────────────────────

describe("buildTaskOverviews ?? branches", () => {
    it("running run without startedAt falls back to createdAt; invalid createdAt uses LOWEST_PRIORITY", () => {
        // Two running runs force the sort comparator. V8 calls compareFn(arr[1], arr[0]).
        // badRun at index 0 → V8 calls compareFn(goodRun, badRun):
        //   line 55: goodRun.startedAt=undefined → ?? toTimestamp(goodRun.createdAt) evaluated
        //   line 152: badRun both timestamps invalid → ?? LOWEST_PRIORITY_TIME triggered
        const tasks = [makeTask("t1"), makeTask("t2")];
        const goodRun = makeRun("t1", { createdAt: "2024-06-01T00:00:00Z" });
        const badRun = makeRun("t2", { createdAt: "invalid" }); // both startedAt and createdAt invalid
        const result = buildTaskOverviews(tasks, [], [badRun, goodRun]);
        expect(result.some((r) => r.state === "running")).toBe(true);
    });

    it("recent run with invalid createdAt falls back to LOWEST_PRIORITY for ordering", () => {
        const tasks = [makeTask("t")];
        const bad = makeRun("t", { id: "r-bad", createdAt: "invalid" });
        const good = makeRun("t", {
            id: "r-good",
            createdAt: "2024-06-01T00:00:00Z",
            status: "ended",
            endReason: "succeeded",
        });
        // good at index 0, bad at index 1: V8 calls compareFn(bad, good) so bad is `left`,
        // triggering the ?? LOWEST_PRIORITY_TIME fallback for leftTime (line 152).
        const result = buildTaskOverviews(tasks, [good, bad], []);
        expect(result.at(0)?.lastRun?.id).toBe("r-good");
    });

    it("isApiOnly=true with nextRunMs set → not counted as manual", () => {
        const future = new Date(Date.now() + 3600000).toISOString();
        const tasks = [makeTask("api-cron", { manualTrigger: true, nextRunAt: future })];
        const result = buildTaskOverviews(tasks, [], []);
        // isApiOnly = manualTrigger && !cron = true && !undefined = true; state = "scheduled"
        expect(result.at(0)?.state).toBe("scheduled");
        expect(result.at(0)?.isApiOnly).toBe(true);
        // manual = isApiOnly && nextRunMs === undefined → false since nextRunMs is set
        expect(countTaskOverviews(result).manual).toBe(0);
    });
});

// ─── sort tie-breaking paths ──────────────────────────────────────────────────

describe("filterTaskOverviews sort tie-breaking", () => {
    it("next_run sort: equal nextRunMs falls through to lastActivity tiebreak", () => {
        const shared = Date.now() + 3600000;
        const a = makeOverview("a-task", "scheduled", {
            nextRunMs: shared,
            lastRun: makeRun("a-task", { startedAt: "2024-05-01T00:00:00Z" }),
        });
        const b = makeOverview("b-task", "scheduled", {
            nextRunMs: shared,
            lastRun: makeRun("b-task", { startedAt: "2024-04-01T00:00:00Z" }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "next_run");
        // same nextRunMs → sort by lastActivity desc → a (May) before b (Apr)
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("next_run sort: equal nextRunMs and equal lastActivity falls through to name", () => {
        const shared = Date.now() + 3600000;
        const a = makeOverview("a-task", "scheduled", { nextRunMs: shared });
        const b = makeOverview("b-task", "scheduled", { nextRunMs: shared });
        const result = filterTaskOverviews([b, a], "", "all", "next_run");
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("next_run sort: task with nextRunMs before task without (right undefined)", () => {
        const withNext = makeOverview("z-with", "scheduled", { nextRunMs: Date.now() + 100 });
        const noNext = makeOverview("a-without", "idle", { nextRunMs: undefined });
        const result = filterTaskOverviews([withNext, noNext], "", "all", "next_run");
        // withNext (number) before noNext (undefined) → compareOptionalAscending(number, undefined) → -1
        expect(result.at(0)?.task.name).toBe("z-with");
    });

    it("last_activity sort: equal lastActivity falls through to nextRun tiebreak", () => {
        const sharedTime = "2024-05-01T00:00:00Z";
        const a = makeOverview("a-task", "scheduled", {
            nextRunMs: Date.now() + 1000,
            lastRun: makeRun("a-task", { startedAt: sharedTime }),
        });
        const b = makeOverview("b-task", "scheduled", {
            nextRunMs: Date.now() + 9000,
            lastRun: makeRun("b-task", { startedAt: sharedTime }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "last_activity");
        // equal lastActivity → sort by nextRun asc → a (sooner) before b
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("last_activity sort: equal lastActivity and nextRun falls through to name", () => {
        const sharedTime = "2024-05-01T00:00:00Z";
        const shared = Date.now() + 3600000;
        const a = makeOverview("a-task", "scheduled", {
            nextRunMs: shared,
            lastRun: makeRun("a-task", { startedAt: sharedTime }),
        });
        const b = makeOverview("b-task", "scheduled", {
            nextRunMs: shared,
            lastRun: makeRun("b-task", { startedAt: sharedTime }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "last_activity");
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("attention sort: same state falls through to lastActivity tiebreak", () => {
        const a = makeOverview("a-task", "idle", {
            lastRun: makeRun("a-task", { startedAt: "2024-06-01T00:00:00Z" }),
        });
        const b = makeOverview("b-task", "idle", {
            lastRun: makeRun("b-task", { startedAt: "2024-05-01T00:00:00Z" }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "attention");
        // same state (idle) → sort by lastActivity desc → a (June) before b (May)
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("attention sort: same state and lastActivity falls through to nextRun tiebreak", () => {
        const sharedTime = "2024-05-01T00:00:00Z";
        const a = makeOverview("a-task", "idle", {
            nextRunMs: Date.now() + 1000,
            lastRun: makeRun("a-task", { startedAt: sharedTime }),
        });
        const b = makeOverview("b-task", "idle", {
            nextRunMs: Date.now() + 9000,
            lastRun: makeRun("b-task", { startedAt: sharedTime }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "attention");
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("attention sort: same state, lastActivity, nextRun falls through to name", () => {
        const sharedTime = "2024-05-01T00:00:00Z";
        const shared = Date.now() + 3600000;
        const a = makeOverview("a-task", "idle", {
            nextRunMs: shared,
            lastRun: makeRun("a-task", { startedAt: sharedTime }),
        });
        const b = makeOverview("b-task", "idle", {
            nextRunMs: shared,
            lastRun: makeRun("b-task", { startedAt: sharedTime }),
        });
        const result = filterTaskOverviews([b, a], "", "all", "attention");
        expect(result.at(0)?.task.name).toBe("a-task");
    });

    it("compareOptionalDescending: right undefined → left first (right===undefined branch)", () => {
        // noRun first → V8 sort calls compareFn(withRun, noRun):
        // compareOptionalDescending(timestamp, undefined) hits line 281 (right===undefined).
        const withRun = makeOverview("z-with", "idle", {
            lastRun: makeRun("z-with", { startedAt: "2024-06-01T00:00:00Z" }),
        });
        const noRun = makeOverview("a-without", "idle");
        const result = filterTaskOverviews([noRun, withRun], "", "all", "last_activity");
        expect(result.at(0)?.task.name).toBe("z-with");
    });

    it("compareOptionalDescending: left undefined → right first (left===undefined branch)", () => {
        // withRun first → V8 sort calls compareFn(noRun, withRun):
        // compareOptionalDescending(undefined, timestamp) hits line 278 (left===undefined).
        const withRun = makeOverview("a-with", "idle", {
            lastRun: makeRun("a-with", { startedAt: "2024-06-01T00:00:00Z" }),
        });
        const noRun = makeOverview("z-without", "idle");
        const result = filterTaskOverviews([withRun, noRun], "", "all", "last_activity");
        expect(result.at(0)?.task.name).toBe("a-with");
    });
});

// ─── task groups ──────────────────────────────────────────────────────────────

describe("listTaskGroups", () => {
    it("lists groups in config order with their task counts", () => {
        const overviews = buildTaskOverviews(
            [
                makeTask("b1", { group: "Backups" }),
                makeTask("s1", { group: "Status" }),
                makeTask("b2", { group: "Backups" }),
                makeTask("loose"),
            ],
            [],
            [],
        );
        expect(listTaskGroups(overviews)).toEqual([
            { name: "Backups", count: 2 },
            { name: "Status", count: 1 },
            { name: "Tasks", count: 1 },
        ]);
    });
});

describe("inTaskGroup", () => {
    const overviews = buildTaskOverviews(
        [makeTask("b1", { group: "Backups" }), makeTask("loose")],
        [],
        [],
    );

    it("keeps only the picked group, ungrouped tasks under Tasks", () => {
        expect(inTaskGroup(overviews, "Backups").map((t) => t.task.name)).toEqual(["b1"]);
        expect(inTaskGroup(overviews, "Tasks").map((t) => t.task.name)).toEqual(["loose"]);
    });

    it("keeps everything when no group is picked", () => {
        expect(inTaskGroup(overviews, undefined)).toHaveLength(2);
    });

    it("feeds per-group tab counts", () => {
        const failing = makeRun("b1", { isFailure: true, endReason: "failed", exitCode: 1 });
        const withFailure = buildTaskOverviews(
            [makeTask("b1", { group: "Backups" }), makeTask("loose")],
            [failing],
            [],
        );
        expect(countTaskOverviews(inTaskGroup(withFailure, "Backups")).attention).toBe(1);
        expect(countTaskOverviews(inTaskGroup(withFailure, "Tasks")).attention).toBe(0);
    });
});

describe("buildTaskOverviews attention", () => {
    const failed = makeRun("backup-db", {
        id: "failed",
        startedAt: "2026-01-01T10:00:00Z",
        exitCode: 1,
        isFailure: true,
    });
    const rerun = makeRun("backup-db", {
        id: "rerun",
        status: "running",
        startedAt: "2026-01-01T11:00:00Z",
    });

    it("keeps a task failing while a new run of it is in progress", () => {
        const tasks = [makeTask("backup-db", { lastEndedRun: failed })];
        const [overview] = buildTaskOverviews(tasks, [], [rerun]);
        expect(overview?.state).toBe("running");
        expect(overview?.attention?.id).toBe("failed");
        expect(
            filterTaskOverviews(
                buildTaskOverviews(tasks, [], [rerun]),
                "",
                "attention",
                "attention",
            ),
        ).toHaveLength(1);
    });

    it("does not count a service that's running again as failing", () => {
        const tasks = [makeTask("backup-db", { kind: "service", lastEndedRun: failed })];
        const [overview] = buildTaskOverviews(tasks, [], [rerun]);
        expect(overview?.attention).toBeUndefined();
    });

    describe("a service with instances down", () => {
        type Service = NonNullable<Task["service"]>;
        type Instance = NonNullable<Service["instances"]>[number];
        const slot = (index: number, over: Partial<Instance> = {}): Instance => ({
            index,
            state: "running",
            restartCount: 0,
            startFails: 0,
            ...over,
        });
        const build = (
            state: Service["state"],
            instances: Instance[],
            lastEndedRun: Run | undefined = failed,
        ) => {
            const up = instances.filter((i) => i.state === "running").length;
            const task = makeTask("backup-db", {
                kind: "service",
                instances: instances.length,
                lastEndedRun,
                service: {
                    state,
                    desiredInstances: instances.length,
                    runningInstances: up,
                    instances,
                },
            });
            return buildTaskOverviews([task], [], up > 0 ? [rerun] : []);
        };
        const fatal = { state: "fatal", restartCount: 6, startFails: 6 } as const;

        it("needs attention with 1 of 4 copies up", () => {
            const overviews = build("degraded", [
                slot(0),
                slot(1, fatal),
                slot(2, fatal),
                slot(3, fatal),
            ]);
            expect(overviews[0]?.state).toBe("attention");
            expect(overviews[0]?.attention?.id).toBe("failed");
            expect(taskHealth(overviews)).toEqual({ healthy: 0, attention: 1, idle: 0 });
            expect(filterTaskOverviews(overviews, "", "attention", "attention")).toHaveLength(1);
        });

        it("needs attention when every copy gave up", () => {
            expect(taskHealth(build("fatal", [slot(0, fatal)])).attention).toBe(1);
        });

        it("needs attention without a failed run to show", () => {
            const overviews = build("degraded", [slot(0), slot(1, { state: "stopped" })], rerun);
            expect(overviews[0]?.attention).toBeUndefined();
            expect(taskHealth(overviews).attention).toBe(1);
            expect(countTaskOverviews(overviews).attention).toBe(1);
        });

        it("needs attention while a crashed copy waits for its restart", () => {
            const crashed = slot(1, { state: "restarting", restartCount: 1 });
            expect(taskHealth(build("degraded", [slot(0), crashed])).attention).toBe(1);
        });

        it("stays calm while copies start, also after an operator's restart", () => {
            const starting = slot(1, { state: "restarting" });
            expect(taskHealth(build("degraded", [slot(0), starting])).attention).toBe(0);

            const stopped = makeRun("backup-db", { endReason: "stopped" });
            const restarted = slot(1, { state: "restarting", restartCount: 1 });
            expect(taskHealth(build("degraded", [slot(0), restarted], stopped)).attention).toBe(0);
        });
    });

    it("clears once a newer ended run succeeded", () => {
        const ok = makeRun("backup-db", { id: "ok", startedAt: "2026-01-01T12:00:00Z" });
        const tasks = [makeTask("backup-db", { lastEndedRun: failed })];
        const [overview] = buildTaskOverviews(tasks, [ok], []);
        expect(overview?.attention).toBeUndefined();
        expect(overview?.state).not.toBe("attention");
    });
});

describe("attentionNotifications", () => {
    const note = (id: string, taskName: string, readAt?: string) => ({ id, taskName, readAt });

    it("lists unread ones, skipping the failing tasks already on screen", () => {
        const failing = buildTaskOverviews([makeTask("backup-db")], [], []);
        const notes = [
            note("1", "backup-db"),
            note("2", "sync"),
            note("3", "sync", "2026-01-01T00:00:00Z"),
            note("4", ""),
            note("5", "mail"),
        ];
        expect(attentionNotifications(notes, failing, 2).map((n) => n.id)).toEqual(["2", "4"]);
    });
});
