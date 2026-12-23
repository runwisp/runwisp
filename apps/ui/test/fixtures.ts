// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { Run, Task } from "@runwisp/common";

// makeRun is a finished, successful run of "backup-db" for unit tests.
export function makeRun(id: string, overrides: Partial<Run> = {}): Run {
    return {
        id,
        taskName: "backup-db",
        createdAt: "2026-06-22T12:00:00.000Z",
        status: "ended",
        endReason: "succeeded",
        triggeredBy: "api",
        exitCode: 0,
        instanceIndex: 0,
        retryAttempt: 0,
        isFailure: false,
        ...overrides,
    };
}

// makeTask is a task with neither a schedule nor a manual trigger for unit tests.
export function makeTask(name: string, overrides: Partial<Task> = {}): Task {
    return {
        name,
        manualTrigger: false,
        autostart: true,
        runOnStart: false,
        ...overrides,
    };
}
