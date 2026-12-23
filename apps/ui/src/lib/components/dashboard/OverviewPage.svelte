<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import OverviewHero from "./OverviewHero.svelte";
    import SystemResourcesPanel from "./SystemResourcesPanel.svelte";
    import OverviewSidePanels from "./OverviewSidePanels.svelte";
    import RecentActivityPanel from "./RecentActivityPanel.svelte";
    import TaskOverviewList from "./TaskOverviewList.svelte";
    import {
        buildTaskOverviews,
        countTaskOverviews,
        filterTaskOverviews,
        inTaskGroup,
        listTaskGroups,
        sortRunsByStartDesc,
        type OverviewTaskFilter,
        type OverviewTaskSortKey,
    } from "./overview.js";
    import { instanceCountResolver } from "#lib/utils/task.ts";
    import { TickingNow, PageContainer, Card } from "@runwisp/ui";
    import type { RunMotion } from "@runwisp/ui";
    import type { Run, RunActivity, Task } from "@runwisp/common";
    import { systemStore } from "#lib/stores/index.ts";

    const TASK_FILTERS: { value: OverviewTaskFilter; label: string }[] = [
        { value: "all", label: "All" },
        { value: "attention", label: "Attention" },
        { value: "running", label: "Running" },
        { value: "scheduled", label: "Scheduled" },
        { value: "manual", label: "Manual" },
    ];

    // Scheduling-owned filters (scheduled/manual) only make sense when the
    // local scheduler computes next-run times. In station mode the station owns
    // scheduling, so those are cleanly omitted rather than shown empty.
    const SCHEDULING_FILTERS = new Set<OverviewTaskFilter>(["scheduled", "manual"]);

    const SORT_OPTIONS: { value: OverviewTaskSortKey; label: string }[] = [
        { value: "attention", label: "Priority first" },
        { value: "last_activity", label: "Last activity" },
        { value: "next_run", label: "Next run" },
        { value: "name", label: "Name" },
    ];

    const RECENT_ACTIVITY_LIMIT = 6;

    let {
        recentRuns,
        runningRuns,
        totalRuns,
        activity,
        tasks,
        group,
        onGroupChange,
        onViewAllRuns,
        onTaskClick,
        onRunClick,
        motion,
    }: {
        recentRuns: Run[];
        runningRuns: Run[];
        totalRuns: number;
        /** Runs per hour over the last day, for the activity chart. */
        activity: RunActivity | undefined;
        tasks: Task[];
        /** The group picked in the task list (`?group=`), if any. */
        group: string | undefined;
        onGroupChange: (group: string | undefined) => void;
        onViewAllRuns: () => void;
        onTaskClick: (taskName: string) => void;
        onRunClick: (taskName: string, runId: string) => void;
        // Runs that finished live moments ago; they animate in.
        motion: RunMotion;
    } = $props();

    const schedulingActive = $derived(systemStore.schedulingActive);

    let searchQuery = $state("");
    let taskFilter = $state<OverviewTaskFilter>("all");
    let sortBy = $state<OverviewTaskSortKey>("attention");

    // When the local scheduler is inactive, scheduling-owned controls are
    // hidden. Reset any selection that points at one so the view stays
    // coherent if schedulingActive flips false after first /api/daemon.
    $effect(() => {
        if (schedulingActive) return;
        if (SCHEDULING_FILTERS.has(taskFilter)) taskFilter = "all";
        if (sortBy === "next_run") sortBy = "attention";
    });

    let taskFilters = $derived(
        schedulingActive
            ? TASK_FILTERS
            : TASK_FILTERS.filter((filter) => !SCHEDULING_FILTERS.has(filter.value)),
    );
    let sortOptions = $derived(
        schedulingActive
            ? SORT_OPTIONS
            : SORT_OPTIONS.filter((option) => option.value !== "next_run"),
    );

    // Tick every 30s so relative-time labels ("in 2 hours") stay current
    // while the page sits open.
    const ticker = new TickingNow();
    $effect(() => ticker.start());

    let getInstanceCount = $derived(instanceCountResolver(tasks));
    let taskOverviews = $derived(buildTaskOverviews(tasks, recentRuns, runningRuns));
    let taskGroups = $derived(listTaskGroups(taskOverviews));
    // A group that no longer exists (renamed, then reloaded) shows everything.
    let selectedGroup = $derived(taskGroups.some((g) => g.name === group) ? group : undefined);
    // The group narrows the list and its tab counts; the panels above stay
    // global, so a failure in another group is still on screen.
    let groupOverviews = $derived(inTaskGroup(taskOverviews, selectedGroup));
    let taskCounts = $derived(countTaskOverviews(groupOverviews));
    let filteredTasks = $derived(
        filterTaskOverviews(groupOverviews, searchQuery, taskFilter, sortBy),
    );
    let attentionTasks = $derived(filterTaskOverviews(taskOverviews, "", "attention", "attention"));
    let runningNow = $derived(sortRunsByStartDesc(runningRuns));
    let upcomingTasks = $derived(
        schedulingActive ? filterTaskOverviews(taskOverviews, "", "scheduled", "next_run") : [],
    );
    // Recent activity is for finished work; running runs have their own
    // "Running now" pane. Pending runs are excluded too: a scheduled run is
    // pending for an instant, and listing it would make rows jump in and out.
    let completedRuns = $derived(
        sortRunsByStartDesc(recentRuns.filter((run: Run) => run.status === "ended")),
    );
    let recentActivity = $derived(completedRuns.slice(0, RECENT_ACTIVITY_LIMIT));

    let taskList = $state<HTMLElement>();
    /** Shows every task behind a panel's count, in the list below. */
    function showTasks(filter: OverviewTaskFilter) {
        taskFilter = filter;
        searchQuery = "";
        if (selectedGroup) onGroupChange(undefined);
        taskList?.scrollIntoView();
    }
