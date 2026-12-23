<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { ArrowRight, RotateCcwClock } from "@lucide/svelte";
    import {
        arrival,
        leave,
        shift,
        RUN_STATUS_CONFIG,
        instanceSuffix,
        Card,
        EmptyState,
        formatRelativeTime,
        formatTriggeredByLabel,
        Heading,
        humanizeStatus,
    } from "@runwisp/ui";
    import type { RunMotion } from "@runwisp/ui";
    import { runStatus, type Run } from "@runwisp/common";
    import RunStatusBadge from "./RunStatusBadge.svelte";
    import { failureExitCode, formatRunDurationLabel } from "./overview-format.js";

    let {
        recentActivity,
        now,
        onRunClick,
        onViewAllRuns,
        getInstanceCount,
        motion,
    }: {
        recentActivity: Run[];
        now: Date;
        onRunClick: (taskName: string, runId: string) => void;
        onViewAllRuns: () => void;
        getInstanceCount: (taskName: string) => number;
        // Runs that finished live moments ago drop in with the shared arrival
        // cue. Rows only ever leave this list live (deleted, or pushed off the
        // bottom), so they always sweep out.
        motion: RunMotion;
    } = $props();
</script>

<Card padding="lg">
    <div class="flex min-h-5 items-center justify-between gap-3">
        <Heading level={2} size="sm">Recent activity</Heading>
        <button
            class="inline-flex items-center gap-1 font-mono text-xs font-medium text-on-surface-muted hover:text-primary"
            onclick={onViewAllRuns}
        >
            All runs
            <ArrowRight size={12} />
        </button>
    </div>

    {#if recentActivity.length === 0}
        <div class="mt-4">
            <EmptyState
                title="No recent activity"
                description="Runs will appear here once tasks begin executing."
                icon={RotateCcwClock}
            />
        </div>
    {:else}
        <div class="-mx-2.5 mt-4 space-y-1.5">
            {#each recentActivity as run (run.id)}
                {const status = $derived(runStatus(run))}
                {const statusConfig = $derived(RUN_STATUS_CONFIG[status])}
                {const exitCode = $derived(failureExitCode(run))}
                {const StatusIcon = $derived(statusConfig.icon)}
                {const suffix = $derived(
                    instanceSuffix(run.instanceIndex, getInstanceCount(run.taskName)),
                )}

                <button
                    data-run-id={run.id}
                    animate:shift
                    use:arrival={motion.arrived(run.id)}
                    out:leave={() => true}
                    class="group flex w-full items-start gap-3 rounded-[3px] p-2.5 text-left hover:bevel-neutral"
                    onclick={() => onRunClick(run.taskName, run.id)}
                >
                    <div
                        class="flex h-8 w-8 shrink-0 items-center justify-center rounded-[3px] {statusConfig.badge}"
                    >
                        <StatusIcon
                            size={14}
                            class="{statusConfig.color} {status === 'running'
                                ? 'animate-spin'
                                : ''}"
                        />
                    </div>

                    <div class="min-w-0 flex-1">
                        <div class="flex items-center justify-between gap-2">
                            <div class="flex min-w-0 items-center gap-1.5">
                                <span
                                    class="truncate font-mono text-sm font-medium text-on-surface"
                                >
                                    {run.taskName}{#if suffix}<span class="text-on-surface-muted">
                                            {suffix}
                                        </span>{/if}
                                </span>
                                <RunStatusBadge
                                    tone={statusConfig.badge}
                                    class="shrink-0 uppercase"
                                >
                                    {humanizeStatus(status)}
                                </RunStatusBadge>
                            </div>
                            <ArrowRight
                                size={12}
                                class="shrink-0 text-on-surface-faint group-hover:text-on-surface-muted"
                            />
                        </div>

                        <p class="mt-0.5 font-mono text-xs text-on-surface-muted tabular-nums">
                            {formatRelativeTime(run.startedAt ?? run.createdAt, now)} &middot;
                            {formatRunDurationLabel(run)}
                            &middot; {formatTriggeredByLabel(run.triggeredBy)}
                            {#if exitCode !== undefined}
                                <span class="text-danger-soft-text">· Exit {exitCode}</span>
                            {/if}
                        </p>
                    </div>
                </button>
            {/each}
        </div>
    {/if}
</Card>
