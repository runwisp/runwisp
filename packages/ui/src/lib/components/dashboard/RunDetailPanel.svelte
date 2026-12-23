<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import { Play, MousePointerClick, ArrowLeft, SearchX } from "@lucide/svelte";
    import EmptyState from "../EmptyState.svelte";
    import LogConsole from "../LogConsole.svelte";
    import Tooltip from "../Tooltip.svelte";
    import { prefersReducedMotion } from "../../actions/row-motion.js";
    import type { RunMotion } from "../../utils/run-motion.js";
    import type { LogEvent, LogSlice } from "../../log-console/types.js";
    import type { SearchLogFn } from "../../log-console/log-find.svelte.js";
    import { TickingNow } from "../../utils/ticking-now.svelte.js";
    import { runStatus, type ResourceUsage, type Run } from "@runwisp/common";
    import RunActions from "./RunActions.svelte";
    import RunConsoleFrame from "./RunConsoleFrame.svelte";
    import RunFacts from "./RunFacts.svelte";
    import RunHeaderLine from "./RunHeaderLine.svelte";
    import SkipStreak from "./SkipStreak.svelte";
    import RunUsage from "./RunUsage.svelte";
    import type { FetchUsageFn } from "./types.js";
    import { RUN_STATUS_CONFIG } from "./status-config.js";
    import {
        runDuration,
        runExitLabel,
        RUN_VERDICTS,
        instanceSuffix,
        runUsageLabel,
    } from "./run-helpers.js";

    let {
        run,
        fetchLogs,
        streamLogs,
        fetchLineHistory,
        searchLog,
        findSeed,
        showTaskName = false,
        onDelete,
        onRun,
        onRunAgain,
        onStop,
        onRunTask,
        onBack,
        highlightLine = null,
        outputRedirect,
        getInstanceCount = () => 1,
        getLiveUsage = () => undefined,
        motion,
        notFound = false,
        loading = false,
        headerLayout = "stacked",
        stopLabel,
        emptyTitle,
        emptyDescription,
        fetchStreak,
        onOpenRun,
        chat,
        fetchUsage,
        usageOpen = $bindable(false),
    }: {
        run: Run | undefined;
        fetchLogs: (
            runId: string,
            from: number,
            to: number,
        ) => Promise<LogSlice | LogEvent | undefined> | LogSlice | LogEvent | undefined;
        streamLogs?: (
            runId: string,
            onEvent: (event: LogEvent) => void,
            initialState?: { fromLine: number },
        ) => () => void;
        // Resolves the prior whole-region frames of a settled progress bar /
        // redraw line so the log console can offer inline rewind. Optional.
        fetchLineHistory?: (runId: string, lineNum: number) => Promise<string[][]>;
        // Searches one run's log; turns on the console's find bar. Optional.
        searchLog?: SearchLogFn | undefined;
        // Query the find bar opens with on each shown run (see RunConsoleFrame).
        findSeed?: string | undefined;
        showTaskName?: boolean;
        onDelete?: ((runId: string) => void) | undefined;
        // Start a new run with default options. When set, the action cluster's
        // primary control is a Run button (the cold-start / re-trigger path).
        onRun?: (() => void) | undefined;
        // Re-run reusing the selected run's parameters. Passed only when the task
        // actually has parameters (otherwise it is identical to onRun); it becomes
        // the dropdown half of the Run split button. Omitted on the cross-task
        // runs page or for tasks whose API trigger is disabled.
        onRunAgain?: (() => void) | undefined;
        // Stop the selected run while it is live. When provided and the run is
        // running, the action cluster shows Stop alongside Run.
        onStop?: ((runId: string) => void) | undefined;
        // Trigger the task from the empty state (no run selected yet), the
        // cold-start path so a never-run task is still launchable from here.
        onRunTask?: (() => void) | undefined;
        // Return to the run list when the panel replaces it (a phone), shown as
        // a back arrow in the header's top-left corner.
        onBack?: (() => void) | undefined;
        highlightLine?: number | null;
        // The task's outputRedirect: an empty log then says where the output went.
        outputRedirect?: string | undefined;
        // Resolves a task's currently configured instance count so multi-instance
        // services render a 1-based #N suffix. Defaults to single-instance.
        getInstanceCount?: (taskName: string) => number;
        // Live CPU and memory of a running run, by run ID; undefined when it
        // isn't measured. Shown in the header while the run is running.
        getLiveUsage?: (runId: string) => ResourceUsage | undefined;
        // Which runs arrived or were removed live moments ago. The panel eases in
        // when a new run takes it (triggered, or a scheduled run auto-selected)
        // or when its run was deleted and another takes its place; picking a
        // run by hand swaps instantly.
        motion?: RunMotion;
        // True when a deep-linked run id resolved to no run (deleted by retention,
        // or never existed). The empty state then says so plainly instead of the
        // generic "Select a run", the caller must not silently substitute another.
        notFound?: boolean;
        // True while there is no run to show *yet* (the run list or a deep-linked
        // run is still loading), so the empty state doesn't claim "No runs yet".
        loading?: boolean;
        // "stacked": verdict over a fact line, with room for the task name.
        // "line": one line whose facts fold into ⋯ when it runs out of room,
        // for a page that already names the task.
        headerLayout?: "stacked" | "line";
        // Label of the stop button, "Stop" by default.
        stopLabel?: string;
        // Empty-state copy for when no run is selected, replacing the default.
        emptyTitle?: string;
        emptyDescription?: string;
        // Lists a skipped run's streak (consecutive skips of its task) above its
        // console, and opens one of them. Both are needed to show it.
        fetchStreak?: (streakId: string) => Promise<{ runs: Run[]; total: number }>;
        onOpenRun?: (run: Run) => void;
        // Body of a run an AI agent worked in (run.chatId), in place of its log.
        // The header then switches between the two.
        chat?: Snippet<[run: Run, showLog: () => void]>;
        // Loads a run's CPU and memory history. When set, a measured run's
        // usage in the header opens its chart; bind usageOpen to remember that.
        fetchUsage?: FetchUsageFn;
        usageOpen?: boolean;
    } = $props();

    function easeInFresh(node: HTMLElement, runId: string) {
        let shown = runId;
        const play = (id: string) => {
            const previous = shown;
            shown = id;
            if (!motion?.arrived(id) && !motion?.removed(previous)) return;
            if (prefersReducedMotion()) return;
            node.animate(
                [
                    { opacity: 0.35, translate: "0 6px" },
                    { opacity: 1, translate: "0 0" },
                ],
                { duration: 200, easing: "cubic-bezier(0.2, 0.8, 0.2, 1)" },
            );
        };
        play(runId);
        return { update: play };
    }

    // The console's view state, shared with its controls in the run header.
    let consoleFrame = $state<{ openFind: () => Promise<void> } | null>(null);
    let consoleWrap = $state(false);
    // Height of the frosted header (and skip streak) floating over the console.
    let chromeHeight = $state(0);
    let consoleMaximized = $state(false);

    let onToggleUsage = $derived(fetchUsage ? () => (usageOpen = !usageOpen) : undefined);

    // A run with a chat opens on it, unless a search or a link leads to a line of
    // its log. What is picked by hand holds until another run is opened.
    let picked = $state<{ runId: string; view: "chat" | "log" } | undefined>();
    let view = $derived.by(() => {
        if (!chat || !run?.chatId) return undefined;
        if (picked?.runId === run.id) return picked.view;
        return highlightLine !== null || findSeed ? "log" : "chat";
    });

    let canDelete = $derived(!!run && !!onDelete && run.status === "ended");

    // Optimistic per-second clock so a live run's "Ran for" duration counts up
    // between SSE events. The interval only runs while the run is in-flight; it
    // is torn down as soon as the run ends (or the panel is destroyed).
    const durationTicker = new TickingNow(1000);
    $effect(() => {
        if (run?.status !== "running") return;
        return durationTicker.start();
    });
