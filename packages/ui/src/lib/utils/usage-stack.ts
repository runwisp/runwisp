// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import type { UsageHistory } from "@runwisp/common";

/**
 * Tailwind text colour of each categorical slot, in the order they are handed
 * out: one task each, the rest share "Other tasks".
 */
const CHART_SERIES_COLORS = [
    "text-chart-1",
    "text-chart-2",
    "text-chart-3",
    "text-chart-4",
    "text-chart-5",
    "text-chart-6",
] as const;

export type UsageMetric = "cpu" | "memory";

/** One layer of a stacked chart, a value per bucket of each measure. */
export interface UsageLayer {
    key: string;
    label: string;
    /** Tailwind text colour; the plot draws in currentColor. */
    color: string;
    /** Drawn hatched: a second grey that must read apart from the first. */
    hatched: boolean;
    /** Task names this layer is, for links; empty for RunWisp. */
    tasks: string[];
    cpu: number[];
    memory: number[];
}

function average(values: readonly number[]): number {
    return values.length === 0 ? 0 : values.reduce((sum, v) => sum + v, 0) / values.length;
}

function sum(rows: readonly (readonly number[])[], length: number): number[] {
    const out = Array.from({ length }, () => 0);
    for (const row of rows) {
        row.forEach((v, i) => (out[i] = (out[i] ?? 0) + v));
    }
    return out;
}

/**
 * The layers of the machine history, bottom up: RunWisp, then the tasks that
 * hold the biggest share of CPU and memory together (coloured in `order`, the
 * config's task order, so a task keeps its colour while the set stays), then
 * every other task as one grey layer.
 */
export function usageLayers(history: UsageHistory, order: readonly string[]): UsageLayer[] {
    const n = history.times?.length ?? 0;
    const hostCpu = Math.max(average(history.host.cpu ?? []), 1);
    const hostMemory = Math.max(average(history.host.memory ?? []), 1);
    const tasks = (history.tasks ?? []).map((t) => ({
        name: t.name,
        cpu: t.cpu ?? [],
        memory: t.memory ?? [],
        share: average(t.cpu ?? []) / hostCpu + average(t.memory ?? []) / hostMemory,
    }));
    const rank = (name: string) => {
        const i = order.indexOf(name);
        return i < 0 ? order.length : i;
    };
    const chosen = [...tasks]
        .sort((a, b) => b.share - a.share)
        .slice(0, CHART_SERIES_COLORS.length)
        .sort((a, b) =>
            rank(a.name) === rank(b.name)
                ? a.name.localeCompare(b.name)
                : rank(a.name) - rank(b.name),
        );
    const rest = tasks.filter((t) => !chosen.includes(t));

    const layers: UsageLayer[] = [
        {
            key: "runwisp",
            label: "RunWisp",
            color: "text-chart-other",
            hatched: true,
            tasks: [],
            cpu: history.runwisp.cpu ?? [],
            memory: history.runwisp.memory ?? [],
        },
        ...chosen.map((t, i) => ({
            key: "task:" + t.name,
            label: t.name,
            color: CHART_SERIES_COLORS[i] ?? "text-chart-other",
            hatched: false,
            tasks: [t.name],
            cpu: t.cpu,
            memory: t.memory,
        })),
    ];
    if (rest.length > 0) {
        layers.push({
            key: "other",
            label: rest.length === 1 ? "1 other task" : String(rest.length) + " other tasks",
            color: "text-chart-other",
            hatched: false,
            tasks: rest.map((t) => t.name),
            cpu: sum(
                rest.map((t) => t.cpu),
                n,
            ),
            memory: sum(
                rest.map((t) => t.memory),
                n,
            ),
        });
    }
    return layers;
}

/** Where each layer's band ends, per bucket: a running sum, bottom up. */
export function stackTops(
    layers: readonly UsageLayer[],
    metric: UsageMetric,
    n: number,
): number[][] {
    const below = Array.from({ length: n }, () => 0);
    return layers.map((layer) => {
        const values = layer[metric];
        return below.map((b, i) => (below[i] = b + (values[i] ?? 0)));
    });
}

/** Index ranges [first, last] of buckets that follow one another without a gap. */
export function bucketStretches(times: readonly number[], step: number): [number, number][] {
    const out: [number, number][] = [];
    times.forEach((at, i) => {
        const current = out.at(-1);
        const previous = times[i - 1];
        if (current && previous !== undefined && at - previous <= step) {
            current[1] = i;
        } else {
            out.push([i, i]);
        }
    });
    return out;
}

/** Index of the bucket nearest to `at`, or -1 without buckets. */
export function nearestBucket(times: readonly number[], step: number, at: number): number {
    let best = -1;
    let bestDistance = Infinity;
    times.forEach((t, i) => {
        const distance = Math.abs(t + step / 2 - at);
        if (distance < bestDistance) {
            best = i;
            bestDistance = distance;
        }
    });
    return best;
}

/** Index of the bucket whose stretch covers `at`, or -1. */
export function bucketIndexAt(times: readonly number[], step: number, at: number): number {
    return times.findIndex((start) => at >= start && at < start + step);
}

/**
 * Top gridline of a stacked chart. Memory may pass maxScale because summed RSS
 * counts shared pages once per task; CPU can only pass it by a rounding error,
 * so it stays capped.
 */
export function chartTop(
    metric: UsageMetric,
    highest: number,
    maxScale: number,
    ceil: (peak: number) => number,
    minScale = 0,
): number {
    const rounded = ceil(Math.max(highest, minScale, 1));
    return metric === "memory" && highest > maxScale ? rounded : Math.min(rounded, maxScale);
}

/** Average and highest of a series. */
export function summarize(values: readonly number[]): { average: number; peak: number } {
    return { average: average(values), peak: Math.max(0, ...values) };
}

/** What the machine used beyond RunWisp and the tasks, never below 0. */
export function restOfSystem(history: UsageHistory, metric: UsageMetric): number[] {
    const host = history.host[metric] ?? [];
    const parts = [
        history.runwisp[metric] ?? [],
        ...(history.tasks ?? []).map((t) => t[metric] ?? []),
    ];
    const used = sum(parts, host.length);
    return host.map((v, i) => Math.max(0, v - (used[i] ?? 0)));
}
