<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { tick, untrack } from "svelte";
    import { Minimize2, Search, TextWrap } from "@lucide/svelte";
    import LogConsole from "../LogConsole.svelte";
    import LogFindBar from "../../log-console/LogFindBar.svelte";
    import { LogFind, type SearchLogFn } from "../../log-console/log-find.svelte.js";
    import { portal } from "../../actions/portal.js";
    import { isLogEvent, type LogEvent, type LogSlice } from "../../log-console/types.js";
    import { extractErrorMessage } from "../../utils/error.js";
    import { isTypingTarget } from "../../utils/typing-target.js";
    import { displayStatus, type Run } from "@runwisp/common";
    import { RUN_STATUS_CONFIG } from "./status-config.js";
    import { humanizeStatus } from "./run-filters.js";
    import { RUN_VERDICTS, runEndMarker, runNeverStarted } from "./run-helpers.js";
    import { ICON_BUTTON, ICON_BUTTON_ON } from "../button-styles.js";

    let {
        run,
        suffix,
        fetchLogs,
        streamLogs,
        fetchLineHistory,
        highlightLine,
        outputRedirect,
        searchLog,
        findSeed,
        wrap = $bindable(false),
        maximized = $bindable(false),
    }: {
        run: Run;
        /** The task's outputRedirect, explaining an empty log. */
        outputRedirect?: string | undefined;
        /** Instance suffix of a multi-instance service, shown in focus mode. */
        suffix: string;
        fetchLogs: (
            runId: string,
            from: number,
            to: number,
        ) => Promise<LogSlice | LogEvent | undefined> | LogSlice | LogEvent | undefined;
        streamLogs:
            | ((
                  runId: string,
                  onEvent: (event: LogEvent) => void,
                  initialState?: { fromLine: number },
              ) => () => void)
            | undefined;
        fetchLineHistory: ((runId: string, lineNum: number) => Promise<string[][]>) | undefined;
        highlightLine: number | null;
        /** Searches one run's log; enables the console's find bar when set. */
        searchLog?: SearchLogFn | undefined;
        /** A query to open the find bar with whenever a run is shown (e.g. the
         *  page's search across runs), so the reader lands on the hit. */
        findSeed?: string | undefined;
        /** Wrap long lines instead of scrolling them sideways. */
        wrap?: boolean;
        /** Console fills the viewport (focus mode). */
        maximized?: boolean;
    } = $props();

    const TAIL_LINES = 1000;

    let status = $derived(displayStatus(run.status, run.endReason));
    let config = $derived(RUN_STATUS_CONFIG[status]);
    let endMarker = $derived(runEndMarker(status));
    // A run that never ran has no output to miss, so say why it didn't run.
    let neverRanText = $derived.by(() => {
        if (runNeverStarted(run)) return "The process could not be started.";
        if (run.status !== "ended") return undefined;
        return run.startedAt && RUN_VERDICTS[status].timed ? undefined : config.description;
    });

    let logConsole = $state<{ onStream: (event: LogEvent) => void } | null>(null);

    // Find in this run's log. Lives outside the per-run console so the query
    // carries over to the next run and through maximize.
    const find = new LogFind((id, query) =>
        searchLog ? searchLog(id, query) : Promise.resolve({ items: [] }),
    );
    let findInput = $state<HTMLInputElement | null>(null);

    function feed(event: LogEvent) {
        if (logConsole) logConsole.onStream(event);
        find.ingest(event.lines);
    }

    export async function openFind() {
        find.open = true;
        await tick();
        findInput?.focus();
        findInput?.select();
    }

    // Search as the query, its options or the run change (debounced).
    $effect(() => {
        const id = runId;
        void find.query;
        void find.regex;
        void find.caseSensitive;
        if (!find.open) return;
        const timer = setTimeout(() => {
            untrack(() => {
                void find.search(id);
            });
        }, 150);
        return () => clearTimeout(timer);
    });

    // Opening a run while the page searches across runs: open find on the
    // same query so the reader lands on the match.
    $effect(() => {
        void runId;
        const seed = untrack(() => findSeed);
        if (seed && searchLog && untrack(() => !find.open)) {
            find.query = seed;
            find.open = true;
        }
    });

    // Message from the most recent seed-fetch failure (session expiry, daemon
    // restart mid-request, ...), surfaced to LogConsole instead of letting a
    // failed fetch render as an indistinguishable blank "no output" pane.
    let logFetchError = $state<string | null>(null);

    // Derive a stable scalar so the effect only re-runs when the id actually
    // changes, not on every run object reference swap from SSE array updates.
    let runId = $derived(run.id);

    // The run whose seed fetch has settled. Until it matches the shown run the
    // console says it's loading, not "No output yet".
    let seededRunId = $state<string | null>(null);

    // Fetches the batched tail page a run's console opens on (see the effect
    // below) and paints it into the console. Resolves the line the live
    // stream should resume from, or null when there's nothing left to stream
    // (the run already ended, or the caller cancelled while we were waiting).
    // A failed fetch still falls back to an SSE tail backfill from scratch,
    // it does not stop the console from live-tailing, but records the
    // failure so LogConsole can show it instead of looking like a quiet run.
    async function seedConsoleTail(
        id: string,
        isCancelled: () => boolean,
    ): Promise<{ fromLine: number } | null> {
        try {
            const seed = await fetchLogs(id, -TAIL_LINES, -1);
            if (isCancelled()) return null;
            if (!isLogEvent(seed)) return { fromLine: -TAIL_LINES };
            feed(seed);
            return seed.finished // ended run: nothing live to follow
                ? null
                : { fromLine: seed.sizeLines > 0 ? seed.sizeLines : -TAIL_LINES };
        } catch (err) {
            if (isCancelled()) return null;
            logFetchError = extractErrorMessage(err, "Failed to load logs");
            return { fromLine: -TAIL_LINES };
        }
    }

    $effect(() => {
        const id = runId;

        const stream = streamLogs;
        if (!stream) {
            seededRunId = id;
            return;
        }

        logFetchError = null;

        let cleanup: (() => void) | undefined;
        let cancelled = false;

        untrack(() => {
            void (async () => {
                // Paint the tail in one batched page so the console opens
                // already at the newest output, instead of replaying 1000
                // backfill lines over SSE and visibly scrolling down to reach
                // the end. The live stream then picks up after the seeded tail
                // (its disk backfill from that anchor closes the fetch↔stream
                // race, and the daemon dedupes anything already shown).
                const seeded = await seedConsoleTail(id, () => cancelled);
                if (cancelled) return;
                seededRunId = id;
                if (!seeded) return;
                cleanup = stream(id, feed, { fromLine: seeded.fromLine });
            })();
        });

        return () => {
            cancelled = true;
            if (cleanup) cleanup();
        };
    });

    // Maximize the console to a full-bleed overlay. The console wrapper is
    // never remounted, `maximizePortal` relocates the *live* node to <body>
    // (escaping any transformed/blurred ancestor that would otherwise trap a
    // position:fixed child) and moves it back on restore, so the SSE stream,
    // scroll position, and the {#key run.id} mount all survive the toggle.
    // Both toggles are bindable: inline, their buttons live in the run header.
    let toolbarHeight = $state(0);

    // Ctrl/Cmd+F, or `/` outside a text field, opens find: the console is
    // windowed, so the browser's own find can't see most of the log. Ctrl+F
    // pressed inside the find box falls through to the browser's find.
    function opensFind(event: KeyboardEvent): boolean {
        if (!searchLog || event.altKey) return false;
        const mod = event.metaKey || event.ctrlKey;
        if (mod && !event.shiftKey && event.key.toLowerCase() === "f") {
            return document.activeElement !== findInput;
        }
        return !mod && event.key === "/" && !isTypingTarget(event.target);
    }

    function handleKeydown(event: KeyboardEvent) {
        if (opensFind(event)) {
            event.preventDefault();
            void openFind();
            return;
        }
        if (event.key === "Escape" && maximized) {
            maximized = false;
            return;
        }
        // `F` toggles focus mode, the way a media player does, but never while
        // the operator is typing into a field (search box, etc.).
        if (
            (event.key === "f" || event.key === "F") &&
            !event.metaKey &&
            !event.ctrlKey &&
            !event.altKey
        ) {
            if (isTypingTarget(event.target)) return;
            event.preventDefault();
            maximized = !maximized;
        }
    }

    function maximizePortal(node: HTMLElement, active: boolean) {
        const anchor = document.createComment("maximized-console");
        function moveOut() {
            const parent = node.parentNode;
            if (parent && parent !== document.body) {
                parent.insertBefore(anchor, node);
                document.body.appendChild(node);
            }
        }
        function moveBack() {
            const parent = anchor.parentNode;
            if (parent) {
                parent.insertBefore(node, anchor);
                anchor.remove();
            }
        }
        if (active) moveOut();
        return {
            update(next: boolean) {
                if (next) moveOut();
                else moveBack();
            },
            destroy() {
                // Mirror the `portal` action: if still parked on <body>, remove
                // the node so Svelte's own teardown doesn't leak it there.
                if (node.parentNode === document.body) node.remove();
                anchor.remove();
            },
        };
    }
