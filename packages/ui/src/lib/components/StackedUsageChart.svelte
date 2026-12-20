<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  One measure of the machine over time, stacked by what uses it: a band per
  layer, bottom up, and the machine's total as a line above them, so the space
  between is everything else. The same plot as UsageChart (dashed hairlines at
  the top and half, a round top value on the right, times below). The moment
  pointed at is the caller's: `hoveredAt` is the start of its bucket, shared
  with the other measure's chart, and `onpoint` reports a new one.
-->
<script lang="ts">
    import { formatDuration } from "../utils/format.js";
    import { formatChartTime, niceCeil } from "../utils/usage-series.js";
    import {
        bucketIndexAt,
        bucketStretches,
        chartTop,
        nearestBucket,
        stackTops,
        type UsageLayer,
        type UsageMetric,
    } from "../utils/usage-stack.js";

    interface Props {
        label: string;
        metric: UsageMetric;
        /** Start of each bucket, Unix ms; a jump bigger than step is a gap. */
        times: number[];
        step: number;
        from: number;
        to: number;
        /** Bottom up. */
        layers: UsageLayer[];
        /** The whole machine, per bucket. */
        total: number[];
        /** Draw the machine's line and scale to it; off, the plot scales to the stack. */
        showTotal?: boolean;
        format: (value: number) => string;
        /** Rounds a peak up to the top gridline. */
        ceil?: (peak: number) => number;
        /** Lowest top gridline, so idle noise doesn't fill the plot. */
        minScale?: number;
        /** Highest top gridline: what the machine has. Memory may pass it; CPU stays capped. */
        maxScale?: number;
        /** After the headline value: "of 8 GB". */
        capacity?: string;
        live?: boolean;
        /** Holds the keyboard slider; off for a chart that shares `hoveredAt` with one that does. */
        slider?: boolean;
        /** What else the slider reads at a bucket, after this chart's value: the other measure's. */
        readAlso?: (index: number) => string;
        /** Unix ms of the start of the bucket pointed at. */
        hoveredAt?: number | undefined;
        /** Called with the start of the bucket this chart points at, or undefined when it lets go. */
        onpoint: (at: number | undefined) => void;
    }

    let {
        label,
        metric,
        times,
        step,
        from,
        to,
        layers,
        total,
        showTotal = true,
        format,
        ceil = niceCeil,
        minScale = 0,
        maxScale = Infinity,
        capacity = "",
        live = false,
        slider = true,
        readAlso,
        hoveredAt,
        onpoint,
    }: Props = $props();

    const uid = $props.id();
    const WIDTH = 400;
    const HEIGHT = 120;

    let span = $derived(Math.max(1, to - from));
    let n = $derived(times.length);
    let tops = $derived(stackTops(layers, metric, n));
    let stretches = $derived(bucketStretches(times, step));
    // What the headline reads: the machine, or with it hidden the stack.
    let shown = $derived(showTotal ? total : (tops.at(-1) ?? []));
    let peak = $derived(Math.max(0, ...shown));
    let highest = $derived(Math.max(peak, ...(tops.at(-1) ?? []), 0));
    let top = $derived(chartTop(metric, highest, maxScale, ceil, minScale));
    let picked = $derived.by(() => {
        if (hoveredAt === undefined) return undefined;
        const index = bucketIndexAt(times, step, hoveredAt);
        return index < 0 ? undefined : index;
    });
    let read = $derived(picked ?? (n > 0 ? n - 1 : undefined));
    // The plot stretches the viewBox sideways; the hatch undoes that to stay at 45°.
    let plotWidth = $state(0);
    let hatchScale = $derived(plotWidth > 0 ? WIDTH / plotWidth : 1);

    const x = (at: number) => (Math.min(1, Math.max(0, (at - from) / span)) * WIDTH).toFixed(1);
    const y = (value: number) => (HEIGHT * (1 - value / top)).toFixed(1);

    /** `x,y` pairs along one edge of a stretch: flat from its start to the first middle, and so on. */
    function edge(values: readonly number[], first: number, last: number): string[] {
        const pairs = [x(times[first] ?? from) + "," + y(values[first] ?? 0)];
        for (let i = first; i <= last; i++) {
            pairs.push(x((times[i] ?? 0) + step / 2) + "," + y(values[i] ?? 0));
        }
        pairs.push(x((times[last] ?? 0) + step) + "," + y(values[last] ?? 0));
        return pairs;
    }

    function band(index: number, first: number, last: number): string {
        const upper = edge(tops[index] ?? [], first, last);
        const lower = index > 0 ? edge(tops[index - 1] ?? [], first, last) : edge([], first, last);
        return "M" + upper.join(" L") + " L" + lower.reverse().join(" L") + " Z";
    }

    function pointAt(event: PointerEvent & { currentTarget: HTMLElement }): void {
        const box = event.currentTarget.getBoundingClientRect();
        const index = nearestBucket(
            times,
            step,
            from + ((event.clientX - box.left) / box.width) * span,
        );
        onpoint(index < 0 ? undefined : times[index]);
    }

    // A mouse reads while it is over the plot. A tap or a drag keeps its moment
    // (a lifted finger leaves at once) until a tap lands outside every plot.
    function leave(event: PointerEvent): void {
        if (event.pointerType === "mouse") onpoint(undefined);
    }

    function tapOutside(event: PointerEvent): void {
        if (event.target instanceof Element && event.target.closest("[data-usage-plot]")) return;
        if (event.pointerType !== "mouse") onpoint(undefined);
    }

    function when(i: number): string {
        return formatChartTime(times[i] ?? 0, span) + " (" + formatDuration(step) + ")";
    }
