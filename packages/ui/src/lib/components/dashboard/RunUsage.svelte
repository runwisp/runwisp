<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Run, UsagePoint } from "@runwisp/common";
    import UsageChart from "../UsageChart.svelte";
    import type { FetchUsageFn } from "./types.js";

    let { run, fetchUsage }: { run: Run; fetchUsage: FetchUsageFn } = $props();

    const HOUR_MS = 3_600_000;
    const RANGES = [
        { label: "1h", ms: HOUR_MS },
        { label: "24h", ms: 24 * HOUR_MS },
    ];
    // The daemon's finest and coarsest sample, so a live chart asks again about
    // when there is something new to draw.
    const MIN_REFRESH_MS = 2_000;
    const MAX_REFRESH_MS = 64_000;

    let runId = $derived(run.id);
    let running = $derived(run.status === "running");
    let startedAt = $derived(new Date(run.startedAt ?? run.createdAt).getTime());
    let endedAt = $derived(run.endedAt ? new Date(run.endedAt).getTime() : undefined);

    interface Frame {
        runId: string;
        points: UsagePoint[];
        from: number;
        to: number;
    }
    let loaded = $state.raw<Frame | undefined>(undefined);
    let failed = $state(false);
    let range = $state<number | undefined>(undefined);

    // The last range's chart stays up until the next one lands, another run's doesn't.
    let frame = $derived(loaded?.runId === runId ? loaded : undefined);
    let length = $derived((endedAt ?? frame?.to ?? startedAt) - startedAt);
    let ranges = $derived(RANGES.filter((r) => r.ms < length));
    // A range picked on a longer run covers all of a shorter one.
    let shownRange = $derived(ranges.find((r) => r.ms === range)?.ms);

    $effect(() => {
        const request = { runId, running, startedAt, endedAt, range };
        let timer: ReturnType<typeof setTimeout> | undefined;
        let stale = false;
        const load = async () => {
            let wait = MAX_REFRESH_MS;
            try {
                const end = request.endedAt ?? Date.now();
                const from = Math.max(request.startedAt, end - (request.range ?? Infinity));
                const points = await fetchUsage(
                    request.runId,
                    from > request.startedAt ? new Date(from) : undefined,
                );
                if (stale) return;
                const last = points.at(-1);
                loaded = {
                    runId: request.runId,
                    points,
                    from,
                    to: request.endedAt ?? last?.endAt ?? end,
                };
                failed = false;
                wait = last ? last.endAt - last.startAt : MIN_REFRESH_MS;
            } catch {
                if (stale) return;
                failed = true;
            }
            if (request.running) {
                timer = setTimeout(
                    () => void load(),
                    Math.min(MAX_REFRESH_MS, Math.max(MIN_REFRESH_MS, wait)),
                );
            }
        };
        void load();
        return () => {
            stale = true;
            clearTimeout(timer);
        };
    });
</script>

<section
    class="@container shrink-0 rounded-[3px] frost px-[18px] py-3 shadow-float"
    aria-label="CPU and memory history"
    data-testid="run-usage-history"
>
    {#if ranges.length > 0}
        <div
            class="mb-2 -ml-2 flex gap-1 font-mono text-[11px]"
            role="group"
            aria-label="Time range"
        >
            {#each [...ranges, { label: "All", ms: undefined }] as option (option.label)}
                <button
                    type="button"
                    aria-pressed={shownRange === option.ms}
                    onclick={() => (range = option.ms)}
                    class="cursor-pointer rounded-[3px] px-2 py-0.5 text-on-surface-muted hover:text-primary aria-pressed:text-primary aria-pressed:bevel-primary"
                >
                    {option.label}
                </button>
            {/each}
        </div>
    {/if}
    {#if failed}
        <p class="font-mono text-xs text-on-surface-muted">
            Couldn't load the CPU and memory history
        </p>
    {/if}
    {#if frame && frame.points.length > 0}
        <UsageChart points={frame.points} from={frame.from} to={frame.to} live={running} />
    {:else if !failed}
        <p class="font-mono text-xs text-on-surface-muted">
            {#if !frame}
                Loading…
            {:else if running}
                Nothing measured yet
            {:else}
                No CPU and memory history was kept for this run
            {/if}
        </p>
    {/if}
</section>
