// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Run } from "@runwisp/common";
import {
    rangeIds,
    runDuration,
    runStartDelay,
    RUN_VERDICTS,
    runEndMarker,
    outputRedirectHint,
    runNeverStarted,
    runRowReadout,
    highlightParts,
    formatTriggeredByLabel,
    runRetryLabel,
    liveUsageLabel,
    runUsageLabel,
    runUsageScale,
    usageLevel,
    usualDuration,
    outputBand,
    runOutputScale,
    runScalesByTask,
    outputUnusual,
    formatLines,
    runOutputLabel,
    instanceSuffix,
    runLogDownloadUrl,
    skipReasonText,
    skipStreakCadence,
    skipRowTitle,
    groupSkips,
    skipGroupPace,
} from "./run-helpers.js";

describe("runLogDownloadUrl", () => {
    it("points at the daemon's raw log route", () => {
        expect(runLogDownloadUrl("01J0000000000000000000000A")).toBe(
            "/api/runs/01J0000000000000000000000A/log/raw",
        );
    });
});

describe("runEndMarker", () => {
    it("warns only for ends the operator or daemon caused", () => {
        expect(runEndMarker("stopped")).toEqual({
            label: "run stopped by operator",
            tone: "warn",
        });
        expect(runEndMarker("daemon_stopped").tone).toBe("warn");
        expect(runEndMarker("timeout").label).toBe("run timed out");
        expect(runEndMarker("failed")).toEqual({ label: "end of output", tone: "muted" });
    });
});

describe("RUN_VERDICTS", () => {
    it("phrases a timed outcome so a duration reads after it", () => {
        expect(RUN_VERDICTS.succeeded).toEqual({ verb: "succeeded in", timed: true });
        expect(RUN_VERDICTS.failed).toEqual({ verb: "failed after", timed: true });
    });

    it("marks statuses that never produced a duration as untimed", () => {
        // These end without ever running, so the caller renders the verb alone
        // rather than "skipped after —".
        expect(RUN_VERDICTS.missed.timed).toBe(false);
        expect(RUN_VERDICTS.skipped.timed).toBe(false);
        expect(RUN_VERDICTS.dst_skipped.timed).toBe(false);
        expect(RUN_VERDICTS.queue_full.timed).toBe(false);
        expect(RUN_VERDICTS.pending.timed).toBe(false);
    });
});

describe("runDuration", () => {
    it("returns undefined when startedAt is not set", () => {
        expect(runDuration({})).toBeUndefined();
    });

    it("returns formatted duration when both startedAt and endedAt are set", () => {
        const start = "2024-06-15T12:00:00.000Z";
        const end = "2024-06-15T12:00:05.000Z";
        expect(runDuration({ startedAt: start, endedAt: end })).toBe("5s");
    });

    it("returns ms duration for sub-second runs", () => {
        const start = "2024-06-15T12:00:00.000Z";
        const end = "2024-06-15T12:00:00.500Z";
        expect(runDuration({ startedAt: start, endedAt: end })).toBe("500ms");
    });

    describe("with fake clock", () => {
        beforeEach(() => {
            vi.useFakeTimers();
            vi.setSystemTime(new Date("2024-06-15T12:00:02.000Z"));
        });
        afterEach(() => {
            vi.useRealTimers();
        });

        it("uses current time when endedAt is not set (run still in progress)", () => {
            expect(runDuration({ startedAt: "2024-06-15T12:00:00.000Z" })).toBe("2s");
        });
    });

    it("counts against an injected now for an in-progress run", () => {
        const start = "2024-06-15T12:00:00.000Z";
        const now = new Date("2024-06-15T12:00:07.000Z").getTime();
        expect(runDuration({ startedAt: start }, now)).toBe("7s");
    });

    it("ignores the injected now once the run has ended", () => {
        const start = "2024-06-15T12:00:00.000Z";
        const end = "2024-06-15T12:00:05.000Z";
        const now = new Date("2024-06-15T12:01:00.000Z").getTime();
        expect(runDuration({ startedAt: start, endedAt: end }, now)).toBe("5s");
    });
});

