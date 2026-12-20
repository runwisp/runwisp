// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

export interface Timestamped {
    /** Unix timestamp in seconds. */
    timestamp: number;
}

export interface ChartWindow<T> {
    /** Unix milliseconds. */
    from: number;
    /** Unix milliseconds. */
    to: number;
    samples: T[];
}

/**
 * The samples in the last `spanMs` before the newest sample, ordered by time.
 * The window is read from the timestamps, not from a number of samples, and a
 * duplicate timestamp keeps the newest reading for it.
 */
export function chartWindow<T extends Timestamped>(
    samples: readonly T[],
    spanMs: number,
): ChartWindow<T> {
    let newest = -Infinity;
    for (const s of samples) newest = Math.max(newest, s.timestamp);
    if (!Number.isFinite(newest)) return { from: 0, to: 0, samples: [] };
    const to = newest * 1000;
    const from = to - spanMs;
    const byTime = new Map<number, T>();
    for (const s of samples) {
        const at = s.timestamp * 1000;
        if (at >= from && at <= to) byTime.set(at, s);
    }
    return {
        from,
        to,
        samples: [...byTime.entries()].sort(([a], [b]) => a - b).map(([, s]) => s),
    };
}

/** Drop samples older than `spanMs` behind the newest one. */
export function retainRecent<T extends Timestamped>(samples: readonly T[], spanMs: number): T[] {
    let newest = -Infinity;
    for (const s of samples) newest = Math.max(newest, s.timestamp);
    if (!Number.isFinite(newest)) return [];
    const cutoff = newest * 1000 - spanMs;
    return samples.filter((s) => s.timestamp * 1000 >= cutoff);
}
