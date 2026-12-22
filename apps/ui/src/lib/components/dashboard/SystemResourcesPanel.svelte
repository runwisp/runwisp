<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { ArrowRight } from "@lucide/svelte";
    import { formatBytes, formatCpu, Card, Heading, Sparkline, type TimedValue } from "@runwisp/ui";
    import type { MetricsSample } from "#lib/api.ts";
    import type { DaemonStats } from "@runwisp/ui";

    const WINDOW_MS = 5 * 60_000;

    let {
        stats,
        metricsHistory = [],
    }: {
        stats: DaemonStats;
        metricsHistory?: MetricsSample[];
    } = $props();

    let latestSample = $derived(metricsHistory.at(-1));
    // The window ends at the newest sample, by its timestamp.
    let to = $derived((latestSample?.timestamp ?? 0) * 1000);
    let from = $derived(to - WINDOW_MS);
    let cpuPoints = $derived(timed((sample) => sample.cpuUsage));
    let memPoints = $derived(timed((sample) => sample.memUsage));

    function timed(value: (sample: MetricsSample) => number): TimedValue[] {
        return metricsHistory
            .map((sample) => ({ at: sample.timestamp * 1000, value: value(sample) }))
            .filter(({ at }) => at >= from && at <= to);
    }

    function formatUsage(value: number): string {
        return `${Math.round(value)}%`;
    }
</script>

<!-- The whole card opens the history: the link at the bottom stretches over it.
     The same plot language as the Runs chart: no frame, dashed hairlines at
     the top and half of the 0-100% scale, a solid baseline. -->
{#snippet plot(points: TimedValue[], color: string)}
    <div class="relative border-b border-outline-hover {color}">
        <div class="pointer-events-none absolute inset-0" aria-hidden="true">
            <div class="absolute inset-x-0 top-0 border-t border-dashed border-outline"></div>
            <div class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"></div>
        </div>
        <Sparkline {points} {from} {to} height={44} />
    </div>
{/snippet}

<Card padding="lg">
    <Heading level={2} size="sm">Resources</Heading>

    <div class="mt-4 space-y-4">
        <div>
            <div class="mb-1.5 flex items-baseline justify-between gap-2 text-sm">
                <span class="font-mono text-xs tracking-wide text-on-surface-muted">CPU</span>
                <span class="flex items-baseline gap-2 whitespace-nowrap">
                    <span class="font-mono text-[11px] text-on-surface-faint">Now</span>
                    <span class="font-mono font-semibold text-on-surface tabular-nums">
                        {formatCpu(stats.cpuUsage)}
                    </span>
                </span>
            </div>
            {@render plot(cpuPoints, "text-chart-good")}
        </div>

        <div>
            <div class="mb-1.5 flex items-baseline justify-between gap-2 text-sm">
                <span class="font-mono text-xs tracking-wide text-on-surface-muted">Memory</span>
                <span class="flex items-baseline gap-2 whitespace-nowrap">
                    {#if latestSample}
                        <span class="font-mono text-xs text-on-surface-faint tabular-nums">
                            {formatBytes(latestSample.memUsed)} / {formatBytes(
                                latestSample.memTotal,
                            )}
                        </span>
                    {/if}
                    <span class="font-mono text-[11px] text-on-surface-faint">Now</span>
                    <span class="font-mono font-semibold text-on-surface tabular-nums">
                        {formatUsage(stats.memUsage)}
                    </span>
                </span>
            </div>
            {@render plot(memPoints, "text-info")}
        </div>
    </div>

    <p class="mt-1.5 font-mono text-[11px] text-on-surface-faint">Last 5 minutes</p>

    <a
        href={resolve("/resources")}
        aria-label="CPU and memory 24-hour history"
        class="mt-2 inline-flex items-center gap-1 font-mono text-xs font-medium text-on-surface-muted after:absolute after:inset-0 hover:text-primary"
        data-testid="resources-link"
    >
        24-hour history
        <ArrowRight size={12} />
    </a>
</Card>
