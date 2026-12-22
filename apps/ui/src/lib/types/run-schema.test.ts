// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import type { Run } from "@runwisp/common";
import { parseRunUpdate } from "./index";

describe("parseRunUpdate", () => {
    // runSchema (module-private) is piped through z.custom<Run>() rather than
    // typed as z.ZodType<Run>, Zod's `.optional()` types a field as
    // `T | undefined`, which this project's exactOptionalPropertyTypes then
    // rejects against Run's `field?: T`, so z.custom sidesteps a mismatch
    // that isn't real drift. That means TypeScript won't catch runSchema
    // falling behind the generated Run type on its own, and zod drops a key it
    // doesn't know without a word: this fixture requires every field, so one
    // added to Run fails to compile here, and comparing what comes out fails
    // when runSchema doesn't have it. skipStreak is only on listed runs.
    it("keeps every field the generated Run type declares", () => {
        const run: Required<Omit<Run, "$schema" | "skipStreak">> = {
            id: "01J0000000000000000000000",
            executionId: "exec-1",
            taskName: "backup-db",
            status: "running",
            endReason: "succeeded",
            exitCode: 0,
            startedAt: "2026-05-05T12:00:00.000Z",
            endedAt: "2026-05-05T12:00:01.000Z",
            triggeredBy: "api",
            createdAt: "2026-05-05T12:00:00.000Z",
            retryAttempt: 0,
            retryOfRunId: "01J0000000000000000000001",
            params: { TARGET: "prod" },
            isFailure: false,
            instanceIndex: 0,
            peakMemoryBytes: 1,
            cpuTimeMs: 1,
            stdoutLines: 1,
            stderrLines: 1,
            streakId: "01J0000000000000000000002",
            skipReason: "busy",
            chatId: "01J0000000000000000000000",
            message: "go on",
            waitingSince: "2026-05-05T12:00:00.000Z",
        };

        const result = parseRunUpdate("run.created", JSON.stringify({ run }));

        expect(result).toEqual({ success: true, data: { type: "run.created", data: { run } } });
    });

    it("preserves per-run params on a run.created event", () => {
        const payload = {
            run: {
                id: "01J0000000000000000000000",
                taskName: "backup-db",
                status: "running",
                exitCode: 0,
                triggeredBy: "api",
                createdAt: "2026-05-05T12:00:00.000Z",
                retryAttempt: 0,
                params: { TARGET: "prod", DRY_RUN: "false" },
                isFailure: false,
                instanceIndex: 0,
            },
        };

        const result = parseRunUpdate("run.created", JSON.stringify(payload));

        expect(result.success).toBe(true);
        if (!result.success) return;
        if (result.data.type === "run.deleted") throw new Error("unexpected deleted event");
        expect(result.data.data.run.params).toEqual({ TARGET: "prod", DRY_RUN: "false" });
    });

    it("validates a run.deleted payload against its own schema", () => {
        const ok = parseRunUpdate("run.deleted", JSON.stringify({ runId: "r1", taskName: "t" }));
        expect(ok).toEqual({
            success: true,
            data: { type: "run.deleted", data: { runId: "r1", taskName: "t" } },
        });
        expect(parseRunUpdate("run.deleted", JSON.stringify({ run: {} })).success).toBe(false);
        expect(parseRunUpdate("run.updated", "not json").success).toBe(false);
    });
});