</script>

<svelte:window onkeydown={handleKeydown} />

<!-- Console hero, maximizes to a full-bleed overlay via portal -->
{#if maximized}
    <div
        use:portal
        class="console-backdrop fixed inset-0 z-40 scrim"
        onclick={() => (maximized = false)}
        role="presentation"
    ></div>
{/if}
<div
    use:maximizePortal={maximized}
    class={maximized
        ? "console-zoom fixed inset-3 z-50 flex flex-col overflow-hidden rounded-[3px] border border-[var(--rw-con-line)] bg-[var(--rw-con-bg)] shadow-lg sm:inset-6 dark:shadow-none"
        : "flex min-h-[300px] flex-1 flex-col overflow-hidden bg-[var(--rw-con-bg)]"}
    style:--rw-console-top={maximized ? `${String(toolbarHeight)}px` : undefined}
>
    {#if maximized}
        <!-- Focus-mode toolbar: which run fills the screen, and the view
             controls that inline live in the run header. It is the run
             header's frosted card floating over the log, which scrolls up
             under it (--rw-console-top on the frame). -->
        <div
            bind:clientHeight={toolbarHeight}
            class="pointer-events-none absolute inset-x-0 top-0 z-30 p-2 pb-0 *:pointer-events-auto"
        >
            <div
                class="flex h-[52px] items-center justify-between gap-3 rounded-[3px] frost pr-2 pl-[18px] shadow-float"
                style:--rw-frost-wash={config.alarm}
            >
                <span class="flex min-w-0 items-center gap-2.5 font-mono">
                    <span class="size-2 shrink-0 rounded-full {config.solidDot}"></span>
                    <span class="truncate text-sm font-semibold text-on-surface">
                        {run.taskName}{suffix}
                    </span>
                    <span class="shrink-0 text-xs font-medium {config.color}">
                        {humanizeStatus(status)}
                    </span>
                </span>
                <div class="flex shrink-0 items-center gap-0.5">
                    {#if searchLog}
                        <button
                            type="button"
                            onclick={() => (find.open ? find.close() : void openFind())}
                            class="{ICON_BUTTON} p-2 {find.open ? ICON_BUTTON_ON : ''}"
                            title="Find in this log · Ctrl+F"
                            aria-pressed={find.open}
                            aria-label="Find in this log"
                        >
                            <Search size={16} />
                        </button>
                    {/if}
                    <button
                        type="button"
                        onclick={() => (wrap = !wrap)}
                        class="{ICON_BUTTON} p-2 {wrap ? ICON_BUTTON_ON : ''}"
                        title={wrap ? "Unwrap lines" : "Wrap long lines"}
                        aria-pressed={wrap}
                        aria-label="Toggle line wrapping"
                    >
                        <TextWrap size={16} />
                    </button>
                    <button
                        type="button"
                        onclick={() => (maximized = false)}
                        class="{ICON_BUTTON} p-2"
                        title="Restore console · Esc"
                        aria-label="Restore console"
                    >
                        <Minimize2 size={16} />
                    </button>
                </div>
            </div>
        </div>
    {/if}
    <!-- The find bar floats over the log, so this is its positioning box. -->
    <div class="relative flex min-h-0 flex-1 flex-col">
        {#if find.open}
            <LogFindBar {find} bind:input={findInput} onClose={() => find.close()} />
        {/if}
        {#key run.id}
            <LogConsole
                {find}
                bind:this={logConsole}
                fetchLogs={(f: number, t: number) => fetchLogs(run.id, f, t)}
                fetchLineHistory={fetchLineHistory
                    ? (n: number) => fetchLineHistory(run.id, n)
                    : undefined}
                bind:wrap
                {outputRedirect}
                emptyText={neverRanText}
                class="min-h-0 flex-1"
                {highlightLine}
                endLabel={endMarker.label}
                endTone={endMarker.tone}
                error={logFetchError}
                loading={seededRunId !== run.id}
            />
        {/key}
    </div>
</div>

<style>
    /* Gentle fade for the maximize backdrop; disabled under reduced motion. */
    .console-backdrop {
        animation: console-backdrop-in 150ms;
    }
    @keyframes console-backdrop-in {
        from {
            opacity: 0;
        }
        to {
            opacity: 1;
        }
    }

    /* The console zooms up as it takes over the viewport. */
    .console-zoom {
        animation: console-zoom-in 260ms cubic-bezier(0.33, 0.05, 0.2, 1);
    }
    @keyframes console-zoom-in {
        from {
            opacity: 0.4;
            transform: scale(0.96);
        }
        to {
            opacity: 1;
            transform: none;
        }
    }

    @media (prefers-reduced-motion: reduce) {
        .console-backdrop,
        .console-zoom {
            animation: none;
        }
    }
</style>
