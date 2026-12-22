// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import { timedStretches, gapThreshold } from "./timed-series.js";

describe("timed series", () => {
    it("takes the gap between samples from their timestamps", () => {
        const points = [
            { at: 0, value: 1 },
            { at: 5_000, value: 2 },
            { at: 10_000, value: 3 },
        ];
        expect(gapThreshold(points)).toBe(12_500);
        expect(gapThreshold(points.slice(0, 1))).toBe(Infinity);
    });

    it("splits where a stretch has a gap longer than its own spacing", () => {
        const points = [
            { at: 0, value: 1 },
            { at: 5_000, value: 2 },
            { at: 10_000, value: 3 },
            { at: 40_000, value: 4 },
            { at: 45_000, value: 5 },
        ];
        expect(timedStretches(points, gapThreshold(points)).map((s) => s.length)).toEqual([3, 2]);
    });
});
