// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { chartWindow, retainRecent } from "./metrics-window.js";

const MINUTE = 60;

function sample(timestamp: number) {
    return { timestamp, cpuUsage: timestamp };
}

describe("chartWindow", () => {
    it("selects the last five minutes by timestamp, not by sample count", () => {
        const samples = [sample(0), sample(60), sample(120), sample(180), sample(240), sample(300)];
        const window = chartWindow(samples, 5 * MINUTE * 1000);
        expect(window.from).toBe(0);
        expect(window.to).toBe(300_000);
        expect(window.samples.map((s) => s.timestamp)).toEqual([0, 60, 120, 180, 240, 300]);
    });

    it("drops old samples even when there are only a few of them", () => {
        const samples = [sample(100), sample(500)];
        expect(chartWindow(samples, 5 * MINUTE * 1000).samples.map((s) => s.timestamp)).toEqual([
            500,
        ]);
    });

    it("keeps timestamps irregular and ordered", () => {
        const samples = [sample(310), sample(10), sample(305), sample(150)];
        const window = chartWindow(samples, 5 * MINUTE * 1000);
        expect(window.samples.map((s) => s.timestamp)).toEqual([10, 150, 305, 310]);
    });

    it("has an empty window without samples", () => {
        expect(chartWindow([], 5 * MINUTE * 1000)).toEqual({ from: 0, to: 0, samples: [] });
    });
});

describe("retainRecent", () => {
    it("prunes by time rather than a fixed count", () => {
        const samples = Array.from({ length: 200 }, (_, i) => sample(i * 10));
        const kept = retainRecent(samples, 10 * MINUTE * 1000);
        expect(kept.at(0)?.timestamp).toBe(1990 - 600);
        expect(kept.at(-1)?.timestamp).toBe(1990);
    });
});
