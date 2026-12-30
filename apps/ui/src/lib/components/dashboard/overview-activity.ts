// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RunActivity } from "@runwisp/common";
import { needsAttention, type TaskOverview } from "./overview.js";

/** One run outcome as the activity chart stacks it, failures at the baseline. */
export interface ActivityCounts {
    failed: number;
    succeeded: number;
    other: number;
}

/** One hour of the chart: when it starts and what ran in it. */
export interface ActivityHour extends ActivityCounts {
    start: Date;
    total: number;
}

const HOUR_MS = 3_600_000;

/** Start of a window of hours local hours that ends with the current one. */
export function activityWindowStart(now: Date, hours: number): Date {
    return new Date(now.getFullYear(), now.getMonth(), now.getDate(), now.getHours() - (hours - 1));
}

export function activityHours(activity: RunActivity): ActivityHour[] {
    const since = new Date(activity.since).getTime();
    return (activity.buckets ?? []).map((b, i) => ({
        start: new Date(since + i * HOUR_MS),
        failed: b.failed,
        succeeded: b.succeeded,
        other: b.other,
        total: b.failed + b.succeeded + b.other,
    }));
}

export function sumActivity(hours: ActivityCounts[]): ActivityCounts {
    return hours.reduce(
        (sum, h) => ({
            failed: sum.failed + h.failed,
            succeeded: sum.succeeded + h.succeeded,
            other: sum.other + h.other,
        }),
        { failed: 0, succeeded: 0, other: 0 },
    );
}

/**
 * Share of runs that succeeded among those that finished one way or the
 * other, as a whole percent rounded down (so 99.6% never reads 100%), or
 * undefined when none did. Skipped, missed and still-running runs don't count.
 */
export function successPercent(counts: ActivityCounts): number | undefined {
    const finished = counts.succeeded + counts.failed;
    return finished > 0 ? Math.floor((100 * counts.succeeded) / finished) : undefined;
}

/** A donut slice: a share of the ring in one colour, named for its tooltip. */
export interface DonutSlice {
    label: string;
    value: number;
    color: string;
}

// The chart tokens: primary teal and danger red softened toward the card,
// so a good day reads calm and failures stand out without shouting.
export const SUCCEEDED_COLOR = "text-chart-good";
export const FAILED_COLOR = "text-chart-bad";
export const OTHER_COLOR = "text-chart-other";

export interface TaskHealth {
    healthy: number;
    attention: number;
    /** Paused or stopped on purpose. */
    idle: number;
}

/** Sorts every task into one group, so the three add up. Mirrors the TUI's Health. */
export function taskHealth(tasks: Pick<TaskOverview, "attention" | "state">[]): TaskHealth {
    const attention = tasks.filter(needsAttention).length;
    const idle = tasks.filter(
        (t) => !needsAttention(t) && (t.state === "paused" || t.state === "stopped"),
    ).length;
    return { healthy: tasks.length - attention - idle, attention, idle };
}

export function taskHealthSlices({ healthy, attention, idle }: TaskHealth): DonutSlice[] {
    return [
        { label: "healthy", value: healthy, color: SUCCEEDED_COLOR },
        { label: "need attention", value: attention, color: FAILED_COLOR },
        { label: "paused or stopped", value: idle, color: OTHER_COLOR },
    ];
}

/** Succeeded against failed only, so the ring matches successPercent. */
export function outcomeSlices(counts: ActivityCounts): DonutSlice[] {
    return [
        { label: "succeeded", value: counts.succeeded, color: SUCCEEDED_COLOR },
        { label: "failed", value: counts.failed, color: FAILED_COLOR },
    ];
}
