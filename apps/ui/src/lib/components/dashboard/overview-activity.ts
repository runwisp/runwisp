// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RunActivity } from "@runwisp/common";
import type { TaskOverview } from "./overview.js";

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

/** Tasks by health: fine (running included), needing attention, and paused or stopped. */
export function taskHealthSlices(tasks: Pick<TaskOverview, "state">[]): DonutSlice[] {
    const count = (states: TaskOverview["state"][]) =>
        tasks.filter((t) => states.includes(t.state)).length;
    return [
        {
            label: "healthy",
            value: count(["idle", "scheduled", "manual", "running"]),
            color: SUCCEEDED_COLOR,
        },
        { label: "need attention", value: count(["attention"]), color: FAILED_COLOR },
        { label: "paused or stopped", value: count(["paused", "stopped"]), color: OTHER_COLOR },
    ];
}

/** Succeeded against failed only, so the ring matches successPercent. */
export function outcomeSlices(counts: ActivityCounts): DonutSlice[] {
    return [
        { label: "succeeded", value: counts.succeeded, color: SUCCEEDED_COLOR },
        { label: "failed", value: counts.failed, color: FAILED_COLOR },
    ];
}

/** The chart's top gridline: the smallest 1, 2 or 5 × 10ⁿ at or above peak. */
export function niceCeil(peak: number): number {
    if (peak <= 1) return 1;
    const magnitude = 10 ** Math.floor(Math.log10(peak));
    const step = [1, 2, 5, 10].find((m) => m * magnitude >= peak) ?? 10;
    return step * magnitude;
}
