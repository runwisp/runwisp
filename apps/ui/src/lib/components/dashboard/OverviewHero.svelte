<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { RadioTower } from "@lucide/svelte";
    import { Card, formatTimeHM } from "@runwisp/ui";
    import type { RunActivity } from "@runwisp/common";
    import { formatCompactCount } from "./overview-format.js";
    import type { TaskOverview } from "./overview.js";
    import {
        activityHours,
        niceCeil,
        sumActivity,
        successPercent,
        taskHealthSlices,
        outcomeSlices,
        SUCCEEDED_COLOR,
        FAILED_COLOR,
        OTHER_COLOR,
        type ActivityCounts,
        type DonutSlice,
    } from "./overview-activity.js";
    import { systemStore } from "$lib/stores";

    // The day at a glance, laid out like a health app's summary: a headline
    // count over a quiet bar chart with its own scale, and beside it two rings,
    // each next to the number it draws. Successes are the calm primary teal and
    // failures the one red thing. Pointing at an hour dims the others and the
    // headline and legend read that hour.
    let {
        tasks,
        totalRuns,
        activity,
    }: {
        tasks: TaskOverview[];
        totalRuns: number;
        /** Runs per hour over the last day; undefined until it loads. */
        activity: RunActivity | undefined;
    } = $props();

    const hours = $derived(activity ? activityHours(activity) : []);
    const dayTotals = $derived(sumActivity(hours));
    const dayRuns = $derived(dayTotals.succeeded + dayTotals.failed + dayTotals.other);
    const scaleTop = $derived(niceCeil(Math.max(0, ...hours.map((h) => h.total))));

    let hovered = $state<number | undefined>();
    const focus = $derived(hovered === undefined ? undefined : hours[hovered]);
    const shown = $derived<ActivityCounts>(focus ?? dayTotals);
    const shownRuns = $derived(shown.succeeded + shown.failed + shown.other);

    interface Outcome {
        key: keyof ActivityCounts;
        label: string;
        color: string;
    }
    const SUCCEEDED: Outcome = { key: "succeeded", label: "succeeded", color: SUCCEEDED_COLOR };
    const FAILED: Outcome = { key: "failed", label: "failed", color: FAILED_COLOR };
    const OTHER: Outcome = { key: "other", label: "other", color: OTHER_COLOR };
    const LEGEND = [SUCCEEDED, FAILED, OTHER];
    // Bar segments top to bottom: failures last, so they sit on the baseline.
    const STACK = [OTHER, SUCCEEDED, FAILED];

    const healthSlices = $derived(taskHealthSlices(tasks));
    const attention = $derived(tasks.filter((t) => t.state === "attention").length);
    const healthy = $derived(tasks.length - attention);
    const success = $derived(successPercent(dayTotals));

    // A few failures in a busy day aren't an alarm: red only below half.
    function successTone(percent: number | undefined): string {
        if (percent === undefined || percent >= 80) return "text-on-surface";
        return percent < 50 ? "text-danger-soft-text" : "text-warning-soft-text";
    }

    function hourRange(start: Date): string {
        return `${formatTimeHM(start)}–${formatTimeHM(new Date(start.getTime() + 3_600_000))}`;
    }

    // Ring geometry in viewBox units. Slices are plain dashes on one circle
    // from 12 o'clock, each as long as its share.
    const RING_BOX = 48;
    const RING_W = 5;
    const RING_R = (RING_BOX - RING_W) / 2;
    const RING_C = 2 * Math.PI * RING_R;

    function ringDashes(slices: DonutSlice[]) {
        const visible = slices.filter((s) => s.value > 0);
        const total = visible.reduce((sum, s) => sum + s.value, 0);
        let offset = 0;
        return visible.map((s) => {
            const length = (s.value / total) * RING_C;
            const dash = { ...s, length, offset };
            offset += length;
            return dash;
        });
    }
</script>