describe("runStartDelay", () => {
    it("returns undefined when startedAt is not set", () => {
        expect(runStartDelay({ createdAt: "2024-06-15T12:00:00.000Z" })).toBeUndefined();
    });

    it("returns undefined when the run started within a second of its tick", () => {
        expect(
            runStartDelay({
                createdAt: "2024-06-15T12:00:00.000Z",
                startedAt: "2024-06-15T12:00:00.300Z",
            }),
        ).toBeUndefined();
    });

    it("formats the jitter/queue gap when the run started meaningfully later", () => {
        expect(
            runStartDelay({
                createdAt: "2024-06-15T03:00:00.000Z",
                startedAt: "2024-06-15T03:07:12.000Z",
            }),
        ).toBe("7m 12s");
    });
});

describe("formatTriggeredByLabel", () => {
    it("humanizes each trigger source", () => {
        expect(formatTriggeredByLabel("api")).toBe("API");
        expect(formatTriggeredByLabel("ui")).toBe("UI");
        expect(formatTriggeredByLabel("cli")).toBe("CLI");
        expect(formatTriggeredByLabel("cron")).toBe("Cron");
        expect(formatTriggeredByLabel("service")).toBe("Service");
        expect(formatTriggeredByLabel("startup")).toBe("Startup");
        expect(formatTriggeredByLabel("station")).toBe("Station");
    });
});

describe("runUsageLabel", () => {
    it("is undefined for an unmeasured run", () => {
        expect(runUsageLabel({})).toBeUndefined();
    });

    it("joins CPU time and memory, never saying peak", () => {
        expect(runUsageLabel({ peakMemoryBytes: 48 * 1024 * 1024, cpuTimeMs: 112_000 })).toBe(
            "CPU 1m 52s · RAM 48 MB",
        );
    });

    it("shows whichever was measured", () => {
        expect(runUsageLabel({ cpuTimeMs: 0 })).toBe("CPU 0ms");
    });
});

describe("liveUsageLabel", () => {
    it("reads CPU as a share of the machine, light use included", () => {
        expect(liveUsageLabel({ cpuPercent: 0.4, memoryBytes: 48 * 1024 * 1024 })).toBe(
            "CPU 0.4% · RAM 48 MB",
        );
        expect(liveUsageLabel({ cpuPercent: 0.01, memoryBytes: 0 })).toBe("CPU <0.1% · RAM 0 B");
    });
});

describe("runRetryLabel", () => {
    it("returns undefined for a first attempt that is not a retry", () => {
        expect(runRetryLabel({ retryAttempt: 0 })).toBeUndefined();
    });

    it("labels a run with a positive attempt number", () => {
        expect(runRetryLabel({ retryAttempt: 2 })).toBe("retry #2");
    });

    it("labels a run that points back at the run it re-attempts", () => {
        expect(runRetryLabel({ retryAttempt: 1, retryOfRunId: "01JABC" })).toBe("retry #1");
    });
});

describe("instanceSuffix", () => {
    it("returns no suffix for a single-instance task", () => {
        expect(instanceSuffix(0, 1)).toBe("");
    });

    it("returns no suffix for a non-service (count 0)", () => {
        expect(instanceSuffix(0, 0)).toBe("");
    });

    it("suffixes slot 0 of a multi-instance service as #1 (1-based)", () => {
        expect(instanceSuffix(0, 3)).toBe("#1");
    });

    it("maps the stored 0-based slot to a 1-based suffix", () => {
        expect(instanceSuffix(1, 3)).toBe("#2");
        expect(instanceSuffix(2, 3)).toBe("#3");
    });
});

describe("runRowReadout", () => {
    const ended = { startedAt: "2026-01-01T00:00:00Z", endedAt: "2026-01-01T00:00:02Z" };

    it("shows live, queued and the exit code of a failure", () => {
        expect(runRowReadout({ ...ended, status: "running", exitCode: 0 }, "running")).toBe("live");
        expect(runRowReadout({ ...ended, status: "pending", exitCode: 0 }, "pending")).toBe(
            "queued",
        );
        expect(runRowReadout({ ...ended, status: "ended", exitCode: 3 }, "failed")).toBe("#3");
    });

    it("falls back to the duration, or a dash when it never started", () => {
        expect(runRowReadout({ ...ended, status: "ended", exitCode: 0 }, "succeeded")).toBe("2s");
        expect(runRowReadout({ status: "ended", exitCode: 0 }, "missed")).toBe("—");
        const long = { startedAt: "2026-01-01T00:00:00Z", endedAt: "2026-01-01T00:03:27Z" };
        expect(runRowReadout({ ...long, status: "ended", exitCode: 0 }, "succeeded")).toBe("3m27s");
    });

    it("says didn't start instead of a made-up exit -1", () => {
        const noStart = {
            ...ended,
            status: "ended",
            endReason: "failed",
            exitCode: -1,
        } as const;
        expect(runRowReadout(noStart, "failed")).toBe("didn't start");
        // Killed by a signal after printing: it ran, so the code stays.
        expect(runRowReadout({ ...noStart, stdoutLines: 4 }, "failed")).toBe("#-1");
    });
});

