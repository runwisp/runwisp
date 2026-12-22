<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { untrack } from "svelte";
    import { goto } from "$app/navigation";
    import { page } from "$app/stores";
    import { resolve } from "$app/paths";
    import { OverviewPage, OverviewSkeleton } from "$lib/components/dashboard";
    import { activityWindowStart } from "$lib/components/dashboard/overview-activity";
    import { RunMotion, type DaemonStats } from "@runwisp/ui";
    import AsyncDataView from "$lib/components/AsyncDataView.svelte";
    import { runsApi } from "$lib/api";
    import { connectionStore, runUpdatesStore, systemStore, taskStore } from "$lib/stores";
    import { mergeRuns } from "$lib/utils/overview-runs";
    import { AsyncData } from "$lib/utils/async-data.svelte";
    import type { Run, RunActivity } from "@runwisp/common";

    const RECENT_RUN_LIMIT = 16;
    const RUNNING_RUN_LIMIT = 8;
    const ACTIVITY_HOURS = 24;
    // Run events refetch the activity chart after this pause, so a burst of
    // runs costs one request; the interval rolls the window over idle hours.
    const ACTIVITY_DEBOUNCE_MS = 2000;
    const ACTIVITY_REFRESH_MS = 5 * 60_000;

    const isRunning = (run: Run) => run.status === "running";

    interface DashboardState {
        recentRuns: Run[];
        runningRuns: Run[];
        totalRuns: number;
    }

    let dashState = $state<DashboardState>({
        recentRuns: [],
        runningRuns: [],
        totalRuns: 0,
    });

    const pageData = new AsyncData(async () => {
        // Refetch tasks too: next-run times may have advanced while this page
        // was closed. The overview reads them from taskStore.
        const [, recentRunsRes, runningRunsRes] = await Promise.all([
            taskStore.load(),
            runsApi.getAll({
                limit: RECENT_RUN_LIMIT,
                sortField: "startedAt",
                sortDirection: "desc",
            }),
            runsApi.getAll({
                limit: RUNNING_RUN_LIMIT,
                status: "running",
                sortField: "startedAt",
                sortDirection: "desc",
            }),
        ]);
        return {
            recentRuns: recentRunsRes.runs,
            runningRuns: runningRunsRes.runs,
            // Unfiltered total → every run ever recorded, for the "total runs" pane.
            totalRuns: recentRunsRes.total,
        };
    });

    let stats = $derived.by<DaemonStats>(() => {
        let completed = 0;
        let successes = 0;

        for (const r of dashState.recentRuns) {
            if (r.status === "ended") {
                completed++;
                if (r.endReason === "succeeded") successes++;
            }
        }

        const successRate = completed > 0 ? (successes / completed) * 100 : 0;

        return {
            activeTasks: dashState.runningRuns.length,
            successRate: Math.round(successRate * 10) / 10,
            cpuUsage: systemStore.cpuUsage,
            memUsage: systemStore.memUsage,
        };
    });

    // Runs per hour over the last day, for the overview's activity chart. The
    // window starts on a local hour, so the bars line up with the clock.
    let activity = $state<RunActivity | undefined>();
    let activityTimer: ReturnType<typeof setTimeout> | undefined;

    async function loadActivity() {
        try {
            activity = await runsApi.getActivity(
                activityWindowStart(new Date(), ACTIVITY_HOURS),
                ACTIVITY_HOURS,
            );
        } catch {
            // Keep the last chart; the next run event or interval tries again.
        }
    }

    function loadActivitySoon() {
        clearTimeout(activityTimer);
        activityTimer = setTimeout(() => void loadActivity(), ACTIVITY_DEBOUNCE_MS);
    }

    $effect(() => {
        void loadActivity();
        const interval = setInterval(() => void loadActivity(), ACTIVITY_REFRESH_MS);
        return () => {
            clearInterval(interval);
            clearTimeout(activityTimer);
        };
    });

    // Runs that finish while the page is open slide into Recent activity.
    const motion = new RunMotion();

    $effect(() => {
        const unsubscribe = runUpdatesStore.subscribeToUpdates((event) => {
            loadActivitySoon();
            // Tasks carry nextRunAt and their own lastRun, which the overview
            // falls back to for runs outside the capped lists below. Any run
            // event can outdate them. (The layout handles tasks.changed.)
            taskStore.refreshSoon();
            if (event.type === "run.deleted") {
                const { runId } = event.data;
                dashState.recentRuns = dashState.recentRuns.filter((r) => r.id !== runId);
                dashState.runningRuns = dashState.runningRuns.filter((r) => r.id !== runId);
                dashState.totalRuns = Math.max(0, dashState.totalRuns - 1);
                return;
            }
            const run = event.data.run;
            if (run.status === "ended") motion.markArrived(run.id);

            dashState.recentRuns = mergeRuns(dashState.recentRuns, [run], RECENT_RUN_LIMIT);
            dashState.runningRuns = mergeRuns(
                dashState.runningRuns,
                [run],
                RUNNING_RUN_LIMIT,
                isRunning,
            );

            if (event.type === "run.created") dashState.totalRuns += 1;
        });

        // A reconnect/resync refetches the snapshot, but merging it into the
        // stale lists can never drop runs that ended or were deleted while
        // events were lost. Clear them so the snapshot replaces the state.
        const offReconnect = connectionStore.onReconnect(() => {
            dashState.recentRuns = [];
            dashState.runningRuns = [];
        });

        void pageData.fetch();

        return () => {
            unsubscribe();
            offReconnect();
        };
    });

    $effect(() => {
        const data = pageData.data;
        if (data) {
            dashState.totalRuns = data.totalRuns;
            // Merge the snapshot through the same phase-order guard the SSE path
            // uses, so a fetch that resolves with an older view can't revert a
            // run the live stream already advanced (e.g. finished → running).
            // Read the current runs untracked: the merge folds them into itself,
            // so tracking them here would make this effect re-trigger on its own
            // writes and loop until Svelte aborts it (effect_update_depth_exceeded).
            untrack(() => {
                dashState.recentRuns = mergeRuns(
                    dashState.recentRuns,
                    data.recentRuns,
                    RECENT_RUN_LIMIT,
                );
                dashState.runningRuns = mergeRuns(
                    dashState.runningRuns,
                    data.runningRuns,
                    RUNNING_RUN_LIMIT,
                    isRunning,
                );
            });
        }
    });

    // The task list's group filter lives in the URL (/?group=Backups), so a
    // reload keeps it and an operator can bookmark their area.
    let group = $derived($page.url.searchParams.get("group") ?? undefined);

    function handleGroupChange(next: string | undefined) {
        const url = new URL($page.url);
        if (next) url.searchParams.set("group", next);
        else url.searchParams.delete("group");
        // eslint-disable-next-line svelte/no-navigation-without-resolve
        void goto(`${resolve("/")}${url.search}`, {
            replaceState: true,
            keepFocus: true,
            noScroll: true,
        });
    }

    async function handleTaskClick(taskName: string) {
        await goto(resolve(`/tasks/${taskName}`));
    }

    async function handleRunClick(taskName: string, runId: string) {
        await goto(resolve(`/tasks/${taskName}/${runId}`));
    }
</script>

<AsyncDataView data={pageData}>
    {#snippet skeleton()}<OverviewSkeleton />{/snippet}
    <OverviewPage
        {stats}
        recentRuns={dashState.recentRuns}
        runningRuns={dashState.runningRuns}
        totalRuns={dashState.totalRuns}
        {activity}
        tasks={taskStore.items}
        {group}
        onGroupChange={handleGroupChange}
        onViewAllRuns={() => goto(resolve("/runs"))}
        onTaskClick={handleTaskClick}
        onRunClick={handleRunClick}
        {motion}
    />
</AsyncDataView>