<div class="flex flex-col gap-5">
    {#if systemStore.stationEnabled}
        <p class="flex items-center gap-1.5 text-xs text-on-surface-muted">
            <RadioTower size={12} class="shrink-0 text-info" />
            Managed by RunWisp Station · scheduling handled in the station.
        </p>
    {/if}

    <Card padding="lg" class="flex-1">
        <div class="grid gap-x-6 gap-y-6 md:grid-cols-[minmax(0,1fr)_auto]">
            <div class="min-w-0">
                <!-- Headline: the day's count, or the hovered hour's. -->
                <div class="flex flex-wrap items-end justify-between gap-x-6 gap-y-2">
                    <div>
                        <p class="font-mono text-xs text-on-surface-muted tabular-nums">
                            {focus ? hourRange(focus.start) : "Last 24 hours"}
                        </p>
                        <p class="mt-1 flex items-baseline gap-1.5">
                            <span
                                class="font-mono text-[28px] leading-none font-semibold tracking-[-0.03em] text-on-surface tabular-nums"
                            >
                                {formatCompactCount(shownRuns)}
                            </span>
                            <span class="font-mono text-sm text-on-surface-muted">
                                {shownRuns === 1 ? "run" : "runs"}
                            </span>
                        </p>
                    </div>
                    <ul
                        class="flex items-center gap-4 pb-0.5 font-mono text-xs text-on-surface-muted tabular-nums"
                    >
                        {#each LEGEND as item (item.key)}
                            <li class="flex items-center gap-1.5">
                                <span
                                    class="size-2 rounded-full bg-current {item.color}"
                                    aria-hidden="true"
                                ></span>
                                <span class="font-semibold text-on-surface">
                                    {formatCompactCount(shown[item.key])}
                                </span>
                                {item.label}
                            </li>
                        {/each}
                    </ul>
                </div>

                <!-- Plot: gridlines at half and at the scale's top, labelled on
                     the right; one bar per hour. -->
                <div class="mt-5 flex gap-2">
                    <div class="relative min-w-0 flex-1">
                        <div
                            class="pointer-events-none absolute inset-x-0 top-0 h-24"
                            aria-hidden="true"
                        >
                            <div
                                class="absolute inset-x-0 top-0 border-t border-dashed border-outline"
                            ></div>
                            <div
                                class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"
                            ></div>
                        </div>
                        <div
                            class="relative grid h-24 grid-cols-[repeat(24,minmax(0,1fr))] border-b border-outline-hover"
                            role="img"
                            aria-label="Runs per hour over the last 24 hours: {String(
                                dayTotals.succeeded,
                            )} succeeded, {String(dayTotals.failed)} failed, {String(
                                dayTotals.other,
                            )} other"
                            onpointerleave={() => (hovered = undefined)}
                        >
                            {#each hours as h, i (h.start.getTime())}
                                <!-- The whole column is the hover target, not just the bar. -->
                                <div
                                    class="flex h-full flex-col justify-end px-[17%] {hovered !==
                                        undefined && hovered !== i
                                        ? 'opacity-35'
                                        : ''}"
                                    onpointerenter={() => (hovered = i)}
                                    aria-hidden="true"
                                >
                                    {#if h.total > 0}
                                        <div
                                            class="flex min-h-[3px] flex-col overflow-hidden rounded-t-[3px]"
                                            style:height="{String((100 * h.total) / scaleTop)}%"
                                        >
                                            {#each STACK as part (part.key)}
                                                {#if h[part.key] > 0}
                                                    <span
                                                        class="min-h-[2px] basis-0 bg-current {part.color}"
                                                        style:flex-grow={h[part.key]}
                                                    ></span>
                                                {/if}
                                            {/each}
                                        </div>
                                    {/if}
                                </div>
                            {/each}
                            {#if activity && dayRuns === 0}
                                <p
                                    class="absolute inset-0 flex items-center justify-center text-xs text-on-surface-faint"
                                >
                                    No runs in the last 24 hours
                                </p>
                            {/if}
                        </div>
                        <!-- Hour marks every six hours, at the start of their column; none
                             close enough to "now" to run into it. -->
                        <div
                            class="mt-1.5 grid grid-cols-[repeat(24,minmax(0,1fr))] font-mono text-[10px] text-on-surface-faint tabular-nums"
                            aria-hidden="true"
                        >
                            {#each hours as h, i (h.start.getTime())}
                                <span class="whitespace-nowrap">
                                    {#if i === hours.length - 1}
                                        <span class="block text-right">now</span>
                                    {:else if h.start.getHours() % 6 === 0 && i < hours.length - 3}
                                        {formatTimeHM(h.start)}
                                    {/if}
                                </span>
                            {/each}
                        </div>
                    </div>
                    <div
                        class="relative h-24 w-6 shrink-0 font-mono text-[10px] text-on-surface-faint tabular-nums"
                        aria-hidden="true"
                    >
                        <span class="absolute top-0 -translate-y-1/2">
                            {formatCompactCount(scaleTop)}
                        </span>
                        {#if scaleTop > 1}
                            <span class="absolute top-1/2 -translate-y-1/2">
                                {formatCompactCount(scaleTop / 2)}
                            </span>
                        {/if}
                        <span class="absolute bottom-0 translate-y-1/2">0</span>
                    </div>
                </div>
            </div>

            <!-- Two rings, each beside the number it draws, and the lifetime
                 count under them. -->
            <div
                class="flex flex-col justify-center gap-5 border-t border-outline-faint pt-5 md:border-t-0 md:border-l md:pt-0 md:pl-6"
            >
                <div class="flex flex-row flex-wrap gap-x-8 gap-y-5 md:flex-col">
                    {@render ring(
                        healthSlices,
                        tasks.length > 0 ? String(healthy) : "—",
                        tasks.length > 0 ? `/${String(tasks.length)}` : "",
                        "tasks healthy",
                        attention > 0 ? "text-danger-soft-text" : "text-on-surface",
                    )}
                    {@render ring(
                        outcomeSlices(dayTotals),
                        success === undefined ? "—" : String(success),
                        success === undefined ? "" : "%",
                        "runs succeeded",
                        successTone(success),
                    )}
                </div>
                <p class="font-mono text-xs whitespace-nowrap text-on-surface-faint tabular-nums">
                    {formatCompactCount(totalRuns)} all time · up {systemStore.uptime}
                </p>
            </div>
        </div>
    </Card>
</div>

{#snippet ring(slices: DonutSlice[], value: string, unit: string, label: string, tone: string)}
    <figure class="flex items-center gap-3">
        <svg
            viewBox="0 0 {RING_BOX} {RING_BOX}"
            class="size-11 shrink-0 -rotate-90"
            aria-hidden="true"
        >
            <circle
                cx={RING_BOX / 2}
                cy={RING_BOX / 2}
                r={RING_R}
                fill="none"
                stroke-width={RING_W}
                class="stroke-outline-faint"
            />
            {#each ringDashes(slices) as dash (dash.label)}
                <circle
                    cx={RING_BOX / 2}
                    cy={RING_BOX / 2}
                    r={RING_R}
                    fill="none"
                    stroke="currentColor"
                    stroke-width={RING_W}
                    stroke-dasharray="{dash.length} {RING_C}"
                    stroke-dashoffset={-dash.offset}
                    class={dash.color}
                >
                    <title>{String(dash.value)} {dash.label}</title>
                </circle>
            {/each}
        </svg>
        <figcaption class="min-w-0">
            <span
                class="block font-mono text-xl leading-tight font-semibold tracking-[-0.02em] tabular-nums {tone}"
            >
                {value}<span class="text-sm font-medium text-on-surface-faint">{unit}</span>
            </span>
            <span class="block font-mono text-xs whitespace-nowrap text-on-surface-muted">
                {label}
            </span>
        </figcaption>
    </figure>
{/snippet}