describe("outputRedirectHint", () => {
    it("says where a redirected run's output went", () => {
        expect(outputRedirectHint("/var/log/backup.log")).toBe(
            "Output goes to /var/log/backup.log; RunWisp can't show it.",
        );
        expect(outputRedirectHint("/dev/null")).toBe("Output is discarded (sent to /dev/null).");
        expect(outputRedirectHint(undefined)).toBeUndefined();
        expect(outputRedirectHint("")).toBeUndefined();
    });
});

describe("runNeverStarted", () => {
    const base = { status: "ended", exitCode: -1 } as const;

    it("is a failed or start_failed run with no exit code and no line counts", () => {
        expect(runNeverStarted({ ...base, endReason: "failed" })).toBe(true);
        expect(runNeverStarted({ ...base, endReason: "start_failed" })).toBe(true);
        expect(
            runNeverStarted({ ...base, endReason: "failed", stdoutLines: 0, stderrLines: 0 }),
        ).toBe(false);
        expect(runNeverStarted({ ...base, endReason: "failed", exitCode: 2 })).toBe(false);
        expect(runNeverStarted({ ...base, endReason: "missed" })).toBe(false);
        expect(runNeverStarted({ ...base, endReason: "failed", status: "running" })).toBe(false);
    });
});

describe("highlightParts", () => {
    it("returns the whole line when nothing matches", () => {
        expect(highlightParts("hello", "zzz")).toEqual({ before: "hello", match: "", after: "" });
        expect(highlightParts("hello", "  ")).toEqual({ before: "hello", match: "", after: "" });
    });

    it("splits around a case-insensitive match", () => {
        expect(highlightParts("an ERROR here", "error")).toEqual({
            before: "an ",
            match: "ERROR",
            after: " here",
        });
    });

    it("windows a long lead-in with an ellipsis", () => {
        const parts = highlightParts("x".repeat(40) + "needle", "needle");
        expect(parts.before).toBe("…" + "x".repeat(14));
        expect(parts.match).toBe("needle");
    });
});

describe("runUsageScale", () => {
    const run = (
        cpuTimeMs?: number,
        peakMemoryBytes?: number,
        status: Run["status"] = "ended",
    ) => ({
        status,
        ...(cpuTimeMs === undefined ? {} : { cpuTimeMs }),
        ...(peakMemoryBytes === undefined ? {} : { peakMemoryBytes }),
    });

    it("is undefined when no finished run was measured", () => {
        expect(runUsageScale([])).toBeUndefined();
        expect(runUsageScale([run(5, 10, "running"), run(undefined, 10)])).toBeUndefined();
    });

    it("scales to the largest run and takes the median as usual", () => {
        expect(runUsageScale([run(100, 1400), run(110, 2900), run(30, 640), run(1, 1)])).toEqual({
            max: { cpu: 110, ram: 2900 },
            usual: { cpu: 100, ram: 1400 },
        });
    });

    it("leaves out live and unmeasured runs", () => {
        expect(runUsageScale([run(10, 10), run(999, 999, "running"), run(undefined, 999)])).toEqual(
            {
                max: { cpu: 10, ram: 10 },
                usual: { cpu: 10, ram: 10 },
            },
        );
    });
});

describe("usageLevel", () => {
    it("is 0 as usual, 1 from 1.5x, 2 from twice the usual run", () => {
        expect(usageLevel(1400, 1400, "cpu")).toBe(0);
        expect(usageLevel(2099, 1400, "cpu")).toBe(0);
        expect(usageLevel(2100, 1400, "cpu")).toBe(1);
        expect(usageLevel(2799, 1400, "cpu")).toBe(1);
        expect(usageLevel(2800, 1400, "cpu")).toBe(2);
        expect(usageLevel(10, 1400, "cpu")).toBe(0);
    });

    it("judges a zero or tiny usual run against a floor", () => {
        // A mostly idle task (median CPU 0) that burned 30s of CPU.
        expect(usageLevel(30_000, 0, "cpu")).toBe(2);
        expect(usageLevel(1, 0, "cpu")).toBe(0);
        expect(usageLevel(3, 1, "cpu")).toBe(0);
        // 64 MiB against an idle task's 1 MiB stands out; 8 MiB doesn't.
        expect(usageLevel(64 * 1024 * 1024, 1024 * 1024, "ram")).toBe(2);
        expect(usageLevel(8 * 1024 * 1024, 1024 * 1024, "ram")).toBe(0);
    });
});

