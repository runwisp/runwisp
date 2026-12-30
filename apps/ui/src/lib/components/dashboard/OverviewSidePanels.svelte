<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { Activity, ArrowRight, Bell, Clock3, RadioTower, ShieldCheck } from "@lucide/svelte";
    import type { Component } from "svelte";
    import TaskBadges from "./TaskBadges.svelte";
    import {
        TaskCard,
        instanceSuffix,
        humanizeStatus,
        StatusDot,
        Badge,
        Card,
        formatTriggeredByLabel,
        formatAge,
        formatRelativeTime,
        Heading,
    } from "@runwisp/ui";
    import NotificationItem from "#lib/components/NotificationItem.svelte";
    import {
        attentionNotifications,
        type OverviewTaskFilter,
        type TaskOverview,
    } from "./overview.js";
    import { isService, runStatus, type Run } from "@runwisp/common";
    import { instancesUpLabel } from "#lib/utils/task.ts";
    import { notificationStore, systemStore } from "#lib/stores/index.ts";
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
        onShowTasks,
        getInstanceCount,
    }: {
        /** Every failing task and running run; the cards show the first few. */
        attentionTasks: TaskOverview[];
        runningNow: Run[];
        upcomingTasks: TaskOverview[];
        now: Date;
        onTaskClick: (taskName: string) => void;
        onRunClick: (taskName: string, runId: string) => void;
        onShowTasks: (filter: OverviewTaskFilter) => void;
        getInstanceCount: (taskName: string) => number;
    } = $props();

    const CARD_LIMIT = 4;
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

{#snippet moreTasks(count: number, filter: OverviewTaskFilter)}
    {#if count > CARD_LIMIT}
        <button
            type="button"
            class="mt-3 inline-flex items-center gap-1 font-mono text-xs font-medium text-on-surface-muted hover:text-primary"
            onclick={() => onShowTasks(filter)}
        >
            +{count - CARD_LIMIT} more · View all
            <ArrowRight size={12} />
        </button>
    {/if}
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
                    {#each attentionTasks.slice(0, CARD_LIMIT) as task (task.task.name)}
                        {const failure = $derived(task.attention)}
                        {const status = $derived(failure && runStatus(failure))}
                        {const exitCode = $derived(failureExitCode(failure))}

                        <TaskCard
                            accent="danger"
                            onclick={() =>
                                failure?.waitingSince
                                    ? onRunClick(task.task.name, failure.id)
                                    : onTaskClick(task.task.name)}
                        >
                            <div class="flex items-start justify-between gap-2">
                                <div class="min-w-0 flex-1 space-y-1">
                                    <p
                                        class="font-mono text-sm font-medium wrap-anywhere text-on-surface"
                                    >
                                        {task.task.name}
                                    </p>
                                    {#if failure && status}
                                        <p class="text-xs text-on-surface-muted">
                                            <span class="font-medium text-danger-soft-text">
                                                {humanizeStatus(status)}
                                            </span>
                                            {#if exitCode !== undefined}
                                                &middot; exit {exitCode}
                                            {/if}
                                            &middot; {formatAge(
                                                failure.startedAt ?? failure.createdAt,
                                                now,
                                            )}
                                        </p>
                                    {/if}
                                    <!-- Only what changes the triage: when it runs again, or
                                         that it won't. The clock time is on the task page. -->
                                    {#if task.task.pausedAt}
                                        <p class="text-xs text-on-surface-muted">Paused</p>
                                    {:else if task.nextRunMs !== undefined}
                                        <p class="text-xs text-on-surface-muted">
                                            Next {formatRelativeTime(task.nextRunMs, now)}
                                        </p>
                                    {:else if isService(task.task.kind) && task.state === "stopped"}
                                        <p class="text-xs text-on-surface-muted">Stopped</p>
                                    {:else if task.task.service && task.state === "attention" && !failure?.waitingSince}
                                        <p class="text-xs text-on-surface-muted">
                                            {instancesUpLabel(
                                                task.task.service.runningInstances,
                                                task.task.service.desiredInstances,
                                            )}
                                        </p>
                                    {/if}
                                </div>
                                <ArrowRight
                                    size={14}
                                    class="mt-0.5 shrink-0 text-on-surface-faint group-hover:text-danger-soft-text"
                                />
                            </div>
                        </TaskCard>
                    {/each}
                </div>
                {@render moreTasks(attentionTasks.length, "attention")}
            {/if}

            {#if notes.length > 0}
                <p
                    id="overview-notes-label"
                    class="mt-5 flex items-center gap-1.5 font-mono text-2xs font-medium tracking-[0.12em] text-on-surface-muted uppercase"
                >
                    <Bell size={12} class="shrink-0" />
                    Unread notifications
                </p>
                <div class="mt-2 space-y-2" aria-labelledby="overview-notes-label" role="list">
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
                    {#each runningNow.slice(0, CARD_LIMIT) as run (run.id)}
                        {const suffix = $derived(
                            instanceSuffix(run.instanceIndex, getInstanceCount(run.taskName)),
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
                {@render moreTasks(runningNow.length, "running")}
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
                                        <span class="min-w-0">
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
