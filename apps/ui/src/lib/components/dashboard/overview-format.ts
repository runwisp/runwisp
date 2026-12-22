// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import {
    formatRelativeTimeWithAbsolute,
    humanizeCron,
    humanizeStatus,
    runDuration,
} from "@runwisp/ui";
import type { TaskOverview } from "./overview.js";
import { formatNextRun, serviceLabel } from "#lib/utils/task.ts";
import { isService, type Run } from "@runwisp/common";

export function pluralize(count: number): string {
    return count === 1 ? "" : "s";
}

// Compact a run count so the stat card never grows wide: 55653 → "55.6k",
// 123456 → "123k", 1430092 → "1.4m". One decimal below 100 of a unit, none at
// or above it; truncated (not rounded) so the shown figure never overstates.
export function formatCompactCount(count: number): string {
    const units = [
        { limit: 1e9, suffix: "b" },
        { limit: 1e6, suffix: "m" },
        { limit: 1e3, suffix: "k" },
    ];
    for (const { limit, suffix } of units) {
        if (count >= limit) {
            const scaled = count / limit;
            const factor = scaled >= 100 ? 1 : 10;
            return `${String(Math.floor(scaled * factor) / factor)}${suffix}`;
        }
    }
    return String(count);
}

export function formatTaskLastRunLabel(task: TaskOverview, now: Date = new Date()): string {
    if (!task.lastRun) {
        return "No runs yet";
    }

    return formatRelativeTimeWithAbsolute(task.lastRun.startedAt ?? task.lastRun.createdAt, now);
}

export function formatTaskLastResultLabel(task: TaskOverview): string {
    if (!task.lastStatus) {
        return "No runs yet";
    }

    return humanizeStatus(task.lastStatus);
}

/**
 * daemonZone is the daemon's resolved timezone; a task's own timezone wins over
 * it. viewerZone (the browser's by default) decides whether the zone is named.
 */
export function formatTaskNextRunLabel(
    task: TaskOverview,
    now: Date = new Date(),
    daemonZone = "",
    viewerZone?: string,
): string {
    if (isService(task.task.kind)) {
        return task.state === "stopped" ? "Stopped" : "Always on";
    }

    if (task.task.pausedAt) {
        return "Paused";
    }

    if (task.nextRunMs !== undefined) {
        return formatNextRun(task.task, new Date(task.nextRunMs), now, daemonZone, viewerZone);
    }

    return task.isApiOnly ? "Manual only" : "Not scheduled";
}

export function formatTaskTriggerLabel(task: TaskOverview): string {
    if (isService(task.task.kind)) {
        return serviceLabel(task.task);
    }

    if (task.task.cron) {
        return humanizeCron(task.task.cron).humanized;
    }

    return task.isApiOnly ? "API trigger" : "Manual trigger";
}

// taskTriggerIsHumanizedCron reports whether the trigger label is plain
// English (proportional font) rather than a raw cron expression (mono).
export function taskTriggerIsHumanizedCron(task: TaskOverview): boolean {
    if (isService(task.task.kind) || !task.task.cron) {
        return false;
    }
    return humanizeCron(task.task.cron).isHumanized;
}

// failureExitCode is the exit code worth showing for a failed run. A run the
// daemon killed (timeout, stop) never returned a code and reports -1, so it
// gets none: its status already says what happened.
export function failureExitCode(run: Run | undefined): number | undefined {
    return run?.isFailure === true && run.exitCode > 0 ? run.exitCode : undefined;
}

export function formatRunDurationLabel(run: Run): string {
    return runDuration(run) ?? "Starting";
}