</script>

<PageContainer variant="wide" class="space-y-5">
    <!-- A 2×2 grid: the runs card beside resources, the triage lists beside
         recent activity, so each row's cards share a top and a bottom. Each
         cell is a one-track grid so the card inside stretches to the row, and
         a single-card cell casts that card's lift, so no card's shadow falls on
         its neighbour (the triage lists cast their own). -->
    <div class="grid grid-cols-1 gap-5 *:grid xl:grid-cols-[minmax(0,1fr)_320px]">
        <div class="lift relative rounded-[3px]">
            <OverviewHero tasks={taskOverviews} {totalRuns} {activity} />
        </div>

        <div class="xl:col-start-1 xl:row-start-2">
            <OverviewSidePanels
                {attentionTasks}
                {runningNow}
                {upcomingTasks}
                now={ticker.now}
                {onTaskClick}
                {onRunClick}
                onShowTasks={showTasks}
                {getInstanceCount}
            />
        </div>

        <div class="lift relative rounded-[3px] xl:col-start-2 xl:row-start-1">
            <SystemResourcesPanel
                cpuUsage={systemStore.cpuUsage}
                memUsage={systemStore.memUsage}
                metricsHistory={systemStore.metricsHistory}
            />
        </div>

        <div class="lift relative rounded-[3px] xl:col-start-2 xl:row-start-2">
            <RecentActivityPanel
                {recentActivity}
                now={ticker.now}
                {onRunClick}
                {onViewAllRuns}
                {getInstanceCount}
                {motion}
            />
        </div>
    </div>

    <div bind:this={taskList} class="scroll-mt-6">
        <Card padding="lg">
            <TaskOverviewList
                {taskOverviews}
                {filteredTasks}
                now={ticker.now}
                bind:searchQuery
                bind:taskFilter
                bind:sortBy
                {taskCounts}
                {taskGroups}
                {selectedGroup}
                {onGroupChange}
                filterOptions={taskFilters}
                {sortOptions}
                {schedulingActive}
                {onTaskClick}
            />
        </Card>
    </div>
</PageContainer>
