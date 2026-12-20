<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  A line over a faint area, with a dot on the newest value. With `capacity`
  the samples fill the right-hand end of that many slots, so a short history
  starts part way across instead of being padded with invented zeros. With
  `points` instead of `data`, each value sits where its time falls in
  `from`..`to`, and a gap longer than the samples' own spacing breaks the line.
-->
<script lang="ts">
    import { gapThreshold, timedStretches, type TimedValue } from "../utils/timed-series.js";

    interface Props {
        /** Values newest last, one slot each; unused when `points` is set. */
        data?: number[];
        /** Slots across the width; the data fills the right-hand end, newest last. */
        capacity?: number;
        /** Values at their times, oldest first; the width is then `from`..`to`. */
        points?: TimedValue[];
        /** The time range across the width with `points`, Unix ms; defaults to theirs. */
        from?: number;
        to?: number;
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
        data = [],
        capacity,
        points,
        from,
        to,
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

    const y = (v: number) => height - (Math.min(Math.max(v, 0), max) / max) * height;

    /** The line's unbroken stretches, as viewBox coordinates. */
    let stretches = $derived.by((): { x: number; y: number }[][] => {
        if (!points) {
            const slots = Math.max(capacity ?? 0, data.length, 2);
            const offset = slots - data.length;
            const coords = data.map((v, i) => ({
                x: ((offset + i) / (slots - 1)) * viewBoxW,
                y: y(v),
            }));
            return coords.length > 0 ? [coords] : [];
        }
        const start = from ?? points[0]?.at ?? 0;
        const span = Math.max(1, (to ?? points.at(-1)?.at ?? start) - start);
        const x = (at: number) => Math.min(1, Math.max(0, (at - start) / span)) * viewBoxW;
        return timedStretches(points, gapThreshold(points)).map((stretch) =>
            stretch.map((p) => ({ x: x(p.at), y: y(p.value) })),
        );
    });

    let paths = $derived(
        stretches.map((coords) => {
            const pairs = coords.map((p) => `${p.x.toFixed(1)},${p.y.toFixed(1)}`);
            const first = coords[0];
            const last = coords.at(-1);
            // A lone sample is a zero-length segment: its round caps draw a dot.
            const line = "M" + [...pairs, ...(pairs.length === 1 ? pairs : [])].join(" L");
            const area =
                first && last && coords.length >= 2
                    ? `${line} L${last.x.toFixed(1)},${String(height)} L${first.x.toFixed(1)},${String(height)} Z`
                    : "";
            return { line, area };
        }),
    );

    let last = $derived(stretches.at(-1)?.at(-1));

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
        {#if paths.some((p) => p.area)}
            <!-- The area fades out toward the baseline, so where the history
                 starts reads as a soft edge, not a block. -->
            <defs>
                <linearGradient id={fadeId} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0" stop-color={resolvedFill} stop-opacity={resolvedFillOpacity} />
                    <stop offset="1" stop-color={resolvedFill} stop-opacity="0" />
                </linearGradient>
            </defs>
        {/if}
        {#each paths as path, i (i)}
            {#if path.area}
                <path d={path.area} fill="url(#{fadeId})" />
            {/if}
            <path
                d={path.line}
                fill="none"
                stroke="currentColor"
                stroke-width="1.5"
                stroke-linejoin="round"
                stroke-linecap="round"
                vector-effect="non-scaling-stroke"
            />
        {/each}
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
