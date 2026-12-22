// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { APISchemas, Chat, Run, Task } from "@runwisp/common";
import { isRecord } from "#lib/utils/parse.ts";

export type LogLine = APISchemas["LogLineEntry"];
export type Notification = APISchemas["NotificationDTO"];
export type MetricsSample = APISchemas["MetricsSample"];

/** What scripts/demo-snapshot.ts captured from a real demo-seeded daemon. */
export interface Snapshot {
    capturedAt: number;
    daemon: APISchemas["DaemonInfo"];
    system: APISchemas["SystemStats"];
    tasks: Task[];
    notifications: Notification[];
    runs: Run[];
    logs: Record<string, LogLine[]>;
    /** Redraw history of in-place lines, keyed `${runId}/${lineNumber}`. */
    frames: Record<string, string[][]>;
    /** Agent chats by their ID, which is their first run's. */
    chats: Record<string, Chat>;
}

const ISO_DATE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

/** Moves every ISO timestamp in value by offsetMs. */
export function shiftDates(value: unknown, offsetMs: number): unknown {
    if (typeof value === "string") {
        return ISO_DATE.test(value) ? new Date(Date.parse(value) + offsetMs).toISOString() : value;
    }
    if (Array.isArray(value)) return value.map((v: unknown) => shiftDates(v, offsetMs));
    if (isRecord(value)) {
        return Object.fromEntries(
            Object.entries(value).map(([k, v]) => [k, shiftDates(v, offsetMs)]),
        );
    }
    return value;
}

function isSnapshot(value: unknown): value is Snapshot {
    return (
        isRecord(value) &&
        typeof value.capturedAt === "number" &&
        isRecord(value.daemon) &&
        isRecord(value.system) &&
        Array.isArray(value.tasks) &&
        Array.isArray(value.notifications) &&
        Array.isArray(value.runs) &&
        isRecord(value.logs) &&
        isRecord(value.frames) &&
        isRecord(value.chats)
    );
}

/** Validates a downloaded snapshot and shifts it so it reads as captured at `now`. */
export function parseSnapshot(raw: unknown, now: number): Snapshot {
    if (!isSnapshot(raw)) throw new Error("Malformed demo snapshot");
    const shifted = shiftDates(raw, now - raw.capturedAt);
    if (!isSnapshot(shifted)) throw new Error("Malformed demo snapshot");
    return shifted;
}