describe("usualDuration", () => {
    const ran = (seconds: number, status: Run["status"] = "ended") => ({
        status,
        startedAt: "2026-01-01T00:00:00Z",
        endedAt: new Date(Date.parse("2026-01-01T00:00:00Z") + seconds * 1000).toISOString(),
    });

    it("takes the median over finished runs only", () => {
        expect(usualDuration([ran(20), ran(240), ran(3600, "running"), ran(18)])).toBe(20_000);
        expect(usualDuration([{ status: "ended" }, ran(5, "running")])).toBeUndefined();
    });

    it("flags a run far slower than usual, with a 5s floor", () => {
        expect(usageLevel(240_000, 20_000, "duration")).toBe(2);
        expect(usageLevel(31_000, 20_000, "duration")).toBe(1);
        expect(usageLevel(22_000, 20_000, "duration")).toBe(0);
        // 3s against a usual 50ms is jitter, not an outlier.
        expect(usageLevel(3_000, 50, "duration")).toBe(0);
    });
});

describe("output band", () => {
    const printed = (
        stdoutLines: number,
        stderrLines = 0,
    ): Pick<Run, "status" | "stdoutLines" | "stderrLines"> => ({
        status: "ended",
        stdoutLines,
        stderrLines,
    });

    it("takes the nearest-rank p10 and p90 once ten runs have counts", () => {
        const runs = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10].map((n) => printed(n));
        expect(outputBand(runs)).toEqual({ p10: 1, p90: 9 });
        expect(outputBand(runs.slice(1))).toBeUndefined();
    });

    it("scales the output bars to the chattiest run", () => {
        expect(runOutputScale([printed(2), printed(40, 2)])).toEqual({ max: 42, band: undefined });
        expect(runOutputScale([{ status: "ended" }])).toBeUndefined();
    });

    it("flags clear outliers only", () => {
        expect(outputUnusual(3, { p10: 0, p90: 0 })).toBe(true);
        expect(outputUnusual(0, { p10: 0, p90: 0 })).toBe(false);
        expect(outputUnusual(3, { p10: 480, p90: 520 })).toBe(true);
        expect(outputUnusual(5000, { p10: 480, p90: 520 })).toBe(true);
        expect(outputUnusual(300, { p10: 480, p90: 520 })).toBe(false);
        expect(outputUnusual(3, { p10: 0, p90: 1 })).toBe(false);
    });

    it("labels what a run printed", () => {
        expect(formatLines(1)).toBe("1 line");
        expect(formatLines(1234)).toBe("1.2K lines");
        expect(runOutputLabel(printed(0))).toBe("no output");
        expect(runOutputLabel(printed(9, 3))).toBe("12 lines · 3 on stderr");
        expect(runOutputLabel(printed(0, 2))).toBe("2 lines · all on stderr");
        expect(
            runOutputLabel({ status: "running", stdoutLines: 1, stderrLines: 0 }),
        ).toBeUndefined();
    });
});

describe("runScalesByTask", () => {
    const run = (taskName: string, cpuTimeMs: number, seconds: number) => ({
        taskName,
        status: "ended" as const,
        cpuTimeMs,
        peakMemoryBytes: 1024,
        startedAt: "2026-01-01T00:00:00Z",
        endedAt: new Date(Date.parse("2026-01-01T00:00:00Z") + seconds * 1000).toISOString(),
    });

    it("judges each task against its own runs", () => {
        const runs = [
            run("light", 2_000, 5),
            run("heavy", 60_000, 300),
            run("light", 2_000, 5),
            run("light", 30_000, 90),
        ];
        const scales = runScalesByTask(runs);
        expect(scales.get("light")?.usage?.usual.cpu).toBe(2_000);
        expect(scales.get("light")?.durationUsual).toBe(5_000);
        expect(scales.get("heavy")?.usage).toEqual({
            max: { cpu: 60_000, ram: 1024 },
            usual: { cpu: 60_000, ram: 1024 },
        });
    });

    it("has no usual duration for a service, whose uptime is no anomaly", () => {
        const scales = runScalesByTask([run("web", 100, 20), run("web", 110, 90)], () => true);
        expect(scales.get("web")?.durationUsual).toBeUndefined();
        expect(scales.get("web")?.usage).toBeDefined();
    });

    it("matches the whole-list helpers for a single task", () => {
        const runs = [run("backup", 100, 20), run("backup", 110, 240), run("backup", 30, 18)];
        expect(runScalesByTask(runs).get("backup")).toEqual({
            usage: runUsageScale(runs),
            output: runOutputScale(runs),
            durationUsual: usualDuration(runs),
        });
    });
});

