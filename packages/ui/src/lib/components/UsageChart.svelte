<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  CPU and memory over time, as two plots that share one time axis and one
  readout. It only knows points and a time range, not whose they are. The
  headline reads the newest value, or the moment pointed at (arrow keys work
  too). The line breaks where nothing was measured.
-->
<script lang="ts">
    import type { UsagePoint } from "@runwisp/common";
    import { formatBytes, formatDuration } from "../utils/format.js";
    import {
        formatChartTime,
        formatCpu,
        nearestPoint,
        niceCeil,
        niceCeilBytes,
        pointIndexAt,
        stretchLine,
        usageStretches,
    } from "../utils/usage-series.js";

    interface Props {
        /** Oldest first. */
        points: UsagePoint[];
        /** The time range across the width, in Unix milliseconds. */
        from: number;
        to: number;
        /** True while more is still coming: the newest value gets the "now" dot. */
        live?: boolean;
    }

    let { points, from, to, live = false }: Props = $props();

    const uid = $props.id();

    const WIDTH = 400;
    const HEIGHT = 56;
    // Below 1% of the machine the scale stays put, so idle noise doesn't look like work.
    const MIN_CPU_SCALE = 1;

    let span = $derived(Math.max(1, to - from));
    let stretches = $derived(usageStretches(points));
    let hoveredAt = $state<number | undefined>(undefined);
    let pickedIndex = $derived.by(() => {
        if (hoveredAt === undefined) return undefined;
        const index = pointIndexAt(points, hoveredAt);
        return index < 0 ? undefined : index;
    });
    let picked = $derived(pickedIndex === undefined ? undefined : points[pickedIndex]);
    let newest = $derived(points.at(-1));

    const share = (at: number) => Math.min(1, Math.max(0, (at - from) / span));
    const middle = (p: UsagePoint) => (p.startAt + p.endAt) / 2;

    interface Plot {
        label: string;
        color: string;
        value: (p: UsagePoint) => number;
        format: (value: number) => string;
        peak: number;
        top: number;
    }
    let plots = $derived.by((): Plot[] => {
        const cpuPeak = Math.max(0, ...points.map((p) => p.cpuPercent));
        const memoryPeak = Math.max(0, ...points.map((p) => p.memoryBytes));
        return [
            {
                label: "CPU",
                color: "text-chart-good",
                value: (p) => p.cpuPercent,
                format: formatCpu,
                peak: cpuPeak,
                top: Math.min(100, niceCeil(Math.max(cpuPeak, MIN_CPU_SCALE))),
            },
            {
                label: "RAM",
                color: "text-info",
                value: (p) => p.memoryBytes,
                format: formatBytes,
                peak: memoryPeak,
                top: niceCeilBytes(memoryPeak),
            },
        ];
    });

    const height = (plot: Plot, p: UsagePoint) => HEIGHT * (1 - plot.value(p) / plot.top);

    /** The stretch of time a point covers: "12:04:10 (2s)". */
    function when(p: UsagePoint): string {
        return `${formatChartTime(p.startAt, span)} (${formatDuration(p.endAt - p.startAt)})`;
    }

    function describe(p: UsagePoint | undefined): string {
        if (!p) return "";
        return [
            when(p),
            ...plots.map((plot) => plot.label + " " + plot.format(plot.value(p))),
        ].join(", ");
    }

    function pointAt(event: PointerEvent & { currentTarget: HTMLElement }): void {
        const box = event.currentTarget.getBoundingClientRect();
        const index = nearestPoint(points, from + ((event.clientX - box.left) / box.width) * span);
        hoveredAt = index < 0 ? undefined : points[index]?.startAt;
    }

    // A mouse reads while it is over the plot. A tap or a drag keeps its moment
    // (a lifted finger leaves at once) until a tap lands outside every plot.
    function leave(event: PointerEvent): void {
        if (event.pointerType === "mouse") hoveredAt = undefined;
    }

    function tapOutside(event: PointerEvent): void {
        if (event.target instanceof Element && event.target.closest("[data-usage-plot]")) return;
        if (event.pointerType !== "mouse") hoveredAt = undefined;
    }
</script>

<svelte:window onpointerdown={tapOutside} />

<div
    class="group/usage relative font-mono text-[11px] leading-4 text-on-surface-faint tabular-nums"
