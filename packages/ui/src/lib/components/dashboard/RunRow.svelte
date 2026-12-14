<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { displayStatus, type Run } from "@runwisp/common";
    import TriggerIcon from "./TriggerIcon.svelte";
    import { devicePixelRatio } from "svelte/reactivity/window";
    import { RUN_STATUS_CONFIG } from "./status-config.js";
    import { humanizeStatus } from "./run-filters.js";
    import {
        runRetryLabel,
        runRowReadout,
        runExitLabel,
        skipRowTitle,
        runUsageAmounts,
        runUsageLabel,
        runDurationMs,
        usageLevel,
        highlightParts,
        formatLines,
        outputUnusual,
        runOutputLabel,
        runOutputLines,
        type OutputScale,
        type RunUsageScale,
    } from "./run-helpers.js";
    import type { RunOutputMatch } from "./types.js";
    import {
        formatFullDateTime,
        formatTimeHM,
        formatRunDay,
        formatAge,
        formatBytes,
        formatDuration,
    } from "../../utils/format.js";

    let {
        run,
        active,
        suffix,
        showTaskName,
        match,
        outputQuery,
        bulkActions,
        selectionActive,
        usage,
        output,
        durationUsual,
        now,
        onselect,
        onshiftselect,
    }: {
        run: Run;
        active: boolean;
        /** Instance suffix of a multi-instance service ("" otherwise). */
        suffix: string;
        showTaskName: boolean;
        /** First output line that matched the active search, if any. */
        match: RunOutputMatch | undefined;
        outputQuery: string;
        bulkActions: boolean;
        selectionActive: boolean;
        /**
         * The task's usage scale when the rail shows CPU/RAM bars, null while
         * no run has usage yet (rows keep the bars' room), undefined for none.
         */
        usage: RunUsageScale | null | undefined;
        /** The task's output scale for the rail's third bar, undefined for none. */
        output: OutputScale | undefined;
        /** The task's usual run duration in ms, undefined for none. */
        durationUsual: number | undefined;
        /** The clock the start's age ("5m ago") counts from. */
        now: Date;
        onselect: (runId: string) => void;
        /** Shift+click: extend the bulk selection to this row instead of opening it. */
        onshiftselect?: ((runId: string) => void) | undefined;
    } = $props();

    const dstatus = $derived(displayStatus(run.status, run.endReason));
    const config = $derived(RUN_STATUS_CONFIG[dstatus]);
    const running = $derived(run.status === "running");
    const startedAt = $derived(run.startedAt ?? run.createdAt);
    const day = $derived(formatRunDay(startedAt, now));
    const retry = $derived(runRetryLabel(run));
    // A streak of skips shows as one row, "skipped 58×", with its pace as the readout.
    const statusWord = $derived(
        humanizeStatus(dstatus) + (run.skipStreak ? " " + String(run.skipStreak.count) + "×" : ""),
    );
    const skipTitle = $derived(skipRowTitle(run, formatFullDateTime));
    const amounts = $derived(usage ? runUsageAmounts(run) : undefined);
    const lines = $derived(output ? runOutputLines(run) : undefined);
    const barsTitle = $derived(
        [
            [runUsageLabel(run), runOutputLabel(run)].filter(Boolean).join(" · "),
            [
                usage &&
                    `CPU ${formatDuration(usage.usual.cpu)} · RAM ${formatBytes(usage.usual.ram)}`,
                output?.band &&
                    `${formatLines(output.band.p10)} to ${formatLines(output.band.p90)}`,
            ]
                .filter(Boolean)
                .join(" · "),
        ]
            .filter(Boolean)
            .join(". Usual for this task: "),
    );
    // The readout shows the duration only for runs that didn't fail; a failed
    // one shows its exit code, which stays plain.
    const durationMs = $derived(
        durationUsual === undefined || dstatus === "failed" || dstatus === "crashed"
            ? undefined
            : runDurationMs(run),
    );
    const durationLevel = $derived(
        durationMs === undefined || durationUsual === undefined
            ? 0
            : usageLevel(durationMs, durationUsual, "duration"),
    );
    const readoutTitle = $derived(
        [
            skipTitle,
            (dstatus === "failed" || dstatus === "crashed") && runExitLabel(run),
            retry,
            durationLevel > 0 &&
                durationUsual !== undefined &&
                `Usual for this task: ${formatDuration(durationUsual)}`,
        ]
            .filter(Boolean)
            .join(". ") || undefined,
    );
    const READOUT_COLOR = [
        "text-on-surface-faint",
        "text-warning-soft-text",
        "text-danger-soft-text",
    ];
    const tight = $derived(usage === undefined ? "" : "@max-[19rem]:hidden");
    // Gauge ink per usage level: quiet grey when usual, amber/red (and glowing) when not.
    const LEVEL_COLOR = ["text-on-surface-muted", "text-warning-surface", "text-danger-surface"];
    // The meter is a few pixels tall, so it is an SVG drawn in whole device
    // pixels: CSS lengths snap to 1/64px, so at a fractional scale (125%,
    // 150%) HTML cells and gaps drift onto uneven pixel rows.
    const dpr = $derived(devicePixelRatio.current ?? 1);
    const led = $derived.by(() => {
        const px = (css: number, min: number): number => Math.max(min, Math.round(css * dpr));
        const cell = px(2, 2);
        const gap = px(1, 1);
        const w = px(4, 3);
        const colGap = px(2, 1);
        return {
            cell,
            gap,
            w,
            step: w + colGap,
            width: 3 * w + 2 * colGap,
            height: 5 * cell + 4 * gap,
        };
    });
    // The SVG box is whole CSS pixels (exact in layout, so the drawing's
    // scale is exactly 1) with a device pixel of margin all round: it sits at
    // a fractional position and its edge could round away a cell's outer row.
    const ledBox = $derived({
        w: Math.ceil((led.width + 2) / dpr),
        h: Math.ceil((led.height + 2) / dpr),
    });
    /** One gauge per slot (CPU, RAM, lines): lit cells out of five, and its level. */
    type Gauge = { lit: number; level: 0 | 1 | 2 } | undefined;
    const gauge = (value: number, max: number, level: 0 | 1 | 2): Gauge => ({
        lit: max > 0 ? Math.min(5, Math.max(1, Math.ceil((5 * value) / max))) : 1,
        level,
    });
    const gauges = $derived<Gauge[]>([
        usage && amounts
            ? gauge(amounts.cpu, usage.max.cpu, usageLevel(amounts.cpu, usage.usual.cpu, "cpu"))
            : undefined,
        usage && amounts
            ? gauge(amounts.ram, usage.max.ram, usageLevel(amounts.ram, usage.usual.ram, "ram"))
            : undefined,
        output && lines !== undefined
            ? gauge(lines, output.max, output.band && outputUnusual(lines, output.band) ? 1 : 0)
            : undefined,
    ]);
    // With bulk actions on, the status dot fades out on row hover, or whenever a
    // selection exists, so the row checkbox can take its place over it.
    const dotFade = $derived(
        bulkActions ? (selectionActive ? "opacity-0" : "group-hover/row:opacity-0") : "",
    );