</script>

{#if run}
    {const status = $derived(runStatus(run))}
    {const config = $derived(RUN_STATUS_CONFIG[status])}
    {const DetailIcon = $derived(config.icon)}
    {const duration = $derived(
        runDuration(run, run.status === "running" ? durationTicker.now.getTime() : undefined),
    )}
    {const suffix = $derived(instanceSuffix(run.instanceIndex, getInstanceCount(run.taskName)))}
    {const isRunning = $derived(run.status === "running")}
    {const live = $derived(isRunning ? getLiveUsage(run.id) : undefined)}
    {const measured = $derived(live !== undefined || runUsageLabel(run) !== undefined)}
    <!-- A code is worth the ink only when it is news: `exit 0` restates
         "succeeded", while a non-zero code is the first thing to triage on. -->
    {const showCode = $derived(status === "failed")}
    {const verdict = $derived(RUN_VERDICTS[status])}
    {const alarm = $derived(config.alarm)}
    <!-- The panel: its outcome glows out of the card's left edge in the status
         colour, pulsing while the run is live. The header floats over the
         console as a frosted card and the log scrolls up under it, so the
         console starts below it (--rw-console-top). -->
    <div
        use:easeInFresh={run.id}
        class="status-glow relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden {isRunning
            ? 'glow-live'
            : ''}"
        style="--rw-glow: {config.tone}"
        style:--rw-console-top="{chromeHeight}px"
    >
        {#snippet actions(facts: Snippet | undefined)}
            <RunActions
                runId={run.id}
                taskName={run.taskName}
                {isRunning}
                {canDelete}
                {onRun}
                {onRunAgain}
                {onStop}
                {onDelete}
                {stopLabel}
                wrap={consoleWrap}
                onToggleWrap={() => (consoleWrap = !consoleWrap)}
                onExpand={() => (consoleMaximized = true)}
                onFind={searchLog ? () => void consoleFrame?.openFind() : undefined}
                {view}
                onView={(next) => (picked = { runId: run.id, view: next })}
                {facts}
            />
        {/snippet}
        <div
            bind:clientHeight={chromeHeight}
            class="pointer-events-none absolute inset-x-0 top-0 z-30 flex flex-col gap-2 p-2 pb-0 *:pointer-events-auto"
        >
            {#if headerLayout === "line"}
                <RunHeaderLine
                    {run}
                    {status}
                    {duration}
                    {suffix}
                    {live}
                    {usageOpen}
                    {onToggleUsage}
                    {onBack}
                    {actions}
                />
            {:else}
                <!-- Detailed header: a readout whose ink scales with how much went wrong.
             Every run states its outcome in one phrase over one quiet fact line;
             only a run worth triaging colours the phrase and tints the surface.
             Nothing here is a fixed slot, every fact renders only when it is
             true, so the header's height is itself a signal. -->
                <div
                    class="@container relative shrink-0 rounded-[3px] frost shadow-float"
                    style:--rw-frost-wash={alarm}
                >
                    <div class="pt-[18px] pr-[22px] pb-[16px] pl-[26px]">
                        <!-- The actions wrap onto their own row rather than squeeze the
                     readout below a legible width on a narrow panel. -->
                        <div class="flex flex-wrap items-start gap-x-3 gap-y-3">
                            {#if onBack}
                                <button
                                    type="button"
                                    onclick={() => onBack()}
                                    class="-mt-1 -ml-2 shrink-0 rounded-[3px] p-1.5 text-on-surface-muted hover:text-on-surface hover:bevel-neutral"
                                    title="Back to runs"
                                    aria-label="Back to runs"
                                >
                                    <ArrowLeft size={20} />
                                </button>
                            {/if}
                            <div class="min-w-60 flex-1">
                                <!-- Identity, but only where the page around the panel isn't
                         already saying it: the cross-task runs list needs the task
                         name, a task's own page already has it in the breadcrumb. -->
                                {#if showTaskName || suffix}
                                    <div
                                        class="mb-1.5 font-mono text-[11.5px] font-medium tracking-[0.06em] text-on-surface-muted"
                                    >
                                        {showTaskName
                                            ? `${run.taskName}${suffix}`
                                            : `instance ${suffix}`}
                                    </div>
                                {/if}

                                <!-- Verdict: the outcome as one sentence, and the only large
                         type in the panel. It is prose, so the phrase is sans and
                         only the tokens inside it, the duration, a failing exit,
                         are mono (DESIGN.md's mono-vs-sans rule). The glyph is bare
                         (no plate, no ring) so it reads as part of the sentence,
                         and it alone carries the outcome colour on a healthy run:
                         green words are ink spent on nothing being wrong. -->
                                <Tooltip content={config.description} position="right" wide>
                                    <h2
                                        class="flex flex-wrap items-center gap-x-2.5 text-[22px] @max-2xl:text-[18px] @max-xs:text-[16px]"
                                        data-testid="run-verdict"
                                        data-status={status}
                                    >
                                        <DetailIcon
                                            size={18}
                                            strokeWidth={2.25}
                                            class="shrink-0 {config.color} {isRunning
                                                ? 'animate-spin'
                                                : ''}"
                                        />
                                        <span
                                            class="font-sans font-semibold tracking-[-0.01em] {alarm
                                                ? config.color
                                                : 'text-on-surface'}"
                                        >
                                            {verdict.verb}
                                        </span>
                                        {#if verdict.timed && duration}
                                            <span
                                                class="font-mono text-[0.86em] font-medium text-on-surface tabular-nums"
                                                data-testid="run-duration"
                                            >
                                                {duration}
                                            </span>
                                        {/if}
                                        {#if showCode}
                                            <!-- Grouped with its own separator so a wrap can
                                     never leave the dot dangling at a line end. -->
                                            <span
                                                class="inline-flex items-center gap-x-2.5 font-mono text-[0.86em] font-medium tabular-nums"
                                            >
                                                <span
                                                    class="text-on-surface-faint"
                                                    aria-hidden="true"
                                                >
                                                    ·
                                                </span>
                                                <span
                                                    class="text-danger-surface"
                                                    data-testid="run-exit"
                                                >
                                                    {runExitLabel(run)}
                                                </span>
                                            </span>
                                        {/if}
                                    </h2>
                                </Tooltip>

                                <RunFacts {run} {live} {usageOpen} {onToggleUsage} />
                            </div>

                            {@render actions(undefined)}
                        </div>
                    </div>
                </div>
            {/if}

            {#if fetchUsage && usageOpen && measured}
                <RunUsage {run} {fetchUsage} />
            {/if}

            {#if run.streakId && fetchStreak && onOpenRun}
                <SkipStreak {run} {fetchStreak} {onOpenRun} />
            {/if}
        </div>

        {#if chat && view === "chat"}
            {@render chat(run, () => (picked = { runId: run.id, view: "log" }))}
        {:else}
            <RunConsoleFrame
                bind:this={consoleFrame}
                bind:wrap={consoleWrap}
                bind:maximized={consoleMaximized}
                {run}
                {suffix}
                {fetchLogs}
                {streamLogs}
                {fetchLineHistory}
                {searchLog}
                {findSeed}
                {highlightLine}
                {outputRedirect}
            />
        {/if}
    </div>
{:else if loading && !notFound}
    <!-- Loading: the panel's own frame (verdict header over the console) with
         placeholders where the run's facts go, so nothing jumps when it lands. -->
    <div
        class="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden"
        role="status"
        aria-label="Loading run"
    >
        <div class="absolute inset-x-2 top-2 z-30 rounded-[3px] frost shadow-float">
            <div class="pt-[18px] pr-[22px] pb-[16px] pl-[26px]">
                <div class="flex h-[33px] items-center gap-2.5">
                    <span class="size-[18px] animate-pulse rounded-full bg-outline-hover"></span>
                    <span class="h-[18px] w-40 animate-pulse rounded-[3px] bg-outline-hover"></span>
                </div>
                <div class="mt-2.5 flex h-[17px] items-center">
                    <span class="h-3 w-64 max-w-full animate-pulse rounded-[3px] bg-outline-hover"
                    ></span>
                </div>
            </div>
        </div>
        <div class="flex min-h-[300px] flex-1 flex-col overflow-hidden bg-[var(--rw-con-bg)]">
            <LogConsole fetchLogs={() => undefined} loading class="min-h-0 flex-1" />
        </div>
    </div>
{:else}
    <div
        class="flex min-w-0 flex-1 flex-col items-center justify-center gap-4 bg-surface-sunken/30"
    >
        <EmptyState
            title={notFound
                ? "Run not found"
                : (emptyTitle ?? (onRunTask ? "No runs yet" : "Select a run"))}
            description={notFound
                ? "This run doesn't exist. It may have been deleted by retention, or the link is wrong. Pick a run from the list to continue."
                : (emptyDescription ??
                  (onRunTask
                      ? "This task hasn't run yet. Trigger it to see its output here."
                      : "Pick a run from the list to view details and logs."))}
            icon={notFound ? SearchX : MousePointerClick}
        />
        {#if onRunTask && !notFound}
            <button
                type="button"
                onclick={() => onRunTask()}
                class="inline-flex cursor-pointer items-center gap-1.5 rounded-[3px] px-3 py-2 font-mono text-sm font-semibold text-primary bevel-primary bevel-strong hover:bevel-stronger active:translate-y-px"
            >
                <Play size={15} fill="currentColor" stroke="none" />
                Run task
            </button>
        {/if}
    </div>
{/if}

<style>
    /* Status glow: light leaking out of the card's left edge into the gap beside
       it. Two blurred layers, a tight bright one and a wide faint one, each
       pulled in by a negative spread so nothing shows on the other sides and
       no edge reads as a line. This rule owns box-shadow, so it carries on the
       page's own card lift (a `shadow-*` utility sets --tw-shadow). */
    .status-glow {
        box-shadow:
            -1px 0 6px -3px color-mix(in oklab, var(--rw-glow) 45%, transparent),
            -6px 0 18px -10px color-mix(in oklab, var(--rw-glow) 30%, transparent),
            var(--tw-shadow, 0 0 #0000);
    }

    /* Live run: the glow breathes. */
    .glow-live {
        animation: glow-live 1.9s ease-in-out infinite alternate;
    }
    @keyframes glow-live {
        to {
            box-shadow:
                -1px 0 8px -3px color-mix(in oklab, var(--rw-glow) 60%, transparent),
                -8px 0 24px -10px color-mix(in oklab, var(--rw-glow) 45%, transparent),
                var(--tw-shadow, 0 0 #0000);
        }
    }

    @media (prefers-reduced-motion: reduce) {
        .glow-live {
            animation: none;
        }
    }
</style>
