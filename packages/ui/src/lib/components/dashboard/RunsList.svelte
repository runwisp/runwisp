<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import {
        Clock,
        ArrowUpDown,
        PanelLeftClose,
        PanelLeftOpen,
        Square,
        Trash,
        RotateCw,
        Timer,
    } from "@lucide/svelte";
    import { tick, untrack } from "svelte";
    import { createVirtualizer } from "@tanstack/svelte-virtual";
    import Button from "../Button.svelte";
    import Checkbox from "../Checkbox.svelte";
    import Dropdown from "../Dropdown.svelte";
    import { arrival, leave, prefersReducedMotion } from "../../actions/row-motion.js";
    import type { RunMotion } from "../../utils/run-motion.js";
    import EmptyState from "../EmptyState.svelte";
    import { BulkSelection } from "./bulk-selection.svelte.js";
    import RunFilterChips from "./RunFilterChips.svelte";
    import RunFilterPopover from "./RunFilterPopover.svelte";
    import RunListSkeleton from "./RunListSkeleton.svelte";
    import RunRow from "./RunRow.svelte";
    import type { RunOutputMatch } from "./types.js";
    import type { Run, RunSelector } from "@runwisp/common";
    import {
        activeFilterCount,
        emptyRunFilters,
        runFilterParams,
        type RunsListFilters,
    } from "./run-filters.js";
    import { instanceSuffix, rangeIds, runScalesByTask } from "./run-helpers.js";
    import { formatDateTime } from "../../utils/format.js";
    import { TickingNow } from "../../utils/ticking-now.svelte.js";

    type BulkHandler = (selector: RunSelector, affected: Run[]) => void;

    let {
        items,
        total,
        loading = false,
        filters = $bindable(),
        onLoadMore,
        selectedRunId = $bindable(null),
        onselect,
        showFilters = false,
        showTask = false,
        tasks = [],
        showTaskName = false,
        taskNameFilter,
        emptyText = "No runs yet",
        emptyDescription,
        bulkActions = false,
        onBulkCancel,
        onBulkDelete,
        onBulkRerun,
        getInstanceCount = () => 1,
        motion,
        outputSearch = false,
        outputQuery = "",
        outputMatches = null,
        outputSearchPending = false,
        outputSearchFailed = false,
        loadFailed = false,
        onRetry,
        usageBars = false,
        isServiceTask,
        folded = false,
        onToggleFold,
        onClearFilters,
    }: {
        items: Run[];
        total: number;
        loading?: boolean;
        filters: RunsListFilters;
        onLoadMore?: () => void;
        selectedRunId?: string | null;
        onselect?: (runId: string) => void;
        showFilters?: boolean;
        // Cross-task /runs view: lets the filter popover offer a Task select.
        // On a single task's page this stays false (the task is the page scope).
        showTask?: boolean;
        // Task list backing the popover's Task select (cross-task view only).
        tasks?: { name: string }[];
        showTaskName?: boolean;
        taskNameFilter?: string;
        emptyText?: string;
        emptyDescription?: string | undefined;
        bulkActions?: boolean;
        onBulkCancel?: BulkHandler;
        onBulkDelete?: BulkHandler;
        onBulkRerun?: BulkHandler;
        // Resolves a task's currently configured instance count so multi-instance
        // services render a 1-based #N suffix. Defaults to single-instance.
        getInstanceCount?: (taskName: string) => number;
        // Which runs arrived or were removed live moments ago: their rows animate
        // in or out. Page loads, scrolling and filtering never do.
        motion?: RunMotion;
        // Output search (history rail): filters runs by what they printed. The
        // parent owns the search box, the query and the async log search; this
        // component just renders the matched rows. `outputSearch` enables the
        // mode; `outputQuery` is the live query (drives the active state and
        // snippet highlighting).
        outputSearch?: boolean;
        outputQuery?: string;
        // run id → first matching line, supplied by the parent and growing while
        // it searches older runs. null = no results yet.
        outputMatches?: Map<string, RunOutputMatch> | null;
        // True while the query's results aren't complete (debounce window or
        // older runs still being searched).
        outputSearchPending?: boolean;
        // The search or the last page load failed. Loading stops until
        // `onRetry`, so a failing daemon isn't asked over and over.
        outputSearchFailed?: boolean;
        loadFailed?: boolean;
        onRetry?: (() => void) | undefined;
        // Three small bars per finished run, CPU time, RAM and lines printed,
        // scaled to its task's largest loaded run and colored against the task's
        // usual one, so a list mixing tasks judges each run against its own task.
        // The duration readout is colored against the usual run too.
        usageBars?: boolean;
        // Services run until stopped, so a long duration is no warning for them.
        isServiceTask?: ((taskName: string) => boolean) | undefined;
        // Folds the list to a thin strip that still counts the runs, giving the
        // run detail the width. Omitted where the screen keeps the list open.
        folded?: boolean;
        onToggleFold?: (() => void) | undefined;
        /** Called before resetting filters so a parent-owned search box can clear too. */
        onClearFilters?: (() => void) | undefined;
    } = $props();

    const scales = $derived(usageBars ? runScalesByTask(items, isServiceTask) : undefined);

    // Output search filters the rail by what each run printed; the query is the
    // parent's, this component only renders against it.
    const outputSearchActive = $derived(outputSearch && outputQuery.trim().length > 0);

    // Task-rail rows are one dense line (44px); the cross-task /runs view adds
    // the task name on a second line (63px). The row fills its slot but a 1px
    // margin above and below, so the whole slot is clickable and neighbouring
    // rows still never touch.
    // An output search adds the matching line below.
    const MATCH_ROW_HEIGHT = 76;
    const rowHeight = $derived(showTaskName ? 63 : outputSearchActive ? MATCH_ROW_HEIGHT : 44);
    const OVERSCAN = 8;
    const LOAD_AHEAD = 10;

    const selection = new BulkSelection();

    let scrollElement: HTMLDivElement | undefined = $state();
    // Height of the frosted header card (toolbar + filter chips, with its 8px
    // inset) floating over the top of the list. Rows scroll under it, so the
    // list starts below it, 8px clear of the card.
    let chromeHeight = $state(0);
    const listTop = $derived(chromeHeight + 8);

    // The header card floats over the list, so it can't see the list's
    // scrollbar. It stops this far short of the right edge to end where the
    // rows do: 0 for overlay scrollbars, the bar's width for classic ones.
    let scrollbarWidth = $state(0);
    $effect(() => {
        const el = scrollElement;
        if (!el) return;
        const ro = new ResizeObserver(() => {
            scrollbarWidth = el.offsetWidth - el.clientWidth;
        });
        ro.observe(el);
        return () => ro.disconnect();
    });

    // One clock for every row's age ("5m ago"), so they move on together.
    const clock = new TickingNow();
    $effect(() => clock.start());

    // Loaded runs that matched the output search, in list order.
    const matchedRuns = $derived(
        outputMatches ? items.filter((r: Run) => outputMatches.has(r.id)) : [],
    );
    const shownRuns = $derived(outputSearchActive ? matchedRuns : items);
    // Matches past the loaded pages, or ones the active filters leave out: only
    // loading further tells which.
    const unloadedMatches = $derived(
        outputSearchActive &&
            outputMatches !== null &&
            matchedRuns.length < outputMatches.size &&
            items.length < total,
    );
    const failed = $derived(loadFailed || (outputSearchActive && outputSearchFailed));

    const virtualizer = createVirtualizer<HTMLDivElement, HTMLDivElement>({
        count: 0,
        getScrollElement: () => scrollElement ?? null,
        estimateSize: () => rowHeight,
        overscan: OVERSCAN,
    });

    // `setOptions` always notifies the store (see @tanstack/svelte-virtual src),
    // so reading $virtualizer here would loop. Untrack the store read.
    // Pre-effect so the count lands in the same render as `items`: otherwise
    // the row pushed past the old count unmounts for a frame and remounts
    // without its slide. A pre-effect first runs before `bind:this`, so it also
    // re-runs once the scroll element exists or the virtualizer never attaches.
    $effect.pre(() => {
        const count = shownRuns.length;
        const scrollMargin = listTop;
        const scrollPaddingStart = chromeHeight;
        if (!scrollElement) return;
        untrack(() => $virtualizer.setOptions({ count, scrollMargin, scrollPaddingStart }));
    });
    // The virtualizer keeps row sizes it has measured, so tell it they changed.
    $effect.pre(() => {
        void rowHeight;
        untrack(() => {
            $virtualizer.measure();
        });
    });

    // Load on as the end of the list comes near. A search with too few loaded
    // matches to reach the end of the view keeps going until it finds more.
    $effect(() => {
        const last = $virtualizer.getVirtualItems().at(-1);
        if (loading || loadFailed || items.length >= total) return;
        if (outputSearchActive ? !unloadedMatches : !last) return;
        if (!last || last.index >= shownRuns.length - LOAD_AHEAD) onLoadMore?.();
    });

    // Scroll a programmatically-selected run (deep link, detail-panel click) into
    // view, since its row may be outside the virtual window. Tracked on
    // selectedRunId/items only; the virtualizer access is untracked to avoid the
    // setOptions-style notify loop (effect_update_depth_exceeded, see above).
    let lastScrolled: string | null = null;
    $effect(() => {
        const id = selectedRunId;
        const index = shownRuns.findIndex((r: Run) => r.id === id);
        if (!id) {
            lastScrolled = null;
            return;
        }
        // -1: not loaded yet. The effect re-runs as items grows, so a deep link
        // resolves once its page arrives; we don't chase it with onLoadMore.
        if (index === -1) return;
        if (id === lastScrolled) return; // already handled; don't re-yank on re-render
        if (!scrollElement) return;
        lastScrolled = id;
        // "auto" only scrolls when the row is off-screen, so visible selections
        // (and manual clicks) don't jump. A live arrival taking focus glides
        // there so the operator sees where it went; deep links jump.
        const behavior = motion?.arrived(id) && !prefersReducedMotion() ? "smooth" : "auto";
        // On the first render the virtualizer gets its row count only after this
        // effect, and scrolling an empty list goes nowhere.
        void tick().then(() => {
            $virtualizer.scrollToIndex(index, { align: "auto", behavior });
        });
    });

    function selectRun(runId: string) {
        selectedRunId = runId;
        onselect?.(runId);
    }

    // Shift+click range select: ticks every row between the anchor and the
    // clicked row, in the order the rail shows them. The anchor is the last row
    // toggled with a plain click, or else the open run, so "open a run, then
    // shift+click another" works like a file manager.
    let anchorId: string | null = null;

    function toggleRow(runId: string) {
        selection.toggle(runId);
        anchorId = runId;
    }

    function selectRange(runId: string) {
        const ids = rangeIds(
            shownRuns.map((r: Run) => r.id),
            anchorId,
            selectedRunId ?? null,
            runId,
        );
        if (!ids) {
            toggleRow(runId);
            return;
        }
        selection.selectMany(ids);
        anchorId = runId;
    }

    // Loaded selected rows drive the per-status buttons; the count covers every
    // matching run, since select-all also takes the ones not loaded yet.
    let selectedRuns = $derived(items.filter((r: Run) => selection.isSelected(r.id)));
    let selectionCount = $derived(
        selection.count(
            total,
            items.map((r: Run) => r.id),
        ),
    );
    let hasSelection = $derived(selectionCount > 0);
    // Select-all reaches past the loaded page; those runs are almost always
    // finished, so Delete stays offered even if every loaded one is running.
    let unloadedSelected = $derived(selection.matchingAll && items.length < total);
    // Task-rail rows overlay the checkbox on the status dot (it appears on hover
    // or once a selection exists). selectionActive forces all checkboxes visible
    // so the operator can extend the selection without hunting per-row hovers.
    let selectionActive = $derived(bulkActions && hasSelection);

    let anyRunning = $derived(selectedRuns.some((r: Run) => r.status === "running"));
    let anyTerminal = $derived(
        unloadedSelected ||
            selectedRuns.some((r: Run) => r.status !== "running" && r.status !== "pending"),
    );

    // The selector's filter is the same RunFilter the list query uses, so a
    // "select all matching" bulk op targets exactly the rows on screen. The
    // popover dimensions only apply where the popover is shown; the task scope
    // (page-injected or popover-set) always applies.
    function buildSelectorFilter(): NonNullable<RunSelector["filter"]> {
        const filter: NonNullable<RunSelector["filter"]> = showFilters
            ? runFilterParams(filters)
            : {};
        const taskName = taskNameFilter || filters.taskName;
        if (taskName) filter.taskName = taskName;
        return filter;
    }

    function emitBulk(handler: BulkHandler | undefined, predicate: (r: Run) => boolean) {
        if (!handler) return;
        const affected = selectedRuns.filter(predicate);
        if (affected.length === 0 && !unloadedSelected) return;
        // In explicit mode the selector is narrowed to the affected rows, so
        // the server is never asked to touch rows the UI excluded.
        handler(
            selection.selector(
                buildSelectorFilter(),
                affected.map((r) => r.id),
            ),
            affected,
        );
        selection.clear();
    }

    function handleMasterToggle() {
        if (hasSelection) selection.clear();
        // The server can't filter by output, so under an output search
        // "all" means the matched rows on screen, picked explicitly.
        else if (outputSearchActive) selection.selectMany(matchedRuns.map((r: Run) => r.id));
        else selection.selectAll();
    }

    const SORTS: {
        label: string;
        field: RunsListFilters["sortField"];
        direction: "asc" | "desc";
    }[] = [
        { label: "Newest first", field: undefined, direction: "desc" },
        { label: "Oldest first", field: undefined, direction: "asc" },
        { label: "Longest first", field: "duration", direction: "desc" },
        { label: "Shortest first", field: "duration", direction: "asc" },
    ];

    // Reassign the whole object (not just the properties): the parent reads
    // `filters` through a multi-level `bind:`, and a fresh reference is what
    // reliably re-triggers its fetch effect.
    const sortItems = $derived(
        SORTS.map((sort) => ({
            label: sort.label,
            selected:
                sort.field === filters.sortField &&
                sort.direction === (filters.sortDirection || "desc"),
            onClick: () => {
                filters = { ...filters, sortField: sort.field, sortDirection: sort.direction };
            },
        })),
    );

    // An empty list under filters says so, rather than claiming no runs exist.
    const filtered = $derived(activeFilterCount(filters) > 0 || filters.search !== "");
    function clearFilters() {
        onClearFilters?.();
        filters = {
            ...emptyRunFilters(),
            sortDirection: filters.sortDirection,
            sortField: filters.sortField,
        };
    }

    // The count stands in for a title: "12 runs", or matches while searching.
    // Empty until the first page lands, when the count isn't known yet.
    const countLabel = $derived.by(() => {
        if (outputSearchActive) {
            const more = unloadedMatches || outputSearchPending ? "+" : "";
            return `${String(matchedRuns.length)}${more} of ${String(total)}`;
        }
        if (loading && items.length === 0) return "";
        return `${String(total)} ${total === 1 ? "run" : "runs"}`;
    });
