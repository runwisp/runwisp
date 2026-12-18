<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { ArrowRight } from "@lucide/svelte";
    import { formatBytes, Sparkline, Badge, Card, Heading } from "@runwisp/ui";
    import type { MetricsSample } from "$lib/api";
    import type { DaemonStats } from "@runwisp/ui";

    interface ResourcePoint {
        cpu: number;
        mem: number;
    }

    const CHART_POINTS = 32;

    let {
        stats,
        metricsHistory = [],
    }: {
        stats: DaemonStats;
        metricsHistory?: MetricsSample[];
    } = $props();

    let resourcePoints = $derived(metricsHistory.map(toResourcePoint));
    let latestSample = $derived(metricsHistory[metricsHistory.length - 1]);
    // The newest CHART_POINTS samples; a shorter history starts part way
    // across the chart (Sparkline `capacity`) rather than padded with zeros.
    let recent = $derived(resourcePoints.slice(-CHART_POINTS));
    let cpuData = $derived(recent.map((point: ResourcePoint) => point.cpu));
    let memData = $derived(recent.map((point: ResourcePoint) => point.mem));

    function toResourcePoint(sample: MetricsSample): ResourcePoint {
        return {
            cpu: sample.cpuUsage,
            mem: sample.memUsage,
        };
    }

    function formatUsage(value: number): string {
        return `${Math.round(value)}%`;
    }
</script>

<!-- The whole card opens the history: the link at the bottom stretches over it.
     The same plot language as the Runs chart: no frame, dashed hairlines at
     the top and half of the 0-100% scale, a solid baseline. -->
{#snippet plot(data: number[], color: string)}
    <div class="relative border-b border-outline-hover {color}">
        <div class="pointer-events-none absolute inset-0" aria-hidden="true">
            <div class="absolute inset-x-0 top-0 border-t border-dashed border-outline"></div>
            <div class="absolute inset-x-0 top-1/2 border-t border-dashed border-outline"></div>
        </div>
        <Sparkline {data} capacity={CHART_POINTS} height={44} />
    </div>
{/snippet}

<Card padding="lg">
    <div class="flex items-center justify-between gap-3">
        <Heading level={2} size="sm">System resources</Heading>
        <Badge variant={stats.cpuUsage >= 85 || stats.memUsage >= 85 ? "warning" : "success"}>
            {stats.cpuUsage >= 85 || stats.memUsage >= 85 ? "High load" : "Steady"}
        </Badge>
    </div>

    <div class="mt-4 space-y-4">
        <div>
            <div class="mb-1.5 flex items-center justify-between text-sm">
                <span class="font-mono text-xs tracking-wide text-on-surface-muted">CPU</span>
                <span class="font-mono font-semibold text-on-surface tabular-nums">
                    {formatUsage(stats.cpuUsage)}
                </span>
            </div>
            {@render plot(cpuData, "text-chart-good")}
        </div>

        <div>
            <div class="mb-1.5 flex items-baseline justify-between text-sm">
                <span class="font-mono text-xs tracking-wide text-on-surface-muted">Memory</span>
                <span class="flex items-baseline gap-2">
                    {#if latestSample}
                        <span class="font-mono text-xs text-on-surface-faint tabular-nums">
                            {formatBytes(latestSample.memUsed)} / {formatBytes(
                                latestSample.memTotal,
                            )}
                        </span>
                    {/if}
                    <span class="font-mono font-semibold text-on-surface tabular-nums">
                        {formatUsage(stats.memUsage)}
                    </span>
                </span>
            </div>
            {@render plot(memData, "text-info")}
        </div>
    </div>

    <a
        href={resolve("/resources")}
        class="mt-3 inline-flex items-center gap-1 font-mono text-xs font-medium text-on-surface-muted after:absolute after:inset-0 hover:text-primary"
        data-testid="resources-link"
    >
        History by task
        <ArrowRight size={12} />
    </a>
</Card>
