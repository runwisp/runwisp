// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import type { UsagePoint } from "@runwisp/common";
import { formatClockTime, formatRunDay, formatTimeHM } from "./format.js";

/** A chart's top gridline: the smallest 1, 2 or 5 × 10ⁿ at or above peak. */
export function niceCeil(peak: number): number {
    if (peak <= 1) return 1;
    const magnitude = 10 ** Math.floor(Math.log10(peak));
    const step = [1, 2, 5, 10].find((m) => m * magnitude >= peak) ?? 10;
    return step * magnitude;
}

/** niceCeil for bytes: round in the unit formatBytes shows, so 130 MB tops out at 200 MB. */
export function niceCeilBytes(peak: number): number {
    const unit = 1024 ** Math.floor(Math.log(Math.max(peak, 1)) / Math.log(1024));
    return niceCeil(peak / unit) * unit;
}

/**
 * A share of the whole machine: "0%", "<0.1%", "0.3%", "42%", one decimal only
 * where it matters. 0% always means idle, so light use never rounds down to it.
 */
export function formatCpu(percent: number): string {
    if (percent >= 10) return percent.toFixed(0) + "%";
    const rounded = Math.round(percent * 10) / 10;
    return percent > 0 && rounded === 0 ? "<0.1%" : String(rounded) + "%";
}

/** The points without a gap between them, as separate stretches. */
export function usageStretches(points: readonly UsagePoint[]): UsagePoint[][] {
    const stretches: UsagePoint[][] = [];
    let previousEnd: number | undefined;
    for (const point of points) {
        const current = stretches.at(-1);
        if (current && previousEnd !== undefined && point.startAt <= previousEnd) {
            current.push(point);
        } else {
            stretches.push([point]);
        }
        previousEnd = point.endAt;
    }
    return stretches;
}

/**
 * One stretch as `x,y` pairs for an SVG path: each point sits in the middle of
 * the time it covers, and the line starts and ends with the stretch, so a lone
 * point is still a visible flat line.
 */
export function stretchLine(
    stretch: readonly UsagePoint[],
    x: (at: number) => number,
    y: (point: UsagePoint) => number,
): string {
    const first = stretch[0];
    const last = stretch.at(-1);
    if (!first || !last) return "";
    const pair = (at: number, point: UsagePoint) => x(at).toFixed(1) + "," + y(point).toFixed(1);
    return [
        pair(first.startAt, first),
        ...stretch.map((p) => pair((p.startAt + p.endAt) / 2, p)),
        pair(last.endAt, last),
    ].join(" L");
}

/** Index of the point whose middle is nearest to `at`, or -1 without points. */
export function nearestPoint(points: readonly UsagePoint[], at: number): number {
    let best = -1;
    let bestDistance = Infinity;
    points.forEach((p, i) => {
        const distance = Math.abs((p.startAt + p.endAt) / 2 - at);
        if (distance < bestDistance) {
            best = i;
            bestDistance = distance;
        }
    });
    return best;
}

/** Index of the point whose stretch covers `at`, or -1. */
export function pointIndexAt(points: readonly UsagePoint[], at: number): number {
    return points.findIndex((p) => at >= p.startAt && at < p.endAt);
}

const HOUR_MS = 3_600_000;

/** A moment on a chart that covers `spanMs`, as exact as that span calls for: seconds up to an hour. */
export function formatChartTime(at: number, spanMs: number): string {
    const date = new Date(at);
    if (spanMs <= HOUR_MS) return formatClockTime(date);
    if (spanMs < 24 * HOUR_MS) return formatTimeHM(date);
    return formatRunDay(date) + " " + formatTimeHM(date);
}
