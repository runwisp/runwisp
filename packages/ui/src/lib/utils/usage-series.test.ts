// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import {
    formatChartTime,
    formatCpu,
    nearestPoint,
    niceCeil,
    niceCeilBytes,
    pointIndexAt,
    stretchLine,
    usageStretches,
} from "./usage-series.js";

const point = (startAt: number, endAt: number, cpuPercent = 0) => ({
    startAt,
    endAt,
    cpuPercent,
    memoryBytes: 0,
});

describe("niceCeil", () => {
    it("rounds up to 1, 2 or 5 times a power of ten", () => {
        expect([0, 1, 1.5, 3, 5, 7, 11, 120].map(niceCeil)).toEqual([1, 1, 2, 5, 5, 10, 20, 200]);
    });

    it("rounds bytes in the unit they are shown in", () => {
        const MB = 1024 ** 2;
        expect(niceCeilBytes(130 * MB)).toBe(200 * MB);
        expect(niceCeilBytes(1.3 * 1024 * MB)).toBe(2048 * MB);
        expect(niceCeilBytes(0)).toBe(1);
    });
});

it("shows light CPU use instead of rounding it to 0%", () => {
    expect([0, 0.01, 0.1, 9.94, 42.4, 100].map(formatCpu)).toEqual([
        "0%",
        "<0.1%",
        "0.1%",
        "9.9%",
        "42%",
        "100%",
    ]);
});

describe("usageStretches", () => {
    it("breaks only where nothing was measured", () => {
        const [a, b, c] = [point(0, 2), point(2, 6), point(10, 14)];
        expect(usageStretches([a, b, c])).toEqual([[a, b], [c]]);
        expect(usageStretches([])).toEqual([]);
    });
});

describe("stretchLine", () => {
    const line = (points: ReturnType<typeof point>[]) =>
        stretchLine(
            points,
            (at) => at,
            (p) => p.cpuPercent,
        );

    it("runs from the start of the stretch to its end", () => {
        expect(line([point(0, 2, 5), point(2, 6, 7)])).toBe("0.0,5.0 L1.0,5.0 L4.0,7.0 L6.0,7.0");
    });

    it("draws a lone point as a flat line", () => {
        expect(line([point(4, 8, 3)])).toBe("4.0,3.0 L6.0,3.0 L8.0,3.0");
    });
});

it("nearestPoint picks by the middle of each point", () => {
    const points = [point(0, 2), point(2, 6), point(10, 14)];
    expect([-5, 2, 3, 8.1, 99].map((at) => nearestPoint(points, at))).toEqual([0, 0, 1, 2, 2]);
    expect(nearestPoint([], 1)).toBe(-1);
});

describe("pointIndexAt", () => {
    it("keeps a picked point's time when the points move or merge", () => {
        const next = [point(0, 4), point(6, 10)];
        expect(pointIndexAt(next, 2)).toBe(0);
        expect(pointIndexAt(next, 7)).toBe(1);
        expect(pointIndexAt(next, 5)).toBe(-1);
        expect(pointIndexAt([], 1)).toBe(-1);
    });
});

describe("formatChartTime", () => {
    it("keeps seconds on a chart of exactly an hour", () => {
        const at = new Date(2026, 0, 1, 14, 51, 5).getTime();
        expect(formatChartTime(at, 3_600_000)).toMatch(/51.05/);
        expect(formatChartTime(at, 3_600_001)).not.toMatch(/51.05/);
    });
});