</script>

<svelte:window onpointerdown={tapOutside} />

<div
    class="group/usage font-mono text-[11px] leading-4 text-on-surface-faint tabular-nums"
    data-testid="stacked-usage-{metric}"
>
    <div class="mr-16 mb-1.5 flex flex-wrap items-baseline gap-x-2 whitespace-nowrap">
        <span class="text-xs text-on-surface-muted">{label}</span>
        <span class="text-[15px] leading-5 font-semibold text-on-surface">
            {read === undefined ? "" : format(shown[read] ?? 0)}
        </span>
        {#if capacity && showTotal}<span>{capacity}</span>{/if}
        <span>
            {#if picked !== undefined}
                {when(picked)}
            {:else if live}
                latest
            {:else}
                at the end
            {/if}
        </span>
        <span class="ml-auto">peak {format(peak)}</span>
    </div>
    <div class="flex gap-2">
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
            class="relative min-w-0 flex-1 touch-pan-y border-b border-outline-hover group-has-[input:focus-visible]/usage:ring-2 group-has-[input:focus-visible]/usage:ring-ring group-has-[input:focus-visible]/usage:ring-offset-2"
            style:height="{String(HEIGHT)}px"
            data-usage-plot
            bind:clientWidth={plotWidth}
            onpointermove={pointAt}
            onpointerdown={pointAt}
            onpointerleave={leave}
        >
            <div class="absolute inset-x-0 top-0 border-t border-dashed border-outline"></div>
            <div class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"></div>
            <svg
                viewBox="0 0 {String(WIDTH)} {String(HEIGHT)}"
                preserveAspectRatio="none"
                class="absolute inset-0 size-full"
                aria-hidden="true"
            >
                {#each layers as layer, index (layer.key)}
                    <g class={layer.color}>
                        {#if layer.hatched}
                            <!-- Inside the layer's group so currentColor is the layer's colour:
                                 a pattern takes it from where it sits, not where it's used. -->
                            <pattern
                                id="usage-hatch-{uid}-{String(index)}"
                                width="4"
                                height="4"
                                patternUnits="userSpaceOnUse"
                                patternTransform="scale({String(hatchScale)} 1) rotate(45)"
                            >
                                <rect width="4" height="4" class="fill-outline-faint" />
                                <line
                                    x1="0"
                                    y1="0"
                                    x2="0"
                                    y2="4"
                                    stroke="currentColor"
                                    stroke-width="2"
                                />
                            </pattern>
                        {/if}
                        {#each stretches as [first, last] (first)}
                            <path
                                d={band(index, first, last)}
                                fill={layer.hatched
                                    ? `url(#usage-hatch-${uid}-${String(index)})`
                                    : "currentColor"}
                            />
                        {/each}
                    </g>
                {/each}
                <g class="text-on-surface-muted" class:hidden={!showTotal}>
                    {#each stretches as [first, last] (first)}
                        <path
                            d={"M" + edge(total, first, last).join(" L")}
                            fill="none"
                            stroke="currentColor"
                            stroke-width="1.5"
                            stroke-linejoin="round"
                            vector-effect="non-scaling-stroke"
                        />
                    {/each}
                </g>
            </svg>
            {#if picked !== undefined}
                <div
                    class="absolute inset-y-0 border-l border-on-surface-muted"
                    style:left="{String(
                        ((Math.min(Math.max((times[picked] ?? 0) + step / 2, from), to) - from) /
                            span) *
                            100,
                    )}%"
                ></div>
            {/if}
        </div>
        <span class="-mt-2 w-14 shrink-0 whitespace-nowrap">{format(top)}</span>
    </div>
    <div class="mt-1 mr-16 flex justify-between">
        <span>{formatChartTime(from, span)}</span>
        <span>{formatChartTime(to, span)}</span>
    </div>
    {#if slider && n > 0}
        <input
            type="range"
            class="sr-only"
            aria-label="Moment in the history"
            aria-valuetext={read === undefined
                ? ""
                : [when(read), label + " " + format(shown[read] ?? 0), readAlso?.(read)]
                      .filter(Boolean)
                      .join(", ")}
            min="0"
            max={n - 1}
            bind:value={() => picked ?? n - 1, (index) => onpoint(times[index])}
            onfocus={() => onpoint(times.at(-1))}
            onblur={() => onpoint(undefined)}
        />
    {/if}
</div>
