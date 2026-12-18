<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<!--
  The machine's CPU and memory over time, split into what uses it: RunWisp, the
  tasks that use the most, the rest of the tasks, and (between the stack and the
  machine's line) everything else on the host. A table under the charts lists
  every task, reading the moment pointed at.
-->
<script lang="ts">
    import { resolve } from "$app/paths";
    import type { UsageHistory } from "@runwisp/common";
    import {
        Card,
        ChoiceGroup,
        formatBytes,
        formatChartTime,
        formatCpu,
        niceCeilBytes,
        PageHeader,
        restOfSystem,
        StackedUsageChart,
        summarize,
        usageLayers,
    } from "@runwisp/ui";
    import { systemApi } from "$lib/api";
    import { taskStore } from "$lib/stores";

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
        { label: "Tasks only", value: false },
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
    let hovered = $state<number | undefined>(undefined);
    // Off, the charts scale to the tasks, which a busy machine can dwarf.
    let wholeMachine = $state(true);

    $effect(() => {
        const request = range;
        let timer: ReturnType<typeof setTimeout> | undefined;
        let stale = false;
        const load = async () => {
            let wait = MAX_REFRESH_MS;
            try {
                const to = Date.now();
                const history = await systemApi.getUsageHistory(new Date(to - request));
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

    let history = $derived(loaded?.history);
    let times = $derived(history?.times ?? []);
    let order = $derived(taskStore.items.map((t) => t.name));
    let layers = $derived(history ? usageLayers(history, order) : []);
    let cores = $derived(history?.cpuCores ?? 0);
    let at = $derived(hovered ?? times.length - 1);

    interface Row {
        name: string;
        task?: string;
        color: string;
        hatched: boolean;
        cpu: number[];
        memory: number[];
    }
    let rows = $derived.by((): Row[] => {
        if (!history) return [];
        const colorOf = (name: string) => layers.find((l) => l.tasks.includes(name));
        const tasks = (history.tasks ?? []).map((t) => ({
            name: t.name,
            task: t.name,
            color: colorOf(t.name)?.color ?? "text-chart-other",
            hatched: false,
            cpu: t.cpu ?? [],
            memory: t.memory ?? [],
        }));
        tasks.sort((a, b) => summarize(b.memory).peak - summarize(a.memory).peak);
        return [
            ...tasks,
            {
                name: "RunWisp",
                color: "text-chart-other",
                hatched: true,
                cpu: history.runwisp.cpu ?? [],
                memory: history.runwisp.memory ?? [],
            },
            {
                name: "Rest of the system",
                color: "",
                hatched: false,
                cpu: restOfSystem(history, "cpu"),
                memory: restOfSystem(history, "memory"),
            },
        ];
    });

    let momentLabel = $derived(
        hovered === undefined ? "" : formatChartTime(times[hovered] ?? 0, loaded?.range ?? 0),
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
                onselect={(ms) => (range = ms)}
            />
            <ChoiceGroup
                label="Scale"
                options={SCALES}
                value={wholeMachine}
                onselect={(whole) => (wholeMachine = whole)}
            />
        </div>

        {#if failed && !loaded}
            <p class="font-mono text-xs text-on-surface-muted">
                Couldn't load the CPU and memory history
            </p>
        {:else if !loaded}
            <p class="font-mono text-xs text-on-surface-faint">Loading…</p>
        {:else if times.length === 0}
            <p class="font-mono text-xs text-on-surface-muted" data-testid="resources-empty">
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
                    from={loaded.from}
                    to={loaded.to}
                    {layers}
                    total={history.host.cpu ?? []}
                    showTotal={wholeMachine}
                    format={formatCpu}
                    minScale={10}
                    capacity={cores > 0 ? "of " + String(cores * 100) + "%" : ""}
                    live
                    bind:hovered
                />
                <StackedUsageChart
                    label="RAM"
                    metric="memory"
                    {times}
                    step={history.step}
                    from={loaded.from}
                    to={loaded.to}
                    {layers}
                    total={history.host.memory ?? []}
                    showTotal={wholeMachine}
                    format={formatBytes}
                    ceil={niceCeilBytes}
                    capacity={history.memoryTotal > 0
                        ? "of " + formatBytes(history.memoryTotal)
                        : ""}
                    live
                    bind:hovered
                />
            </div>
        {/if}
    </Card>

    {#if history && times.length > 0}
        <Card padding="none">
            <table class="w-full font-mono text-xs tabular-nums" data-testid="resources-table">
                <thead class="text-[11px] whitespace-nowrap text-on-surface-faint">
                    <tr class="border-b border-outline">
                        <th class="w-full px-4 py-2 text-left font-normal">
                            {hovered === undefined ? "Latest" : "At " + momentLabel}
                        </th>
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
                            <td class="max-w-40 truncate px-4 py-1.5 text-on-surface sm:max-w-none">
                                <span class="flex items-center gap-2">
                                    {#if row.color}
                                        <svg
                                            class="size-2.5 shrink-0 {row.color}"
                                            viewBox="0 0 10 10"
                                            aria-hidden="true"
                                        >
                                            {#if row.hatched}
                                                <rect
                                                    width="10"
                                                    height="10"
                                                    rx="1.5"
                                                    fill="currentColor"
                                                    fill-opacity="0.35"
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
                                    {:else}
                                        <span
                                            class="size-2.5 shrink-0 rounded-[2px] border border-on-surface-muted"
                                            aria-hidden="true"
                                        ></span>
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
                                {formatCpu(summarize(row.cpu).average)}
                            </td>
                            <td class="px-4 py-1.5 text-right text-on-surface-muted">
                                {formatBytes(summarize(row.memory).peak)}
                            </td>
                        </tr>
                    {/each}
                </tbody>
            </table>
        </Card>
    {/if}
</div>
