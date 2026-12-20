// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import type { UsageHistory } from "@runwisp/common";
import { niceCeil, niceCeilBytes } from "./usage-series.js";
import {
    bucketIndexAt,
    bucketStretches,
    chartTop,
    nearestBucket,
    restOfSystem,
    stackTops,
    summarize,
    TaskColorSlots,
    usageLayers,
    type UsageLayer,
} from "./usage-stack.js";

/** A task's CPU is a tenth of its size, as a share of the machine; its memory the size. */
function history(tasks: Record<string, number>): UsageHistory {
    const names = Object.keys(tasks);
    return {
        step: 5000,
        memoryTotal: 1000,
        times: [0, 5000],
        host: { cpu: [40, 40], memory: [900, 900] },
        runwisp: { cpu: [1, 1], memory: [10, 10] },
        tasks: names.map((name) => {
            const size = tasks[name] ?? 0;
            return { name, cpu: [size / 10, size / 10], memory: [size, size] };
        }),
    };
}

/** Each task layer's colour by its task. */
function colorsOf(layers: readonly UsageLayer[]): Map<string, string> {
    return new Map(layers.filter((l) => l.key.startsWith("task:")).map((l) => [l.label, l.color]));
}

describe("usageLayers", () => {
    it("stacks RunWisp, the biggest tasks in config order, then the rest as one layer", () => {
        const h = history({ a: 1, b: 80, c: 70, d: 60, e: 50, f: 40, g: 30, h: 2 });
        const layers = usageLayers(h, ["h", "g", "f", "e", "d", "c", "b", "a"]);
        expect(layers.map((l) => l.label)).toEqual([
            "RunWisp",
            "g",
            "f",
            "e",
            "d",
            "c",
            "b",
            "2 other tasks",
        ]);
        expect(layers[1]?.color).toBe("text-chart-1");
        expect(layers.at(-1)?.tasks).toEqual(["a", "h"]);
        expect(layers.at(-1)?.memory).toEqual([3, 3]);
    });

    it("keeps a task's colour while its rank or the task order changes", () => {
        const slots = new TaskColorSlots();
        const first = usageLayers(history({ x: 10, y: 20 }), ["x", "y"], slots);
        const second = usageLayers(history({ x: 30, y: 5 }), ["y", "x"], slots);
        expect(first[1]?.label).toBe("x");
        expect(second.map((l) => l.color).sort()).toEqual(first.map((l) => l.color).sort());
        expect(colorsOf(second).get("x")).toBe(colorsOf(first).get("x"));
    });

    it("keeps a task's colour when a newcomer enters and another leaves", () => {
        const slots = new TaskColorSlots();
        const order = ["a", "b", "c"];
        const first = colorsOf(usageLayers(history({ a: 10, b: 20 }), order, slots));
        const second = colorsOf(usageLayers(history({ b: 20, c: 30 }), order, slots));
        expect(second.get("b")).toBe(first.get("b"));
        expect(second.get("c")).toBe(first.get("a"));
        expect(new Set(second.values()).size).toBe(2);
    });

    it("never recolours a task that stayed on the chart when an old one returns", () => {
        const colors = new TaskColorSlots();
        expect(colors.resolve(["a"]).get("a")).toBe("text-chart-1");
        const stayed = colors.resolve(["b"]).get("b");
        const back = colors.resolve(["a", "b"]);
        expect(back.get("b")).toBe(stayed);
        expect(back.get("a")).not.toBe(stayed);
    });

    it("hands out only distinct colours for the visible tasks", () => {
        const h = history({ a: 70, b: 60, c: 50, d: 40, e: 30, f: 20, g: 10 });
        const colors = colorsOf(usageLayers(h, [], new TaskColorSlots()));
        expect(colors.size).toBe(6);
        expect(new Set(colors.values()).size).toBe(6);
    });

    it("has no 'other' layer with six tasks or fewer", () => {
        expect(usageLayers(history({ a: 1 }), []).map((l) => l.key)).toEqual(["runwisp", "task:a"]);
    });
});

describe("stack helpers", () => {
    it("adds layers up bottom first", () => {
        const layers = usageLayers(history({ a: 5 }), []);
        expect(stackTops(layers, "memory", 2)).toEqual([
            [10, 10],
            [15, 15],
        ]);
    });

    it("splits buckets at gaps", () => {
        expect(bucketStretches([0, 5, 10, 30, 35, 100], 5)).toEqual([
            [0, 2],
            [3, 4],
            [5, 5],
        ]);
        expect(bucketStretches([], 5)).toEqual([]);
    });

    it("finds the bucket nearest a moment", () => {
        expect(nearestBucket([0, 10, 20], 10, 14)).toBe(1);
        expect(nearestBucket([], 10, 14)).toBe(-1);
    });

    it("keeps a picked bucket's time when the window moves", () => {
        const pickedAt = 10;
        const next = [10, 20, 30];
        expect(bucketIndexAt(next, 10, pickedAt)).toBe(0);
        expect(bucketIndexAt(next, 10, 45)).toBe(-1);
        expect(bucketIndexAt([0, 20], 10, 14)).toBe(-1);
    });

    it("caps CPU at the machine and lets overlapping memory pass it", () => {
        const GB = 1024 ** 3;
        expect(chartTop("cpu", 100.3, 100, niceCeil, 10)).toBe(100);
        expect(chartTop("memory", 7.9 * GB, 8 * GB, niceCeilBytes)).toBe(8 * GB);
        expect(chartTop("memory", 9 * GB, 8 * GB, niceCeilBytes)).toBe(10 * GB);
    });

    it("leaves the rest of the machine, never below zero", () => {
        expect(restOfSystem(history({ a: 100 }), "cpu")).toEqual([29, 29]);
        expect(restOfSystem(history({ a: 2000 }), "memory")).toEqual([0, 0]);
    });

    it("summarizes a series", () => {
        expect(summarize([1, 3])).toEqual({ average: 2, peak: 3 });
        expect(summarize([])).toEqual({ average: 0, peak: 0 });
    });
});
