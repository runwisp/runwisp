// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

export interface TimedValue {
    /** Unix milliseconds. */
    at: number;
    value: number;
}

/** A gap longer than this many median sample intervals breaks a line. */
const GAP_FACTOR = 2.5;

/**
 * The longest gap a line bridges: GAP_FACTOR times the series' median sample
 * spacing, read from its timestamps; Infinity with fewer than two points.
 */
export function gapThreshold(points: readonly TimedValue[]): number {
    const gaps: number[] = [];
    for (let i = 1; i < points.length; i++) {
        const previous = points[i - 1];
        const current = points[i];
        if (!previous || !current) continue;
        const gap = current.at - previous.at;
        if (gap > 0) gaps.push(gap);
    }
    if (gaps.length === 0) return Infinity;
    gaps.sort((a, b) => a - b);
    const median = gaps[Math.floor(gaps.length / 2)];
    return median === undefined ? Infinity : median * GAP_FACTOR;
}

/** Runs of points with no gap longer than maxGap between neighbours. */
export function timedStretches(points: readonly TimedValue[], maxGap: number): TimedValue[][] {
    const out: TimedValue[][] = [];
    for (const point of points) {
        const current = out.at(-1);
        const previous = current?.at(-1);
        if (current && previous && point.at - previous.at <= maxGap) {
            current.push(point);
        } else {
            out.push([point]);
        }
    }
    return out;
}
