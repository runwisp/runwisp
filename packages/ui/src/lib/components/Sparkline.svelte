<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  A line over a faint area, with a dot on the newest value. With `capacity`
  the samples fill the right-hand end of that many slots, so a short history
  starts part way across instead of being padded with invented zeros.
-->
<script lang="ts">
    interface Props {
        data: number[];
        /** Slots across the width; the data fills the right-hand end, newest last. */
        capacity?: number;
        /** The value at the top edge. */
        max?: number;
        color?: string;
        fillColor?: string;
        fillOpacity?: number;
        height?: number;
        class?: string;
    }

    // `currentColor` by default so the caller can theme us with a Tailwind
    // text-* class, that's the only way to flip on .dark without burning a
    // hardcoded hex in here.
    let {
        data,
        capacity,
        max = 100,
        color = "currentColor",
        fillColor,
        fillOpacity = 0.22,
        height = 40,
        class: className = "",
    }: Props = $props();

    const viewBoxW = 200;
    const uid = $props.id();
    const fadeId = `sparkline-fade-${uid}`;

    let points = $derived.by(() => {
        const slots = Math.max(capacity ?? 0, data.length, 2);
        const offset = slots - data.length;
        return data.map((v: number, i: number) => ({
            x: ((offset + i) / (slots - 1)) * viewBoxW,
            y: height - (Math.min(Math.max(v, 0), max) / max) * height,
        }));
    });

    let pathD = $derived(
        points.map((p, i) => `${i === 0 ? "M" : "L"}${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(" "),
    );

    let fillD = $derived.by(() => {
        const first = points[0];
        const last = points.at(-1);
        if (!first || !last || points.length < 2) return "";
        return `${pathD} L${last.x.toFixed(1)},${String(height)} L${first.x.toFixed(1)},${String(height)} Z`;
    });

    let last = $derived(points.at(-1));

    // Use `fill-opacity` rather than appending "18" to a hex, that trick
    // breaks for `currentColor` / `oklch()` / `var(...)` values.
    let resolvedFill = $derived(fillColor ?? color);
    let resolvedFillOpacity = $derived(fillColor === undefined ? fillOpacity : 1);
</script>

<div class="relative w-full {className}" style:height="{String(height)}px" style:color>
    <!-- The viewBox stretches to the width; non-scaling-stroke keeps the line
         an even 1.5px however wide the card is. -->
    <svg
        viewBox="0 0 {viewBoxW} {height}"
        preserveAspectRatio="none"
        class="absolute inset-0 size-full overflow-visible"
        aria-hidden="true"
    >
        {#if points.length >= 2}
            <!-- The area fades out toward the baseline, so where the history
                 starts reads as a soft edge, not a block. -->
            <defs>
                <linearGradient id={fadeId} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0" stop-color={resolvedFill} stop-opacity={resolvedFillOpacity} />
                    <stop offset="1" stop-color={resolvedFill} stop-opacity="0" />
                </linearGradient>
            </defs>
            <path d={fillD} fill="url(#{fadeId})" />
            <path
                d={pathD}
                fill="none"
                stroke="currentColor"
                stroke-width="1.5"
                stroke-linejoin="round"
                stroke-linecap="round"
                vector-effect="non-scaling-stroke"
            />
        {/if}
    </svg>
    {#if last}
        <span
            class="absolute size-[7px] -translate-x-1/2 -translate-y-1/2 rounded-full bg-current ring-2 ring-surface-raised"
            style:left="{String((last.x / viewBoxW) * 100)}%"
            style:top="{String(last.y)}px"
            aria-hidden="true"
        ></span>
    {/if}
</div>
