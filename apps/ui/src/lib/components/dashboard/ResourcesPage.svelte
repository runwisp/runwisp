<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<!--
  The machine's CPU and memory over time, split into what uses it: RunWisp, the
  tasks that use the most, the rest of the tasks, and (between the stack and the
  machine's line) everything else on the host. A table under the charts lists
  every task, reading the moment pointed at. CPU everywhere is a share of the
  whole machine: 100% is every core busy.
-->
<script lang="ts">
    import { resolve } from "$app/paths";
    import type { UsageHistory } from "@runwisp/common";
    import {
        bucketIndexAt,
        Card,
        ChoiceGroup,
        formatBytes,
        formatChartTime,
        formatCpu,
        formatTimeHM,
        niceCeilBytes,
        PageHeader,
        restOfSystem,
        StackedUsageChart,
        summarize,
        TaskColorSlots,
        usageLayers,
        type UsageMetric,
    } from "@runwisp/ui";
    import { systemApi } from "$lib/api";
    import { taskStore } from "$lib/stores";
    import { sortResourceRows, type ResourceSort } from "$lib/utils/resource-rows.js";

    const HOUR_MS = 3_600_000;
    const RANGES = [
        { label: "1h", value: HOUR_MS },
        { label: "24h", value: 24 * HOUR_MS },
        { label: "3d", value: 72 * HOUR_MS },
        { label: "7d", value: 168 * HOUR_MS },
        { label: "30d", value: 720 * HOUR_MS },
    ];
    const SCALES = [
        { label: "Whole machine", value: true },
        { label: "Scale to tasks", value: false },
    ];
    const MIN_REFRESH_MS = 5_000;
    const MAX_REFRESH_MS = 60_000;

    interface Frame {
        range: number;
        history: UsageHistory;
        from: number;
        to: number;
    }

    let range = $state(24 * HOUR_MS);
    let loaded = $state.raw<Frame | undefined>(undefined);
    let failed = $state(false);
    // The start of the bucket pointed at, read by both charts and the table, and
    // the chart it was pointed at in, which the table sorts by.
    let hoveredAt = $state<number | undefined>(undefined);
    let hoveredMetric = $state<UsageMetric>("cpu");
    // Off, the charts scale to the tasks, which a busy machine can dwarf.
    let wholeMachine = $state(true);

    $effect(() => {
        const request = range;
        failed = false;
        let timer: ReturnType<typeof setTimeout> | undefined;
        let stale = false;
        const load = async () => {
            let wait = MAX_REFRESH_MS;
            try {
                // The axis and the request share one clock, so a daemon whose
                // clock is off never pushes buckets past the chart's edge.
                const to = Date.now();
                const history = await systemApi.getUsageHistory(
                    new Date(to - request),
                    new Date(to),
                );
                if (stale) return;
                loaded = { range: request, history, from: to - request, to };
                failed = false;
                wait = history.step;
            } catch {
                if (stale) return;
                failed = true;
            }
            timer = setTimeout(
                () => void load(),
                Math.min(MAX_REFRESH_MS, Math.max(MIN_REFRESH_MS, wait)),
            );
        };
        void load();
        return () => {
            stale = true;
            clearTimeout(timer);
        };
    });

    // Another range's frame stays out of sight while the picked one loads.
    let frame = $derived(loaded?.range === range ? loaded : undefined);
    let history = $derived(frame?.history);
    let times = $derived(history?.times ?? []);
    let step = $derived(history?.step ?? 0);
    let order = $derived(taskStore.items.map((t) => t.name));
    const taskColors = new TaskColorSlots();
    let layers = $derived(history ? usageLayers(history, order, taskColors) : []);
    let memoryTotal = $derived(history?.memoryTotal ?? 0);
    let picked = $derived.by(() => {
        if (hoveredAt === undefined || step <= 0) return undefined;
        const index = bucketIndexAt(times, step, hoveredAt);
        return index < 0 ? undefined : index;
    });
    let at = $derived(picked ?? times.length - 1);
    let sort = $derived.by((): ResourceSort => {
        if (picked === undefined) return "average-memory";
        return { metric: hoveredMetric, index: picked };
    });

    function pointIn(metric: UsageMetric): (at: number | undefined) => void {
        return (at) => {
            hoveredAt = at;
            hoveredMetric = metric;
        };
    }

    /** What a chart's headline reads at a bucket: the machine, or with it hidden the stack. */
    function shownAt(metric: UsageMetric, index: number): number {
        if (wholeMachine) return history?.host[metric]?.[index] ?? 0;
        return layers.reduce((sum, layer) => sum + (layer[metric][index] ?? 0), 0);
    }

    interface Row {
        name: string;
        /** The task the row links to; unset for RunWisp and the machine. */
        task: string | undefined;
        swatch: "band" | "hatched" | "line" | "none";
        color: string;
        cpu: number[];
        memory: number[];
        averageCpu: number;
        peakMemory: number;
    }
    // Built when the history or the scale changes; pointing at a moment only re-sorts them.
    let unsortedRows = $derived.by((): Row[] => {
        if (!history) return [];
        const row = (
            name: string,
            swatch: Row["swatch"],
            color: string,
            cpu: number[],
            memory: number[],
            task?: string,
        ): Row => ({
            name,
            task,
            swatch,
            color,
            cpu,
            memory,
            averageCpu: summarize(cpu).average,
            peakMemory: summarize(memory).peak,
        });
        const colorOf = (name: string) =>
            layers.find((l) => l.tasks.includes(name))?.color ?? "text-chart-other";
        const visible = [
            ...(history.tasks ?? []).map((t) =>
                row(t.name, "band", colorOf(t.name), t.cpu ?? [], t.memory ?? [], t.name),
            ),
            row(
                "RunWisp",
                "hatched",
                "text-chart-other",
                history.runwisp.cpu ?? [],
                history.runwisp.memory ?? [],
            ),
        ];
        if (!wholeMachine) return visible;
        return [
            ...visible,
            // The space between the stack and the machine's line: no band of its own.
            row(
                "Rest of the system",
                "none",
                "",
                restOfSystem(history, "cpu"),
                restOfSystem(history, "memory"),
            ),
            row(
                "Whole machine",
                "line",
                "text-on-surface-muted",
                history.host.cpu ?? [],
                history.host.memory ?? [],
            ),
        ];
    });
    let rows = $derived(sortResourceRows(unsortedRows, sort));

    let momentLabel = $derived(
        picked === undefined ? "" : formatChartTime(times[picked] ?? 0, frame?.range ?? 0),
    );
</script>

<div class="mx-auto max-w-5xl space-y-4">
    <PageHeader title="Resources">
        {#snippet subtitle()}
            CPU and memory of this machine, and what uses it
        {/snippet}
    </PageHeader>

    <Card padding="lg">
        <div class="mb-4 -ml-2 flex flex-wrap justify-between gap-1">
            <ChoiceGroup
                label="Time range"
                options={RANGES}
                value={range}
                onselect={(ms) => {
                    range = ms;
                    hoveredAt = undefined;
                }}
            />
            <ChoiceGroup
                label="Scale"
                options={SCALES}
                value={wholeMachine}
                onselect={(whole) => (wholeMachine = whole)}
            />
        </div>

        {#if failed}
            <p class="mb-4 text-xs text-danger-soft-text" role="alert">
                {#if frame}
                    Couldn't refresh the CPU and memory history. Showing it up to {formatTimeHM(
                        new Date(frame.to),
                    )}, trying again.
                {:else}
                    Couldn't load the CPU and memory history, trying again.
                {/if}
            </p>
        {/if}
        {#if !frame}
            {#if !failed}
                <p class="text-xs text-on-surface-faint">Loading…</p>
            {/if}
        {:else if times.length === 0}
            <p class="text-xs text-on-surface-muted" data-testid="resources-empty">
                No history in this range yet. RunWisp reads the machine every 5 seconds while it
                runs.
            </p>
        {:else if history}
            <div class="space-y-6">
                <StackedUsageChart
                    label="CPU"
                    metric="cpu"
                    {times}
                    step={history.step}
                    from={frame.from}
                    to={frame.to}
                    {layers}
                    total={history.host.cpu ?? []}
                    showTotal={wholeMachine}
                    format={formatCpu}
                    minScale={wholeMachine ? 10 : 1}
                    maxScale={100}
                    live={!failed}
                    readAlso={(i) => "RAM " + formatBytes(shownAt("memory", i))}
                    {hoveredAt}
                    onpoint={pointIn("cpu")}
                />
                <StackedUsageChart
                    label="RAM"
                    metric="memory"
                    {times}
                    step={history.step}
                    from={frame.from}
                    to={frame.to}
                    {layers}
                    total={history.host.memory ?? []}
                    showTotal={wholeMachine}
                    format={formatBytes}
                    ceil={niceCeilBytes}
                    maxScale={memoryTotal > 0 ? memoryTotal : Infinity}
                    capacity={memoryTotal > 0 ? "of " + formatBytes(memoryTotal) : ""}
                    live={!failed}
                    slider={false}
                    {hoveredAt}
                    onpoint={pointIn("memory")}
                />
            </div>
        {/if}
    </Card>

    {#if history && times.length > 0}
        <Card padding="none">
            <table
                class="w-full font-mono text-xs whitespace-nowrap tabular-nums"
                data-testid="resources-table"
            >
                <!-- CPU and RAM read the moment pointed at; avg and peak the whole range. -->
                <caption class="px-4 pt-2 text-left text-[11px] text-on-surface-faint">
                    {picked === undefined ? "Latest" : "At " + momentLabel}
                </caption>
                <thead class="text-[11px] whitespace-nowrap text-on-surface-faint">
                    <tr class="border-b border-outline">
                        <th class="w-full px-4 py-2 text-left font-normal">Used by</th>
                        <th class="px-3 py-2 text-right font-normal">CPU</th>
                        <th class="px-3 py-2 text-right font-normal">RAM</th>
                        <th class="hidden px-3 py-2 text-right font-normal sm:table-cell">
                            avg CPU
                        </th>
                        <th class="px-4 py-2 text-right font-normal">peak RAM</th>
                    </tr>
                </thead>
                <tbody>
                    {#each rows as row (row.name + (row.task ?? ""))}
                        <tr class="border-b border-outline last:border-b-0">
                            <td class="max-w-28 truncate px-4 py-1.5 text-on-surface sm:max-w-none">
                                <span class="flex items-center gap-2">
                                    {#if row.swatch === "none"}
                                        <span class="size-2.5 shrink-0" aria-hidden="true"></span>
                                    {:else}
                                        <svg
                                            class="size-2.5 shrink-0 {row.color}"
                                            viewBox="0 0 10 10"
                                            aria-hidden="true"
                                        >
                                            {#if row.swatch === "line"}
                                                <path
                                                    d="M0,5 L10,5"
                                                    stroke="currentColor"
                                                    stroke-width="1.5"
                                                />
                                            {:else if row.swatch === "hatched"}
                                                <rect
                                                    width="10"
                                                    height="10"
                                                    rx="1.5"
                                                    class="fill-outline-faint"
                                                />
                                                <path
                                                    d="M0,10 L10,0 M-2,4 L4,-2 M6,12 L12,6"
                                                    stroke="currentColor"
                                                    stroke-width="2"
                                                />
                                            {:else}
                                                <rect
                                                    width="10"
                                                    height="10"
                                                    rx="1.5"
                                                    fill="currentColor"
                                                />
                                            {/if}
                                        </svg>
                                    {/if}
                                    {#if row.task}
                                        <a
                                            class="truncate hover:text-primary"
                                            href={resolve(`/tasks/${encodeURIComponent(row.task)}`)}
                                        >
                                            {row.name}
                                        </a>
                                    {:else}
                                        <span class="truncate text-on-surface-muted">
                                            {row.name}
                                        </span>
                                    {/if}
                                </span>
                            </td>
                            <td class="px-3 py-1.5 text-right text-on-surface">
                                {formatCpu(row.cpu[at] ?? 0)}
                            </td>
                            <td class="px-3 py-1.5 text-right text-on-surface">
                                {formatBytes(row.memory[at] ?? 0)}
                            </td>
                            <td
                                class="hidden px-3 py-1.5 text-right text-on-surface-muted sm:table-cell"
                            >
                                {formatCpu(row.averageCpu)}
                            </td>
                            <td class="px-4 py-1.5 text-right text-on-surface-muted">
                                {formatBytes(row.peakMemory)}
                            </td>
                        </tr>
                    {/each}
                </tbody>
            </table>
        </Card>
    {/if}
</div>
