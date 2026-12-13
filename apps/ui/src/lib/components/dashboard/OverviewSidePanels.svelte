<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import {
        Activity,
        ArrowRight,
        Clock3,
        RadioTower,
        ShieldAlert,
        ShieldCheck,
    } from "@lucide/svelte";
    import type { Component } from "svelte";
    import RunStatusBadge from "./RunStatusBadge.svelte";
    import TaskBadges from "./TaskBadges.svelte";
    import {
        RUN_STATUS_CONFIG,
        TaskCard,
        instanceSuffix,
        humanizeStatus,
        StatusDot,
        Badge,
        Card,
        formatTriggeredByLabel,
        formatRelativeTimeWithAbsolute,
        Heading,
    } from "@runwisp/ui";
    import NotificationItem from "$lib/components/NotificationItem.svelte";
    import { attentionNotifications, type TaskOverview } from "./overview.js";
    import { displayStatus, type Run } from "@runwisp/common";
    import { notificationStore, systemStore } from "$lib/stores";
    import {
        formatRunDurationLabel,
        formatTaskNextRunLabel,
        failureExitCode,
    } from "./overview-format.js";

    let {
        attentionTasks,
        runningNow,
        upcomingTasks,
        now,
        onTaskClick,
        onRunClick,
        getInstanceCount,
    }: {
        attentionTasks: TaskOverview[];
        runningNow: Run[];
        upcomingTasks: TaskOverview[];
        now: Date;
        onTaskClick: (taskName: string) => void;
        onRunClick: (taskName: string, runId: string) => void;
        getInstanceCount: (taskName: string) => number;
    } = $props();

    // Up to this many unread notifications follow the failing tasks; the rest
    // are a "+N more" link to the Notifications page.
    const NOTE_LIMIT = 4;
    let notes = $derived(
        attentionNotifications(notificationStore.items, attentionTasks, NOTE_LIMIT),
    );
    let moreNotes = $derived(Math.max(0, notificationStore.unread - notes.length));
</script>

{#snippet cardHeader(
    title: string,
    count: number,
    variant: "danger" | "success" | "primary" | "default" | "info",
)}
    <div class="flex items-center justify-between gap-3">
        <Heading level={3} size="sm">{title}</Heading>
        <Badge {variant}>{count}</Badge>
    </div>
{/snippet}

{#snippet emptyNote(Icon: Component, text: string, good: boolean)}
    <div
        class="mt-4 flex items-center gap-2 rounded-[3px] px-3 py-2.5 {good
            ? 'text-success-soft-text bevel-success-soft-text'
            : 'text-on-surface-muted bevel-neutral'}"
    >
        <Icon size={14} />
        <span class="text-sm">{text}</span>
    </div>
{/snippet}

<!-- The md:grid-rows-1 1fr track stretches each card to the grid cell's height so
     their ends line up with Recent activity beside them. Each card sits in a cell
     that casts its lift (theme.css `lift`), so none shadows its neighbour. -->