>
    <div class="grid grid-cols-1 gap-x-6 gap-y-3 @xl:grid-cols-2">
        {#each plots as plot (plot.label)}
            {@const read = picked ?? newest}
            <div data-testid="usage-plot-{plot.label.toLowerCase()}">
                <div class="mr-16 mb-1.5 flex flex-wrap items-baseline gap-x-2 whitespace-nowrap">
                    <span class="text-xs text-on-surface-muted">{plot.label}</span>
                    <span class="text-[15px] leading-5 font-semibold text-on-surface">
                        {read ? plot.format(plot.value(read)) : ""}
                    </span>
                    <span>
                        {#if picked}
                            {when(picked)}
                        {:else if live}
                            latest
                        {:else}
                            at the end
                        {/if}
                    </span>
                    <span class="ml-auto">peak {plot.format(plot.peak)}</span>
                </div>
                <div class="flex gap-2">
                    <!-- The range input below is the keyboard way to this readout. -->
                    <!-- svelte-ignore a11y_no_static_element_interactions -->
                    <div
                        class="relative min-w-0 flex-1 touch-pan-y border-b border-outline-hover group-has-[input:focus-visible]/usage:ring-2 group-has-[input:focus-visible]/usage:ring-ring group-has-[input:focus-visible]/usage:ring-offset-2 {plot.color}"
                        style:height="{String(HEIGHT)}px"
                        data-usage-plot
                        onpointermove={pointAt}
                        onpointerdown={pointAt}
                        onpointerleave={leave}
                    >
                        <div
                            class="absolute inset-x-0 top-0 border-t border-dashed border-outline"
                        ></div>
                        <div
                            class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"
                        ></div>
                        <svg
                            viewBox="0 0 {String(WIDTH)} {String(HEIGHT)}"
                            preserveAspectRatio="none"
                            class="absolute inset-0 size-full"
                            aria-hidden="true"
                        >
                            <defs>
                                <linearGradient
                                    id="usage-fade-{uid}-{plot.label}"
                                    x1="0"
                                    y1="0"
                                    x2="0"
                                    y2={HEIGHT}
                                    gradientUnits="userSpaceOnUse"
                                >
                                    <stop
                                        offset="0"
                                        stop-color="currentColor"
                                        stop-opacity="0.22"
                                    />
                                    <stop offset="1" stop-color="currentColor" stop-opacity="0" />
                                </linearGradient>
                            </defs>
                            {#each stretches as stretch (stretch[0]?.startAt)}
                                {@const line = stretchLine(
                                    stretch,
                                    (at) => share(at) * WIDTH,
                                    (p) => height(plot, p),
                                )}
                                {@const start = share(stretch[0]?.startAt ?? from) * WIDTH}
                                {@const end = share(stretch.at(-1)?.endAt ?? to) * WIDTH}
                                <path
                                    d="M{String(start)},{String(HEIGHT)} L{line} L{String(
                                        end,
                                    )},{String(HEIGHT)} Z"
                                    fill="url(#usage-fade-{uid}-{plot.label})"
                                />
                                <path
                                    d="M{line}"
                                    fill="none"
                                    stroke="currentColor"
                                    stroke-width="1.5"
                                    stroke-linejoin="round"
                                    stroke-linecap="round"
                                    vector-effect="non-scaling-stroke"
                                />
                            {/each}
                        </svg>
                        {#if picked}
                            <div
                                class="absolute inset-y-0 border-l border-outline-hover"
                                style:left="{String(share(middle(picked)) * 100)}%"
                            ></div>
                        {/if}
                        {#if picked ?? (live && newest)}
                            {@const at = picked ? middle(picked) : (newest?.endAt ?? to)}
                            {@const p = picked ?? newest}
                            {#if p}
                                <span
                                    class="absolute size-[7px] -translate-x-1/2 -translate-y-1/2 rounded-full bg-current ring-2 ring-surface-raised"
                                    style:left="{String(share(at) * 100)}%"
                                    style:top="{String(height(plot, p))}px"
                                ></span>
                            {/if}
                        {/if}
                    </div>
                    <span class="-mt-2 w-14 shrink-0 whitespace-nowrap">
                        {plot.format(plot.top)}
                    </span>
                </div>
                <div class="mt-1 mr-16 flex justify-between">
                    <span>{formatChartTime(from, span)}</span>
                    <span>{formatChartTime(to, span)}</span>
                </div>
            </div>
        {/each}
    </div>
    {#if points.length > 0}
        <input
            type="range"
            class="sr-only"
            aria-label="Moment in the CPU and memory history"
            aria-valuetext={describe(picked ?? newest)}
            min="0"
            max={points.length - 1}
            bind:value={
                () => pickedIndex ?? points.length - 1,
                (index) => (hoveredAt = points[index]?.startAt)
            }
            onfocus={() => (hoveredAt = points.at(-1)?.startAt)}
            onblur={() => (hoveredAt = undefined)}
        />
    {/if}
</div>
