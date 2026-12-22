<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  The frame of one measure over time, shared by UsageChart and
  StackedUsageChart: the headline, dashed hairlines at the top and half, a round
  top value on the right and the times below. What is drawn inside is the
  caller's; `onpoint` tells it the time under the pointer.
-->
<script lang="ts">
    import type { Snippet } from "svelte";
    import { formatChartTime } from "../utils/usage-series.js";

    interface Props {
        label: string;
        /** The headline: the value at the moment read. */
        value: string;
        /** After the headline value: "of 8 GB". */
        capacity?: string;
        /** The moment pointed at; without one the headline reads the newest value. */
        moment: string | undefined;
        live: boolean;
        peak: string;
        /** The value of the top gridline. */
        top: string;
        /** The time range across the width, Unix ms. */
        from: number;
        to: number;
        height: number;
        /** The plot's width in px, to bind. */
        width?: number;
        class?: string;
        testid: string;
        /** Called with the time pointed at, Unix ms, or undefined when the pointer lets go. */
        onpoint: (at: number | undefined) => void;
        children: Snippet;
    }

    let {
        label,
        value,
        capacity = "",
        moment,
        live,
        peak,
        top,
        from,
        to,
        height,
        width = $bindable(0),
        class: className = "",
        testid,
        onpoint,
        children,
    }: Props = $props();

    function pointAt(event: PointerEvent & { currentTarget: HTMLElement }): void {
        const box = event.currentTarget.getBoundingClientRect();
        onpoint(from + ((event.clientX - box.left) / box.width) * (to - from));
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
</script>

<svelte:window onpointerdown={tapOutside} />

<div data-testid={testid}>
    <div class="mr-16 mb-1.5 flex flex-wrap items-baseline gap-x-2 whitespace-nowrap">
        <span class="text-xs text-on-surface-muted">{label}</span>
        <span class="text-[15px] leading-5 font-semibold text-on-surface">{value}</span>
        {#if capacity}<span>{capacity}</span>{/if}
        <span>{moment ?? (live ? "latest" : "at the end")}</span>
        <span class="ml-auto">peak {peak}</span>
    </div>
    <div class="flex gap-2">
        <!-- The chart's range input is the keyboard way to this readout. -->
        <!-- svelte-ignore a11y_no_static_element_interactions -->
        <div
            class="relative min-w-0 flex-1 touch-pan-y border-b border-outline-hover group-has-[input:focus-visible]/usage:ring-2 group-has-[input:focus-visible]/usage:ring-ring group-has-[input:focus-visible]/usage:ring-offset-2 {className}"
            style:height="{String(height)}px"
            data-usage-plot
            bind:clientWidth={width}
            onpointermove={pointAt}
            onpointerdown={pointAt}
            onpointerleave={leave}
        >
            <div class="absolute inset-x-0 top-0 border-t border-dashed border-outline"></div>
            <div class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"></div>
            {@render children()}
        </div>
        <span class="-mt-2 w-14 shrink-0 whitespace-nowrap">{top}</span>
    </div>
    <div class="mt-1 mr-16 flex justify-between">
        <span>{formatChartTime(from, to - from)}</span>
        <span>{formatChartTime(to, to - from)}</span>
    </div>
</div>
