// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import type { Run, Task } from "@runwisp/common";
import { formatTriggeredByLabel } from "@runwisp/ui";
import type { TaskOverview } from "./overview.js";
import {
    failureExitCode,
    formatCompactCount,
    formatRunDurationLabel,
    formatTaskLastResultLabel,
    formatTaskLastRunLabel,
    formatTaskNextRunLabel,
    formatTaskTriggerLabel,
    taskTriggerIsHumanizedCron,
} from "./overview-format";

function makeTask(overrides: Partial<Task> = {}): Task {
    return {
        name: "my-task",
        manualTrigger: false,
        autostart: true,
        runOnStart: false,
        ...overrides,
    };
}

function makeRun(overrides: Partial<Run> = {}): Run {
    return {
        id: "run-1",
        taskName: "my-task",
        createdAt: new Date("2024-01-01T00:00:00Z").toISOString(),
        status: "ended",
        exitCode: 0,
        triggeredBy: "cron",
        retryAttempt: 0,
        instanceIndex: 0,
        isFailure: false,
        ...overrides,
    };
}

function makeOverview(overrides: Partial<TaskOverview> = {}): TaskOverview {
    return {
        task: makeTask(),
        lastRun: undefined,
        lastStatus: undefined,
        lastFailure: undefined,
        nextRunMs: undefined,
        isApiOnly: false,
        state: "idle",
        ...overrides,
    };
}

describe("formatTaskLastRunLabel", () => {
    it("returns 'No runs yet' when lastRun is undefined", () => {
        const overview = makeOverview({ lastRun: undefined });
        expect(formatTaskLastRunLabel(overview)).toBe("No runs yet");
    });
});

describe("formatTaskLastResultLabel", () => {
    it("returns 'No runs yet' when lastStatus is undefined", () => {
        const overview = makeOverview({ lastStatus: undefined });
        expect(formatTaskLastResultLabel(overview)).toBe("No runs yet");
    });

    it("returns a formatted string when lastStatus is set", () => {
        const overview = makeOverview({ lastStatus: "succeeded" });
        expect(formatTaskLastResultLabel(overview)).toBe("Succeeded");
    });

    it("returns a formatted string when lastStatus is 'failed'", () => {
        const overview = makeOverview({ lastStatus: "failed" });
        expect(formatTaskLastResultLabel(overview)).toBe("Failed");
    });

    it("humanizes an underscore-separated end reason", () => {
        const overview = makeOverview({ lastStatus: "log_overflow" });
        expect(formatTaskLastResultLabel(overview)).toBe("Log overflow");
    });
});

describe("formatTaskNextRunLabel", () => {
    it("returns 'Always on' when task kind is service", () => {
        const overview = makeOverview({ task: makeTask({ kind: "service" }) });
        expect(formatTaskNextRunLabel(overview)).toBe("Always on");
    });

    it("returns 'Stopped' for a stopped service", () => {
        const overview = makeOverview({ task: makeTask({ kind: "service" }), state: "stopped" });
        expect(formatTaskNextRunLabel(overview)).toBe("Stopped");
    });

    it("returns 'Manual only' when nextRunMs is undefined and isApiOnly is true", () => {
        const overview = makeOverview({ nextRunMs: undefined, isApiOnly: true });
        expect(formatTaskNextRunLabel(overview)).toBe("Manual only");
    });

    it("returns 'Paused' for a paused cron task", () => {
        const overview = makeOverview({
            task: makeTask({ cron: "0 3 * * *", pausedAt: "2026-09-29T14:00:00Z" }),
            nextRunMs: undefined,
        });
        expect(formatTaskNextRunLabel(overview)).toBe("Paused");
    });

    it("returns 'Not scheduled' when nextRunMs is undefined and isApiOnly is false", () => {
        const overview = makeOverview({ nextRunMs: undefined, isApiOnly: false });
        expect(formatTaskNextRunLabel(overview)).toBe("Not scheduled");
    });

    it("shows the time in the schedule's zone, the task's own over the daemon's", () => {
        const now = new Date("2026-10-21T00:00:00Z");
        const nextRunMs = new Date("2026-10-21T02:30:00Z").getTime();
        const kathmandu = "Asia/Kathmandu";
        expect(
            formatTaskNextRunLabel(makeOverview({ nextRunMs }), now, kathmandu, kathmandu),
        ).toMatch(/\(0?8:15\)$/);
        const zoned = makeOverview({ task: makeTask({ timezone: kathmandu }), nextRunMs });
        expect(formatTaskNextRunLabel(zoned, now, "Etc/UTC", "Etc/UTC")).toMatch(
            /\(0?8:15 Asia\/Kathmandu\)$/,
        );
    });

    // Daemon in UTC, browser elsewhere: the run list shows the browser's times,
    // so the next run names the zone it is in.
    it("names the schedule's zone when it isn't the browser's", () => {
        const now = new Date("2026-10-21T00:00:00Z");
        const nextRunMs = new Date("2026-10-21T02:30:00Z").getTime();
        const overview = makeOverview({ nextRunMs });
        expect(formatTaskNextRunLabel(overview, now, "UTC", "Europe/Bratislava")).toMatch(
            /\(0?2:30 UTC\)$/,
        );
        expect(formatTaskNextRunLabel(overview, now, "UTC", "UTC")).toMatch(/\(0?2:30\)$/);
    });

    it("ticks down as the supplied now advances", () => {
        const nextRun = new Date("2024-01-01T12:00:00Z");
        const overview = makeOverview({ nextRunMs: nextRun.getTime() });
        expect(formatTaskNextRunLabel(overview, new Date("2024-01-01T10:00:00Z"))).toMatch(
            /^in 2 hours/,
        );
        expect(formatTaskNextRunLabel(overview, new Date("2024-01-01T11:00:00Z"))).toMatch(
            /^in 1 hour/,
        );
    });
});