</script>

{#if folded && onToggleFold}
    <button
        type="button"
        class="flex w-[30px] shrink-0 flex-col items-center gap-2 border-r border-outline bg-surface-raised pt-2.5 font-mono text-xs text-on-surface-muted hover:text-on-surface hover:bevel-neutral"
        title="Show run list"
        aria-label="Show run list"
        aria-expanded="false"
        onclick={onToggleFold}
    >
        <PanelLeftOpen size={16} />
        <span class="tabular-nums [writing-mode:vertical-rl]">{countLabel}</span>
    </button>
{:else}
    <!-- A borderless rail that fills its column, divided from the detail panel by
     a single right border. -->
    <div
        class="relative z-[1] flex h-full w-full flex-col overflow-hidden border-b border-outline bg-surface-raised md:w-[312px] md:shrink-0 md:border-r md:border-b-0"
    >
        <div
            bind:clientHeight={chromeHeight}
            class="pointer-events-none absolute top-0 left-0 z-10 px-2 pt-2"
            style:right="{scrollbarWidth}px"
        >
            <div class="pointer-events-auto overflow-hidden rounded-[3px] frost shadow-float">
                <div
                    class="flex items-center gap-2 border-b px-3 py-2 {hasSelection
                        ? 'border-outline-faint bg-primary-soft/40'
                        : 'border-transparent'}"
                >
                    {#if bulkActions}
                        <Checkbox
                            size="sm"
                            class="shrink-0"
                            checked={selection.allSelected}
                            indeterminate={hasSelection && !selection.allSelected}
                            onclick={(e) => {
                                handleMasterToggle();
                                e.currentTarget.checked = selection.allSelected;
                            }}
                            title={hasSelection ? "Clear selection" : "Select all"}
                            aria-label={hasSelection ? "Clear selection" : "Select all"}
                        />
                    {/if}

                    {#if hasSelection}
                        <span class="font-mono text-xs font-medium text-on-surface tabular-nums">
                            {selectionCount} selected
                        </span>
                        <div class="ml-auto flex items-center gap-1">
                            {#if onBulkRerun}
                                <Button
                                    variant="ghost"
                                    size="xs"
                                    class="h-7 w-7 px-0"
                                    onclick={() => emitBulk(onBulkRerun, () => true)}
                                    title="Re-run task{selectionCount === 1 ? '' : 's'}"
                                >
                                    {#snippet icon()}<RotateCw size={14} />{/snippet}
                                </Button>
                            {/if}
                            {#if onBulkCancel && anyRunning}
                                <Button
                                    variant="ghost"
                                    size="xs"
                                    class="h-7 w-7 px-0"
                                    onclick={() =>
                                        emitBulk(onBulkCancel, (r) => r.status === "running")}
                                    title="Cancel running run{selectionCount === 1 ? '' : 's'}"
                                >
                                    {#snippet icon()}<Square size={14} />{/snippet}
                                </Button>
                            {/if}
                            {#if onBulkDelete && anyTerminal}
                                <Button
                                    variant="danger"
                                    size="xs"
                                    class="h-7 w-7 px-0"
                                    onclick={() =>
                                        emitBulk(
                                            onBulkDelete,
                                            (r) => r.status !== "running" && r.status !== "pending",
                                        )}
                                    title="Delete run{selectionCount === 1 ? '' : 's'}"
                                >
                                    {#snippet icon()}<Trash size={14} />{/snippet}
                                </Button>
                            {/if}
                        </div>
                    {:else}
                        <span
                            class="shrink-0 font-mono text-xs whitespace-nowrap text-on-surface-muted tabular-nums"
                        >
                            {countLabel}
                        </span>
                        <div class="ml-auto flex items-center gap-1">
                            {#if showFilters}
                                <RunFilterPopover bind:filters {showTask} {tasks} />
                            {/if}
                            <Dropdown items={sortItems} triggerLabel="Sort runs" size="sm">
                                {#snippet trigger()}
                                    {#if filters.sortField === "duration"}
                                        <Timer size={14} />
                                    {:else}
                                        <ArrowUpDown
                                            size={14}
                                            class={filters.sortDirection === "asc"
                                                ? "rotate-180"
                                                : ""}
                                        />
                                    {/if}
                                {/snippet}
                            </Dropdown>
                            {#if onToggleFold}
                                <Button
                                    variant="ghost"
                                    size="xs"
                                    class="h-7 w-7 px-0"
                                    onclick={onToggleFold}
                                    title="Hide run list"
                                    aria-label="Hide run list"
                                    aria-expanded="true"
                                >
                                    {#snippet icon()}
                                        <PanelLeftClose size={14} />
                                    {/snippet}
                                </Button>
                            {/if}
                        </div>
                    {/if}
                </div>

                {#if showFilters}
                    <RunFilterChips bind:filters {showTask} />
                {/if}
            </div>
        </div>

        <div
            bind:this={scrollElement}
            class="min-h-0 flex-1 overflow-y-auto px-2 py-2"
            style:padding-top="{listTop}px"
        >
            {#if shownRuns.length === 0 && failed && !loading}
                {@render failure()}
            {:else if outputSearchActive && shownRuns.length === 0}
                {#if outputSearchPending || unloadedMatches}
                    <RunListSkeleton label="Searching output" {showTaskName} />
                {:else}
                    <div
                        class="px-4 py-8 text-center text-xs leading-relaxed text-on-surface-muted"
                    >
                        No output matches
                        <b class="font-mono text-on-surface">“{outputQuery.trim()}”</b>.<br />
                        Try a different term.
                    </div>
                {/if}
            {:else if items.length === 0 && loading}
                <RunListSkeleton label="Loading runs" {showTaskName} />
            {:else if items.length === 0 && filtered}
                <EmptyState
                    title="No matching runs"
                    description="No run matches the current filters."
                    icon={Clock}
                    iconSize={32}
                    class="py-8"
                >
                    {#snippet actions()}
                        <Button variant="secondary" size="sm" onclick={clearFilters}>
                            Clear filters
                        </Button>
                    {/snippet}
                </EmptyState>
            {:else if items.length === 0 && emptyText}
                <EmptyState
                    title={emptyText}
                    description={emptyDescription}
                    icon={Clock}
                    iconSize={32}
                    class="py-8"
                />
            {:else}
                <div
                    style:height="{$virtualizer.getTotalSize()}px"
                    style:width="100%"
                    style:position="relative"
                >
                    {#each $virtualizer.getVirtualItems() as row (shownRuns[row.index]?.id ?? row.index)}
                        {const run = $derived(shownRuns[row.index])}
                        {#if run}
                            <!-- The transform transition slides rows aside when a live
                             run is inserted or removed. Navigation never animates:
                             filter/sort/task changes remount rows, pagination
                             appends, and scrolling doesn't move a row. `leave`
                             is global because this {#if}, not the row's each
                             item, is the block it would otherwise wait for; it
                             only plays for runs removed live. -->
                            <div
                                data-run-id={run.id}
                                use:arrival={motion?.arrived(run.id) ?? false}
                                out:leave|global={motion?.removed}
                                class="group/row flex items-center gap-1 transition-transform duration-200 ease-out motion-reduce:transition-none"
                                style:transition-delay="var(--rw-shift-delay, 0ms)"
                                style:position="absolute"
                                style:top="0"
                                style:left="0"
                                style:width="100%"
                                style:height="{row.size}px"
                                style:transform="translateY({row.start - listTop}px)"
                            >
                                {#if bulkActions}
                                    {@render rowCheckboxOverlay(run)}
                                {/if}
                                {@render runRow(
                                    run,
                                    outputSearchActive ? outputMatches?.get(run.id) : undefined,
                                )}
                            </div>
                        {/if}
                    {/each}
                </div>
                {#if failed && !loading}
                    {@render failure()}
                {:else if outputSearchActive && outputSearchPending}
                    <p
                        class="animate-pulse px-4 py-3 text-center text-xs text-on-surface-muted"
                        role="status"
                    >
                        Searching older runs…
                    </p>
                {/if}
            {/if}
        </div>
    </div>
{/if}

{#snippet failure()}
    <div
        class="flex flex-col items-center gap-2 px-4 py-4 text-center text-xs text-on-surface-muted"
        role="alert"
    >
        {outputSearchActive && outputSearchFailed ? "Search failed" : "Could not load the runs"}
        {#if onRetry}
            <Button variant="secondary" size="xs" onclick={onRetry}>Retry</Button>
        {/if}
    </div>
{/snippet}

<!-- Row checkbox: sits over the status dot (which fades out beneath it) so the
     row keeps the artifact's geometry. Lives in the row wrapper (not the button)
     to keep the markup valid, positioned to land on the dot. The checkbox's
     label is 28px, so the hover/click hitbox is comfortable without enlarging
     the visible box. -->
{#snippet rowCheckboxOverlay(run: Run)}
    <Checkbox
        size="sm"
        class="absolute top-1/2 left-[2px] z-10 size-7 -translate-y-1/2 items-center! justify-center focus-within:opacity-100 {selectionActive
            ? ''
            : 'opacity-0 group-hover/row:opacity-100'}"
        checked={selection.isSelected(run.id)}
        onclick={(e) => {
            e.stopPropagation();
            if (e.shiftKey) selectRange(run.id);
            else toggleRow(run.id);
            // The browser already flipped the box; a range over a ticked
            // row leaves the state unchanged, so put the box back in step.
            e.currentTarget.checked = selection.isSelected(run.id);
        }}
        aria-label={`Select run from ${formatDateTime(run.startedAt ?? run.createdAt)}`}
    />
{/snippet}

{#snippet runRow(run: Run, match: RunOutputMatch | undefined)}
    {const scale = $derived(scales?.get(run.taskName))}
    <RunRow
        {run}
        active={selectedRunId === run.id}
        suffix={instanceSuffix(run.instanceIndex, getInstanceCount(run.taskName))}
        {showTaskName}
        {match}
        {outputQuery}
        {bulkActions}
        {selectionActive}
        usage={usageBars ? (scale?.usage ?? null) : undefined}
        output={scale?.output}
        durationUsual={scale?.durationUsual}
        now={clock.now}
        onselect={selectRun}
        onshiftselect={bulkActions ? selectRange : undefined}
    />
{/snippet}