</script>

<button
    class="btn-scale group @container relative my-px w-full rounded-[3px] border text-left select-none {showTaskName
        ? 'px-3 py-[11px]'
        : 'px-3 py-3'} {active
        ? 'border-transparent bevel-primary bevel-emboss'
        : 'border-transparent hover:bevel-neutral hover:bevel-emboss'}"
    aria-current={active ? "true" : undefined}
    onclick={(e) => {
        if (e.shiftKey && onshiftselect) onshiftselect(run.id);
        else onselect(run.id);
    }}
>
    {#if showTaskName}
        <!-- Cross-task /runs variant: two columns, so every row lines up.
                 Left: task name over when and how it started. Right, flush to
                 the edge: the status-coloured outcome over the mono readout,
                 then the usage bars in a fixed slot. -->
        <div class="flex items-center gap-2.5">
            {@render dot()}
            <span class="flex min-w-0 flex-1 flex-col gap-0.5">
                <span
                    class="truncate font-mono text-[13px] leading-5 font-semibold text-on-surface"
                >
                    {run.taskName}{#if suffix}<span class="text-on-surface-muted">
                            {suffix}
                        </span>{/if}
                </span>
                <!-- One line whose parts wrap onto a hidden second line when the
                     row is too narrow, so a part drops whole (retry first, then
                     the age) instead of being cut. -->
                <span
                    class="flex h-lh min-w-0 flex-wrap items-center gap-x-1.5 overflow-hidden font-mono text-2xs whitespace-nowrap text-on-surface-faint"
                    title={formatFullDateTime(startedAt)}
                >
                    <TriggerIcon trigger={run.triggeredBy} />
                    <span class="tabular-nums">
                        {day}
                        <span class="text-on-surface-muted">{formatTimeHM(startedAt)}</span>
                    </span>
                    <span>· {formatAge(startedAt, now)}</span>
                    {#if retry}
                        <span class="rounded-[3px] bg-surface-sunken px-1">{retry}</span>
                    {/if}
                </span>
            </span>
            <span class="flex shrink-0 flex-col items-end gap-0.5">
                <span class="font-mono text-[12px] font-semibold {config.color}">
                    {statusWord}
                </span>
                <span class="flex items-center gap-2">
                    {@render usageBars()}
                    <span
                        class="min-w-[6ch] text-right font-mono text-2xs {READOUT_COLOR[
                            durationLevel
                        ]} tabular-nums"
                        title={readoutTitle}
                    >
                        {runRowReadout(run, dstatus)}
                    </span>
                </span>
            </span>
        </div>
    {:else}
        <!-- Task-rail variant (artifact ".run"): a single dense line,
                 date, time · outcome, with a mono exit/duration readout.
                 leading-tight matches the artifact's ~1.2 line-height so the
                 (descender-less) text optically centers instead of riding high
                 inside Tailwind's default 1.5 line box. -->
        <div class="flex items-center gap-[11px] leading-tight">
            {@render dot()}
            <!-- One line whose parts wrap onto a hidden second line when the
                 rail is too narrow, so a part drops whole (the status word
                 first, then the age) instead of being cut. The dot keeps the
                 status colour. -->
            <span
                class="flex h-lh min-w-0 flex-1 flex-wrap items-center gap-x-1.5 overflow-hidden font-mono text-[12.5px] font-semibold tracking-tight whitespace-nowrap tabular-nums"
                title={formatFullDateTime(startedAt)}
            >
                <span class="text-on-surface">
                    <span class="text-on-surface-muted">{day}</span>
                    {formatTimeHM(startedAt)}
                </span>
                <span class="text-2xs font-normal text-on-surface-faint">
                    {formatAge(startedAt, now)}
                </span>
                <!-- With usage bars a tight rail drops the status word. -->
                <span class={tight}>
                    <span class="text-on-surface-faint">·</span>
                    <span class={config.color}>{statusWord}</span>
                </span>
            </span>
            {#if suffix}
                <!-- Outside the line, so a narrow rail never drops it. -->
                <span
                    class="shrink-0 rounded-[3px] border border-outline bg-surface-raised px-1 font-mono text-[10.5px] leading-[15px] text-on-surface-muted tabular-nums"
                    title="Instance {suffix.slice(1)}"
                >
                    {suffix}
                </span>
            {/if}
            <!-- Outside the line too, in a fixed slot, so the icons form a column. -->
            <span class="flex shrink-0 text-on-surface-faint">
                <TriggerIcon trigger={run.triggeredBy} />
            </span>
            {@render usageBars()}
            <span
                class="min-w-[6ch] shrink-0 text-right font-mono text-[11.5px] {READOUT_COLOR[
                    durationLevel
                ]} tabular-nums"
                title={readoutTitle}
            >
                {runRowReadout(run, dstatus)}
            </span>
        </div>
        {#if match}
            {@const hl = highlightParts(match.text, outputQuery)}
            <div
                class="mt-1.5 truncate rounded-[3px] border border-outline-faint bg-surface-sunken px-2 py-1 font-mono text-2xs text-on-surface-muted"
            >
                {hl.before}<mark
                    class="rounded-[3px] bg-primary-soft px-0.5 text-primary-soft-text"
                >
                    {hl.match}
                </mark>{hl.after}
            </div>
        {/if}
    {/if}
</button>

{#snippet usageBars()}
    {#if usage !== undefined && (amounts || lines !== undefined)}
        <!-- Three upright LED gauges, CPU, RAM and lines printed, five cells
             each lit from the bottom against the task's busiest run. Fixed
             slots, so a run missing one (a non-shell backend has no CPU/RAM)
             keeps the others aligned with its neighbours. -->
        <span class="shrink-0 cursor-help" title={barsTitle} data-testid="run-usage-bars">
            <svg
                class="block overflow-visible"
                width={ledBox.w}
                height={ledBox.h}
                viewBox="-1 -1 {ledBox.w * dpr} {ledBox.h * dpr}"
                preserveAspectRatio="xMinYMin"
                shape-rendering="crispEdges"
                aria-hidden="true"
            >
                {#each gauges as g, col (col)}
                    <!-- A gauge without a reading stays all unlit (a measured
                         one lights at least one cell), so a lone lit column
                         still shows which slot it is. -->
                    {@const lit = g?.lit ?? 0}
                    {@const level = g?.level ?? 0}
                    <g class={LEVEL_COLOR[level]}>
                        {#each { length: 5 }, i (i)}
                            <rect
                                class={i < 5 - lit
                                    ? "led"
                                    : level > 0
                                      ? "led-on led-hot"
                                      : "led-on"}
                                x={col * led.step}
                                y={i * (led.cell + led.gap)}
                                width={led.w}
                                height={led.cell}
                            />
                        {/each}
                    </g>
                {/each}
            </svg>
        </span>
    {:else if usage !== undefined}
        <span class="shrink-0" style:width="{ledBox.w}px" aria-hidden="true"></span>
    {/if}
{/snippet}

{#snippet dot()}
    <span
        class="{config.color} size-[9px] shrink-0 rounded-full bg-current ring-[3px] ring-current/20 {running
            ? 'animate-pulse'
            : ''} {dotFade}"
        aria-hidden="true"
    ></span>
{/snippet}

<style>
    /* Unlit LED cells are a faint hairline tone, lit ones take the level's
       ink, and an unusual level glows like a hot LED. */
    .led {
        fill: var(--color-outline-faint);
    }
    .led-on {
        fill: currentColor;
    }
    .led-hot {
        filter: drop-shadow(0 0 1.5px currentColor);
    }
</style>