describe("rangeIds", () => {
    const ids = ["a", "b", "c", "d", "e"];

    it("spans the anchor to the target in either direction", () => {
        expect(rangeIds(ids, "b", null, "d")).toEqual(["b", "c", "d"]);
        expect(rangeIds(ids, "d", null, "b")).toEqual(["b", "c", "d"]);
    });

    it("falls back to the open run when the anchor is missing or gone", () => {
        expect(rangeIds(ids, null, "c", "e")).toEqual(["c", "d", "e"]);
        expect(rangeIds(ids, "zz", "c", "a")).toEqual(["a", "b", "c"]);
    });

    it("returns null without a usable start or target", () => {
        expect(rangeIds(ids, null, null, "c")).toBeNull();
        expect(rangeIds(ids, "a", null, "zz")).toBeNull();
    });
});

describe("skip streaks", () => {
    const at = (min: number) => new Date(Date.UTC(2026, 2, 4, 9, min)).toISOString();
    const skip = (id: string, min: number, overrides: Partial<Run> = {}): Run => ({
        id,
        taskName: "t",
        createdAt: at(min),
        startedAt: at(min),
        status: "ended",
        endReason: "skipped",
        triggeredBy: "cron",
        exitCode: 0,
        instanceIndex: 0,
        retryAttempt: 0,
        isFailure: false,
        skipReason: "outside between('10:00', '17:00')",
        ...overrides,
    });

    it("words why a run skipped", () => {
        expect(skipReasonText(skip("a", 0))).toBe("outside between('10:00', '17:00')");
        expect(skipReasonText({ endReason: "skipped" })).toBe("the previous run was still running");
        expect(skipReasonText({ endReason: "queue_full" })).toBe("the queue was full");
        expect(skipReasonText({ endReason: "succeeded" })).toBeUndefined();
        // An app's skip from an SDK that doesn't say why.
        expect(skipReasonText({ endReason: "skipped", startedAt: at(0) })).toBeUndefined();
    });

    it("reads a streak's pace", () => {
        expect(skipStreakCadence({ count: 58, firstAt: at(0), lastAt: at(57) })).toBe("every 1m");
        expect(skipStreakCadence({ count: 1, firstAt: at(0), lastAt: at(0) })).toBeUndefined();
    });

    it("shows a streak row as its pace, with the span in the tooltip", () => {
        const run = skip("a", 57, { skipStreak: { count: 58, firstAt: at(0), lastAt: at(57) } });
        expect(runRowReadout(run, "skipped")).toBe("58×");
        expect(skipRowTitle(run, (iso) => iso.slice(11, 16))).toBe(
            "Skipped 58× from 09:00 to 09:57. Latest: outside between('10:00', '17:00')",
        );
        expect(skipRowTitle(skip("b", 0), (iso) => iso)).toBe("outside between('10:00', '17:00')");
    });

    it("folds steady skips with one reason into one line", () => {
        const runs = [
            skip("d", 3),
            skip("a", 0),
            skip("b", 1),
            skip("c", 2),
            skip("e", 30),
            skip("f", 31, { skipReason: "when(false)" }),
        ];
        const groups = groupSkips(runs);
        expect(groups.map((g) => g.runs.map((r) => r.id))).toEqual([
            ["a", "b", "c", "d"],
            ["e"],
            ["f"],
        ]);
        const [steady, alone, other] = groups;
        if (!steady || !alone) throw new Error("expected three groups");
        expect(skipGroupPace(steady)).toBe("4× every 1m");
        expect(skipGroupPace(alone)).toBe("");
        expect(other?.reason).toBe("when(false)");
    });
});
