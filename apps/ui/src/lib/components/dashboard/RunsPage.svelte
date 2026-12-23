<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { untrack } from "svelte";
    import { isService } from "@runwisp/common";
    import type { RunsListFilters } from "@runwisp/ui";
    import { RunsList, RunDetailPanel } from "@runwisp/ui";
    import { runsApi } from "#lib/api.ts";
    import { authStore, headerSearchStore, systemStore, taskStore } from "#lib/stores/index.ts";
    import type { LiveRuns } from "#lib/utils/live-runs.svelte.ts";
    import { createRunSelection } from "#lib/utils/run-selection.svelte.ts";
    import LazyChat from "#lib/components/chat/LazyChat.svelte";
    import { HistoryRail } from "#lib/utils/history-rail.svelte.ts";
    import { RUN_USAGE_OPEN_KEY, StoredFlag } from "#lib/utils/stored-flag.svelte.ts";
    import { instanceCountResolver } from "#lib/utils/task.ts";

    let {
        live,
        filters = $bindable(),
        initialRunId,
        onSelectRun,
    }: {
        live: LiveRuns;
        filters: RunsListFilters;
        initialRunId: string | null;
        // Reports explicit picks (not the auto-fallback) so the URL can mirror them.
        onSelectRun: (runId: string | null) => void;
    } = $props();

    const getInstanceCount = $derived(instanceCountResolver(taskStore.items));
    const serviceNames = $derived(
        new Set(taskStore.items.filter((t) => isService(t.kind)).map((t) => t.name)),
    );

    const usageOpen = new StoredFlag(RUN_USAGE_OPEN_KEY);
    const rail = new HistoryRail(untrack(() => !!initialRunId));
    // `live` and `onSelectRun` are fixed for the page's lifetime.
    // svelte-ignore state_referenced_locally
    const selection = createRunSelection({
        live,
        getInitialRunId: () => initialRunId,
        onSeeded: () => rail.picked(),
        onSelectRun,
    });

    // The header search filters this list by task name or run ID.
    $effect(() => {
        headerSearchStore.register({
            placeholder: "Search runs by task or ID…",
            onSearch: (q) => {
                filters.search = q;
                rail.searched(q);
            },
        });
        return () => headerSearchStore.unregister();
    });

    let panes = $derived(rail.panes(!!selection.selectedRun, false));
</script>

<!-- Full-bleed (cancelling AppLayout's p-6): the history rail and detail panel
     sit in one card below the header card, divided only by the rail's right
     border, the same frame as a task's detail page. -->
<div class="-m-6 flex h-[calc(100%+3rem)] min-h-0 flex-col">
    <div
        class="mt-2 flex min-h-0 flex-1 flex-col *:relative *:flex *:min-h-0 *:flex-col md:flex-row md:*:flex-row lg:gap-2 lg:*:lift lg:*:*:rounded-[3px] lg:*:rounded-[3px] lg:*:*:border-0 lg:*:*:shadow-card"
    >
        {#if panes.list}
            <div class="h-full md:shrink-0">
                <RunsList
                    items={live.source.items}
                    total={live.source.total}
                    loading={live.loading}
                    bind:filters
                    onLoadMore={() => live.source.loadMore()}
                    selectedRunId={selection.selectedRunId}
                    onselect={(id) => {
                        selection.userSelectedRunId = id;
                        rail.picked();
                    }}
                    showFilters
                    showTask
                    tasks={taskStore.items}
                    showTaskName
                    emptyText="No runs found"
                    emptyDescription="Trigger a task manually with Re-run, or wait for a schedule to fire."
                    bulkActions={!authStore.current.readOnly}
                    onBulkCancel={selection.handleBulkCancel}
                    onBulkDelete={selection.handleBulkDelete}
                    onBulkRerun={selection.handleBulkRerun}
                    {getInstanceCount}
                    motion={live.source.motion}
                    usageBars
                    loadFailed={live.source.error !== null}
                    onRetry={live.source.retry}
                    isServiceTask={(name) => serviceNames.has(name)}
                    folded={rail.listFolded}
                    onToggleFold={rail.collapsible ? rail.toggleList : undefined}
                    onClearFilters={() => headerSearchStore.clear()}
                />
            </div>
        {/if}

        {#if panes.detail}
            <div class="min-w-0 flex-1">
                <RunDetailPanel
                    run={selection.selectedRun}
                    {...live.logSession}
                    showTaskName
                    onDelete={authStore.current.readOnly ? undefined : selection.deleteSingle}
                    onBack={rail.phone ? rail.back : undefined}
                    {getInstanceCount}
                    getLiveUsage={(id) => systemStore.runUsage(id)}
                    fetchUsage={runsApi.getUsage}
                    bind:usageOpen={usageOpen.current}
                    fetchStreak={runsApi.getStreak}
                    onOpenRun={selection.open}
                    motion={live.source.motion}
                    notFound={selection.deepLinkMissing}
                    loading={(live.loading && live.source.items.length === 0) ||
                        selection.deepLinkPending}
                >
                    {#snippet chat(run, showLog)}
                        <LazyChat
                            {run}
                            runs={live.source.items}
                            readOnly={authStore.current.readOnly}
                            onShowLog={showLog}
                            onTurn={selection.open}
                        />
                    {/snippet}
                </RunDetailPanel>
            </div>
        {/if}
    </div>
</div>