<div class="grid grid-cols-1 gap-5 md:grid-cols-3 md:grid-rows-1">
    <div class="lift relative grid rounded-[3px]">
        <Card padding="none" bodyClass="px-4 pt-6 pb-4">
            {@render cardHeader(
                "Needs attention",
                attentionTasks.length,
                attentionTasks.length > 0 ? "danger" : "success",
            )}

            {#if attentionTasks.length === 0}
                <!-- The bell keeps a failure until it's read, even once its task
                     recovered: the unread ones follow, or the empty card would
                     contradict the badge. -->
                {@render emptyNote(
                    ShieldCheck,
                    notificationStore.unread > 0
                        ? "Nothing failing now"
                        : "Nothing waiting for triage",
                    true,
                )}
            {:else}
                <div class="mt-4 space-y-2">
                    {#each attentionTasks as task (task.task.name)}
                        {@const failure = task.lastFailure}
                        {@const status =
                            failure && displayStatus(failure.status, failure.endReason)}
                        {@const statusConfig = status && RUN_STATUS_CONFIG[status]}
                        {@const exitCode = failureExitCode(failure)}
                        {@const nextLabel = formatTaskNextRunLabel(task, now, systemStore.timezone)}

                        <TaskCard accent="danger" onclick={() => onTaskClick(task.task.name)}>
                            <div class="flex items-start justify-between gap-2">
                                <div class="min-w-0 flex-1">
                                    <div class="flex flex-wrap items-center gap-1.5">
                                        <span
                                            class="truncate font-mono text-sm font-medium text-on-surface"
                                        >
                                            {task.task.name}
                                        </span>
                                        {#if statusConfig}
                                            <RunStatusBadge
                                                tone={statusConfig.badge}
                                                class="uppercase"
                                            >
                                                {humanizeStatus(status ?? "")}
                                            </RunStatusBadge>
                                        {/if}
                                    </div>
                                    {#if failure}
                                        <p class="mt-1 text-xs text-on-surface-muted">
                                            Failed {formatRelativeTimeWithAbsolute(
                                                failure.startedAt ?? failure.createdAt,
                                                now,
                                            )}
                                        </p>
                                    {/if}
                                </div>
                                <ShieldAlert size={14} class="shrink-0 text-danger-soft-text" />
                            </div>

                            <div
                                class="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-on-surface-muted"
                            >
                                <!-- "Next" only reads right before a time, not "Always on"/"Manual only". -->
                                <span>
                                    {task.nextRunMs === undefined || task.task.pausedAt
                                        ? nextLabel
                                        : `Next ${nextLabel}`}
                                </span>
                                {#if exitCode !== undefined}
                                    <span class="font-mono text-danger-soft-text tabular-nums">
                                        Exit {exitCode}
                                    </span>
                                {/if}
                            </div>
                        </TaskCard>
                    {/each}
                </div>
            {/if}

            {#if notes.length > 0}
                <div class="mt-4 space-y-2" aria-label="Unread notifications" role="list">
                    {#each notes as note (note.id)}
                        <div role="listitem">
                            <NotificationItem notification={note} compact />
                        </div>
                    {/each}
                </div>
            {/if}
            {#if moreNotes > 0}
                <a
                    href={resolve("/notifications")}
                    class="mt-3 inline-flex items-center gap-1 font-mono text-xs font-medium text-on-surface-muted hover:text-primary"
                >
                    {#if notes.length > 0}
                        +{moreNotes} more · View all
                    {:else}
                        {moreNotes}
                        {moreNotes === 1 ? "unread notification" : "unread notifications"}
                    {/if}
                    <ArrowRight size={12} />
                </a>
            {/if}
        </Card>
    </div>

    <div class="lift relative grid rounded-[3px]">
        <Card padding="none" bodyClass="px-4 pt-6 pb-4">
            {@render cardHeader(
                "Running now",
                runningNow.length,
                runningNow.length > 0 ? "primary" : "default",
            )}

            {#if runningNow.length === 0}
                {@render emptyNote(Activity, "Nothing is running", false)}
            {:else}
                <div class="mt-4 space-y-2">
                    {#each runningNow as run (run.id)}
                        {@const suffix = instanceSuffix(
                            run.instanceIndex,
                            getInstanceCount(run.taskName),
                        )}
                        <TaskCard accent="wisp" onclick={() => onRunClick(run.taskName, run.id)}>
                            <div class="flex items-start justify-between gap-2">
                                <div class="min-w-0 flex-1">
                                    <div class="flex items-center gap-2">
                                        <StatusDot pulse />
                                        <span
                                            class="truncate font-mono text-sm font-medium text-on-surface"
                                        >
                                            {run.taskName}{#if suffix}<span
                                                    class="text-on-surface-muted"
                                                >
                                                    {suffix}
                                                </span>{/if}
                                        </span>
                                    </div>
                                    <p
                                        class="mt-1 font-mono text-xs text-on-surface-muted tabular-nums"
                                    >
                                        {formatRunDurationLabel(run)} &middot; {formatTriggeredByLabel(
                                            run.triggeredBy,
                                        )}
                                    </p>
                                </div>
                                <ArrowRight
                                    size={14}
                                    class="shrink-0 text-on-surface-faint group-hover:text-primary"
                                />
                            </div>
                        </TaskCard>
                    {/each}
                </div>
            {/if}
        </Card>
    </div>

    <div class="lift relative grid rounded-[3px]">
        <Card
            padding="none"
            class="flex flex-col"
            bodyClass="flex min-h-0 flex-1 flex-col px-4 pt-6 pb-4"
        >
            {@render cardHeader("Up next", upcomingTasks.length, "info")}

            {#if !systemStore.schedulingActive}
                {@render emptyNote(RadioTower, "Scheduled by RunWisp Station", false)}
            {:else if upcomingTasks.length === 0}
                {@render emptyNote(Clock3, "No scheduled runs queued", false)}
            {:else}
                <!-- Every scheduled task, scrolling inside the card: the cap keeps a
                     long schedule from stretching the whole row of cards. It reaches
                 past the rows by their bevel's shadow, so it doesn't clip it. -->
                <div
                    class="mt-3 -mr-3 -mb-2 -ml-1 max-h-[27.75rem] min-h-0 flex-1 [scrollbar-gutter:stable] space-y-2 overflow-y-auto pt-1 pr-1 pb-2 pl-1"
                >
                    {#each upcomingTasks as task (task.task.name)}
                        <TaskCard accent="aurora" onclick={() => onTaskClick(task.task.name)}>
                            <div class="flex items-start justify-between gap-2">
                                <div class="@container min-w-0 flex-1">
                                    <div class="flex flex-wrap items-center gap-1.5">
                                        <span
                                            class="truncate font-mono text-sm font-medium text-on-surface"
                                        >
                                            {task.task.name}
                                        </span>
                                        <TaskBadges task={task.task} />
                                    </div>
                                    <!-- Time + cron share one line to keep the card short, but the
                                         column gets tight on smaller screens: drop the cron (never
                                         truncate it) once there's no room, keeping the next-run time. -->
                                    <div
                                        class="mt-1 flex items-baseline gap-x-2 text-xs text-on-surface-muted"
                                    >
                                        <span class="truncate">
                                            {formatTaskNextRunLabel(
                                                task,
                                                now,
                                                systemStore.timezone,
                                            )}
                                        </span>
                                        {#if task.task.cron}
                                            <span
                                                class="hidden shrink-0 font-mono @min-[16rem]:inline"
                                            >
                                                {task.task.cron}
                                            </span>
                                        {/if}
                                    </div>
                                </div>
                                <ArrowRight
                                    size={14}
                                    class="shrink-0 text-on-surface-faint group-hover:text-info"
                                />
                            </div>
                        </TaskCard>
                    {/each}
                </div>
            {/if}
        </Card>
    </div>
</div>