describe("formatTaskTriggerLabel", () => {
    it("returns 'Service' when task kind is service with 1 instance", () => {
        const overview = makeOverview({ task: makeTask({ kind: "service", instances: 1 }) });
        expect(formatTaskTriggerLabel(overview)).toBe("Service");
    });

    it("returns 'Service ×3' when task kind is service with 3 instances", () => {
        const overview = makeOverview({ task: makeTask({ kind: "service", instances: 3 }) });
        expect(formatTaskTriggerLabel(overview)).toBe("Service ×3");
    });

    it("returns the humanized cron when task has cron set", () => {
        const overview = makeOverview({ task: makeTask({ cron: "0 * * * *" }) });
        expect(formatTaskTriggerLabel(overview)).toBe("Every hour");
    });

    it("returns the raw cron when humanizing fails", () => {
        const overview = makeOverview({ task: makeTask({ cron: "not a cron" }) });
        expect(formatTaskTriggerLabel(overview)).toBe("not a cron");
    });

    it("returns 'API trigger' when no cron and isApiOnly is true", () => {
        const overview = makeOverview({ task: makeTask({}), isApiOnly: true });
        expect(formatTaskTriggerLabel(overview)).toBe("API trigger");
    });

    it("returns 'Manual trigger' when no cron and isApiOnly is false", () => {
        const overview = makeOverview({ task: makeTask({}), isApiOnly: false });
        expect(formatTaskTriggerLabel(overview)).toBe("Manual trigger");
    });
});

describe("taskTriggerIsHumanizedCron", () => {
    it("is true for a humanizable cron", () => {
        const overview = makeOverview({ task: makeTask({ cron: "*/5 * * * *" }) });
        expect(taskTriggerIsHumanizedCron(overview)).toBe(true);
    });

    it("is false for an unparseable cron", () => {
        const overview = makeOverview({ task: makeTask({ cron: "not a cron" }) });
        expect(taskTriggerIsHumanizedCron(overview)).toBe(false);
    });

    it("is false for services and cron-less tasks", () => {
        expect(
            taskTriggerIsHumanizedCron(makeOverview({ task: makeTask({ kind: "service" }) })),
        ).toBe(false);
        expect(taskTriggerIsHumanizedCron(makeOverview({ task: makeTask({}) }))).toBe(false);
    });
});

describe("formatRunDurationLabel", () => {
    it("returns 'Starting' when run has no endedAt and no startedAt", () => {
        const run = makeRun({});
        expect(formatRunDurationLabel(run)).toBe("Starting");
    });
});

describe("formatTriggeredByLabel", () => {
    it("returns 'API' for 'api'", () => {
        expect(formatTriggeredByLabel("api")).toBe("API");
    });

    it("returns 'Cron' for 'cron'", () => {
        expect(formatTriggeredByLabel("cron")).toBe("Cron");
    });

    it("returns 'Station' for 'station'", () => {
        expect(formatTriggeredByLabel("station")).toBe("Station");
    });

    it("returns 'Service' for 'service'", () => {
        expect(formatTriggeredByLabel("service")).toBe("Service");
    });

    it("returns 'Startup' for 'startup'", () => {
        expect(formatTriggeredByLabel("startup")).toBe("Startup");
    });

    it("returns 'Hook' for 'hook'", () => {
        expect(formatTriggeredByLabel("hook")).toBe("Hook");
    });
});

describe("formatCompactCount", () => {
    it("leaves values under 1000 untouched", () => {
        expect(formatCompactCount(0)).toBe("0");
        expect(formatCompactCount(999)).toBe("999");
    });

    it("truncates to one decimal below 100 of a unit", () => {
        expect(formatCompactCount(55653)).toBe("55.6k");
        expect(formatCompactCount(1430092)).toBe("1.4m");
    });

    it("drops the decimal at or above 100 of a unit", () => {
        expect(formatCompactCount(123456)).toBe("123k");
    });

    it("scales into millions and billions", () => {
        expect(formatCompactCount(1000)).toBe("1k");
        expect(formatCompactCount(2_500_000)).toBe("2.5m");
        expect(formatCompactCount(3_000_000_000)).toBe("3b");
    });
});

describe("failureExitCode", () => {
    it("shows the code a failed command returned", () => {
        expect(failureExitCode(makeRun({ isFailure: true, exitCode: 3 }))).toBe(3);
    });

    it("hides the -1 of a run the daemon killed", () => {
        expect(
            failureExitCode(makeRun({ isFailure: true, exitCode: -1, endReason: "timeout" })),
        ).toBeUndefined();
    });

    it("hides codes on successful or missing runs", () => {
        expect(failureExitCode(makeRun({ isFailure: false, exitCode: 0 }))).toBeUndefined();
        expect(failureExitCode(undefined)).toBeUndefined();
    });
});
