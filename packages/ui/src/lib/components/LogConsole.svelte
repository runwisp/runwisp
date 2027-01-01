<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { tick, untrack } from "svelte";
    import { ansiLineToHtml } from "../log-console/ansi.js";
    import AnsiLine from "../log-console/AnsiLine.svelte";
    import FrameHistoryBlock from "../log-console/FrameHistoryBlock.svelte";
    import LogConsoleFooter from "../log-console/LogConsoleFooter.svelte";
    import { FrameHistory } from "../log-console/frame-history.svelte.js";
    import { LogCache } from "../log-console/LogCache.svelte.js";
    import { LogFetcher } from "../log-console/LogFetcher.svelte.js";
    import { createHighlightScroll } from "../log-console/highlight-scroll.js";
    import type { FetchLogsFn, LogEvent } from "../log-console/types.js";
    import { followsEnd } from "../utils/follow.js";
    import type { LogFind } from "../log-console/log-find.svelte.js";
    import { LINE_HEIGHT as lineHeight, WrapLayout } from "../log-console/wrap-layout.svelte.js";
    import { outputRedirectHint } from "./dashboard/run-helpers.js";

    interface Props {
        fetchLogs?: FetchLogsFn;
        class?: string;
        // highlightLine, when set, scrolls the console so the given absolute
        // line number is visible and pulses a short-lived flash on that row.
        // The pulse is one-shot: changing the prop to a new line restarts the
        // animation; setting it to null clears immediately.
        highlightLine?: number | null;
        // fetchLineHistory resolves the prior whole-region frames a settled
        // progress bar / multi-line redraw passed through, for the given absolute
        // line number. When omitted, anchor lines render without the rewind
        // affordance.
        fetchLineHistory?: ((lineNum: number) => Promise<string[][]>) | undefined;
        // Text of the terminus marker drawn once a finished log's last line is
        // reached (default "end of output"). A stopped/timed-out run passes its
        // own wording so a short capture ends on an explicit reason, not a void.
        endLabel?: string;
        // "muted" (default) renders the terminus in the gutter grey; "warn"
        // tints it amber for runs that ended by intervention rather than naturally.
        endTone?: "muted" | "warn";
        // Message from the most recent fetchLogs failure (session expiry,
        // daemon restart mid-request, network blip, ...). Rendered as a small
        // banner above the log surface so a fetch failure never looks like a
        // run that simply produced no output. Null/undefined renders nothing;
        // the caller clears it once a subsequent fetch succeeds.
        error?: string | null;
        // The caller is still fetching this console's first output (e.g. the
        // run panel seeding its tail). Shows the loading state rather than
        // "No output yet" until that output arrives.
        loading?: boolean;
        // The caller knows this log can't be loaded right now (e.g. it lives on
        // a daemon that is offline). An empty console then says so instead of
        // "Waiting for logs...", which reads as a run that is still going.
        unavailable?: boolean;
        // Where the run's command sent its output (Task.outputRedirect), so a
        // finished run with an empty log says where it went instead of only
        // "The run ended without printing anything."
        outputRedirect?: string | undefined;
        // Replaces "The run ended without printing anything." for a run that
        // never had the chance to print.
        emptyText?: string | undefined;
        // Wrap long lines instead of horizontally scrolling them. When on, each
        // rendered row's height becomes a multiple of `lineHeight` (one per
        // wrapped visual row), so the virtualizer switches from the fixed-height
        // linear layout to a prefix-sum-of-row-counts layout. Off by default to
        // preserve the original horizontal-scroll behaviour for wide output.
        wrap?: boolean;
        // Open at the first line instead of following the tail (e.g. a run that
        // had already finished when its page opened). Read once at mount.
        startAtTop?: boolean;
        // Find-in-log state from the console's find bar. When open, matches
        // are highlighted, the current one is revealed and tinted, and the
        // scrollbar gets a tick per match.
        find?: LogFind | undefined;
    }

    let {
        fetchLogs,
        class: className = "",
        highlightLine = null,
        fetchLineHistory,
        endLabel = "end of output",
        endTone = "muted",
        error = null,
        loading = false,
        unavailable = false,
        outputRedirect,
        emptyText,
        wrap = $bindable(false),
        startAtTop = false,
        find,
    }: Props = $props();

    let redirectHint = $derived(outputRedirectHint(outputRedirect));

    const frames = new FrameHistory(() => fetchLineHistory);

    let flashLine = $state<number | null>(null);
    let flashTimer: ReturnType<typeof setTimeout> | null = null;

    const cache = new LogCache();
    let fetcher: LogFetcher | null = $state(null);
    let containerEl: HTMLDivElement | null = $state(null);
    let rulerEl: HTMLSpanElement | null = $state(null);
    let surfaceEl: HTMLDivElement | null = $state(null);
    let scrollTop = $state(0);
    let containerHeight = $state(0);
    let containerWidth = $state(0);
    // Monospace character width in px, measured from a hidden ruler so the
    // horizontal scroll surface is sized without per-line DOM reflow.
    let charWidth = $state(8);
    // True while the viewport is pinned to the end of the log: new lines scroll
    // into view. Scrolling up from the bottom turns it off.
    let followTail = $state(untrack(() => !startAtTop));
    let isStreaming = $derived(!cache.finished && cache.totalLines > 0);

    const OVERSCAN = 50;
    const BLANK_LINES_AT_END = 3;
    const RULER_SAMPLE = "0".repeat(50);
    // Trailing slack past the last column so the widest line never sits flush
    // against the scroll edge.
    const SURFACE_PADDING = 16;

    let truncationBannerHeight = $derived(cache.firstAvailableLine > 0 ? lineHeight : 0);

    // Room above the log while the find bar floats over its top: the bar is
    // ~50px tall from the console's edge, so line 1 can scroll clear of it.
    const FIND_ROOM = 48;
    let findRoom = $derived(find?.open ? FIND_ROOM : 0);
    // Everything that sits above line 1 on the scroll surface.
    let topInset = $derived(findRoom + truncationBannerHeight);

    let gutterWidth = $derived(Math.max(4, String(cache.totalLines || 1).length) * 10 + 16);

    const layout = new WrapLayout(cache, {
        wrap: () => wrap,
        width: () => containerWidth,
        gutterWidth: () => gutterWidth,
        charWidth: () => charWidth,
    });

    // Line-text white-space model: wrapped lines break at the last column, also
    // mid-word, the way a terminal does. wrappedRows counts rows the same way, so
    // breaking at words instead would draw a line over the next one. Unwrapped
    // lines stay on one horizontal-scrolling row.
    let lineTextClass = $derived(
        wrap ? "[line-break:anywhere] whitespace-break-spaces" : "whitespace-pre",
    );

    // Convert a global line number to a pixel Y position. Lines below an open
    // history block are pushed down by the block's height (single expansion).
    function lineTop(lineNum: number): number {
        const base =
            topInset + (frames.line !== null && lineNum > frames.line ? frames.blockHeight : 0);
        return layout.rowsAbove(lineNum) * lineHeight + base;
    }

    function lineHeightPx(lineNum: number): number {
        return layout.rowCount(lineNum) * lineHeight;
    }

    // Scroll offset past the truncation banner, in rows.
    let scrollRows = $derived(Math.max(0, scrollTop - topInset) / lineHeight);

    let visibleStart = $derived(
        Math.max(
            cache.firstAvailableLine,
            cache.firstAvailableLine + layout.offsetAt(scrollRows) - OVERSCAN,
        ),
    );

    let visibleEnd = $derived(
        Math.max(
            cache.firstAvailableLine,
            Math.min(
                Math.max(0, cache.totalLines - 1),
                cache.firstAvailableLine +
                    layout.offsetEnd(
                        scrollRows,
                        scrollRows + containerHeight / lineHeight + OVERSCAN,
                    ),
            ),
        ),
    );

    // Live-region overlay rows, rendered in place below the committed lines.
    let overlayRows = $derived(cache.overlayRows);

    // Height of the log itself. The scroll surface is sized to it and floored
    // by CSS (`min-height: 100%` of the padded viewport), not by the measured
    // containerHeight: that one includes the top padding and can lag a
    // horizontal scrollbar, and either way a log that fits would scroll a few
    // pixels and following the tail would hide the padding above line 1.
    // Exposed as data-content-height so a page can tell when the whole log
    // fits without scrolling.
    let contentHeight = $derived.by(() => {
        const linesHeight = layout.totalRows * lineHeight + topInset;
        const overlayHeight = overlayRows.length * lineHeight;
        // Reserve a row for the streaming cursor only when it stands on its own
        // fresh line. With a live tail it rides the last overlay row (counted in
        // overlayHeight), so no extra row is needed.
        const streamingHeight = isStreaming && overlayRows.length === 0 ? lineHeight : 0;
        // A finished log gets an "end of output" sentinel where the streaming
        // indicator sits while live (mutually exclusive). It's drawn two rows
        // tall so the dashed rule has breathing room above the centred label.
        const sentinelHeight = cache.finished && cache.totalLines > 0 ? lineHeight * 2 : 0;
        const blankHeight = cache.totalLines > 0 ? BLANK_LINES_AT_END * lineHeight : 0;
        return (
            linesHeight +
            overlayHeight +
            streamingHeight +
            sentinelHeight +
            blankHeight +
            frames.blockHeight
        );
    });
    let totalHeight = $derived(Math.max(contentHeight, containerHeight));

    // Width of the virtual scroll surface: wide enough for the longest line
    // seen so far, never narrower than the viewport (so short logs show no
    // horizontal scrollbar). Wrapping pins the surface to the viewport, there
    // is no horizontal axis to scroll.
    let surfaceWidth = $derived(
        wrap
            ? containerWidth
            : Math.max(
                  containerWidth,
                  gutterWidth + cache.maxLineColumns * charWidth + SURFACE_PADDING,
              ),
    );

    let renderedLines = $derived.by(() => {
        const lines: Array<{ num: number; text: string | undefined; frameCount: number }> = [];
        const start = Math.max(cache.firstAvailableLine, visibleStart);
        const end = Math.min(cache.totalLines - 1, visibleEnd);

        for (let i = start; i <= end; i++) {
            lines.push({
                num: i,
                text: cache.lines.get(i),
                frameCount: cache.frameCounts.get(i) ?? 0,
            });
        }
        return lines;
    });

    // Anchors are clickable only when the parent supplied a history fetcher.
    let canExpand = $derived(fetchLineHistory !== undefined);

    // The fetcher serves on-demand scroll-up loads only; the parent seeds
    // the initial cache via onStream (typically a tail fetch) so the
    // viewport lands at the end of the log without racing the auto-scroll.
    $effect(() => {
        const fn = fetchLogs;
        fetcher = new LogFetcher(cache, fn, (min, max) => {
            layout.measureRange(min, max);
            if (followTail) requestAnimationFrame(keepAtBottom);
        });

        return () => {
            fetcher?.destroy();
        };
    });

    // Request missing data for the visible range (read-only w.r.t. cache).
    $effect(() => {
        const f = fetcher;
        if (f && cache.totalLines > 0) {
            f.pruneQueue(visibleStart, visibleEnd);
            untrack(() => {
                f.maybeRequestMissing(visibleStart, visibleEnd);
            });
        }
    });

    // Prune stale cache entries, separate from reads to avoid a read-write cycle on SvelteMap.
    $effect(() => {
        const vs = visibleStart;
        const ve = visibleEnd;
        untrack(() => cache.prune(vs, ve));
    });

    let prevTailRows = 0; // plain variable, intentionally non-reactive

    $effect(() => {
        // Track committed lines AND live overlay rows so an animating region at
        // the tail keeps a bottom-anchored viewport pinned to the bottom.
        const currentTail = cache.totalLines + overlayRows.length;
        if (currentTail !== prevTailRows && followTail) requestAnimationFrame(keepAtBottom);
        prevTailRows = currentTail;
    });

    // A log that fits on screen never fires a scroll event, so a console
    // mounted with startAtTop would keep followTail off and offer a no-op
    // Scroll to bottom. Re-check whenever the content or viewport height
    // changes: once everything fits, it follows the tail.
    $effect(() => {
        if (!containerEl || containerHeight <= 0 || contentHeight <= 0) return;
        const el = containerEl;
        untrack(() => {
            if (cache.totalLines > 0 && el.scrollHeight - el.clientHeight < lineHeight * 2) {
                followTail = true;
            }
        });
    });

    function onScroll(e: Event & { currentTarget: EventTarget & HTMLDivElement }) {
        const target = e.currentTarget;
        followTail = followsEnd(target, scrollTop, followTail, lineHeight * 2);
        scrollTop = target.scrollTop;

        const line = cache.firstAvailableLine + layout.offsetAt(scrollRows);
        anchor = { line, offset: Math.min(scrollTop - lineTop(line), lineHeight - 1) };
    }

    // The line at the top of the viewport, plain on purpose: it is only read
    // when the line heights change.
    let anchor: { line: number; offset: number } | null = null;

    // Turning wrapping on or off, or a resize that wraps lines elsewhere, moves
    // every line. Keep the reader where they were, once the new heights are in
    // the DOM: until then the browser would clamp the scroll position.
    $effect(() => {
        void layout.columns;
        void tick().then(() => {
            if (!containerEl) return;
            if (followTail) scrollToBottom();
            else if (anchor) containerEl.scrollTop = lineTop(anchor.line) + anchor.offset;
            scrollTop = containerEl.scrollTop;
        });
    });

    function scrollToBottom() {
        if (!containerEl) return;
        containerEl.scrollTop = containerEl.scrollHeight;
        // Measure the reader's next move from here, not from the last scroll event.
        scrollTop = containerEl.scrollTop;
    }

    // For a queued frame: the reader may have scrolled away since.
    function keepAtBottom() {
        if (followTail) scrollToBottom();
    }

    function enableAutoScroll() {
        followTail = true;
        scrollToBottom();
    }

    function onResize() {
        if (containerEl) {
            containerHeight = containerEl.clientHeight;
            containerWidth = containerEl.clientWidth;
            // Resync the reactive scroll position with the DOM. The browser
            // clamps scrollTop when the viewport grows (e.g. maximizing the
            // console), but no scroll event fires for that clamp, so without
            // this the virtualizer keeps a stale, too-large scrollTop and
            // renders an empty window until the first manual scroll.
            scrollTop = containerEl.scrollTop;
            if (followTail) scrollToBottom();
        }
        measureCharWidth();
    }

    // Measure one monospace column from the hidden ruler. Font, zoom, and
    // DPI changes all surface through the ResizeObserver, so this stays
    // accurate without polling.
    function measureCharWidth() {
        if (rulerEl && rulerEl.offsetWidth > 0) {
            charWidth = rulerEl.offsetWidth / RULER_SAMPLE.length;
        }
    }

    export function onStream(event: LogEvent) {
        const prevTotal = cache.totalLines;
        const merged = cache.applyEvent(event);
        if (merged.touched) layout.measureRange(merged.min, merged.max);

        if (cache.totalLines > prevTotal && followTail) requestAnimationFrame(keepAtBottom);

        if (fetcher) {
            fetcher.maybeRequestMissing(visibleStart, visibleEnd);
        }
    }

    export function reset() {
        cache.reset();
        frames.collapse();
        followTail = true;
        scrollTop = 0;
    }

    // Opening find adds room above the log and closing it takes the room
    // away; shift the scroll position by the same amount in the same frame,
    // so nothing on screen moves. The room is then there to scroll up into,
    // to read what the bar covers.
    let appliedRoom = untrack(() => findRoom);
    $effect(() => {
        const delta = findRoom - appliedRoom;
        appliedRoom = findRoom;
        if (!delta || !containerEl) return;
        const next = Math.max(0, untrack(() => scrollTop) + delta);
        containerEl.scrollTop = next;
        scrollTop = next;
    });

    // Centres `line` in the viewport and leaves follow mode. With
    // onlyIfOffscreen, a line already comfortably on screen stays put, so
    // stepping through nearby find matches doesn't jolt the view.
    function revealLine(line: number, opts: { smooth?: boolean; onlyIfOffscreen?: boolean } = {}) {
        if (!containerEl) return;
        const top = lineTop(line);
        if (
            opts.onlyIfOffscreen &&
            top >= scrollTop + findRoom + lineHeight &&
            top + lineHeightPx(line) <= scrollTop + containerHeight - lineHeight
        ) {
            return;
        }
        const targetY = top - containerHeight / 2 + lineHeight / 2;
        const clamped = Math.max(0, Math.min(targetY, totalHeight - containerHeight));
        containerEl.scrollTo({ top: clamped, behavior: opts.smooth ? "smooth" : "auto" });
        // Landing at the foot (or a log that fits on
        // screen) still follows, so the footer doesn't offer a no-op "Scroll
        // to bottom".
        followTail = totalHeight - containerHeight - clamped < lineHeight * 2;
    }

    // Search-hit deep-link: scroll the viewport so the highlighted line is
    // centred, once per highlightLine, and pulse a one-shot flash class for
    // ~1.5s. createHighlightScroll keeps later layout changes (new lines on a
    // live run, resizes) from pulling the view back to the hit.
    const syncHighlightScroll = createHighlightScroll({
        line: () => highlightLine,
        ready: (line) => containerEl !== null && containerHeight > 0 && line < cache.totalLines,
        reveal: (line) => {
            revealLine(line, { smooth: true });
            flashLine = line;
            if (flashTimer !== null) clearTimeout(flashTimer);
            flashTimer = setTimeout(() => {
                flashLine = null;
                flashTimer = null;
            }, 1500);
        },
        clear: () => {
            flashLine = null;
        },
    });
    $effect(syncHighlightScroll);

    // Find: the selected match, once per selection, as soon as the layout can
    // place it (a run that just opened may still be loading its tail).
    let findTarget = $derived(find?.open ? find.target : null);
    let currentMatch = $derived(findTarget?.line ?? null);
    let revealedFind: { line: number } | null = null;
    // The match whose text still has to be scrolled into view sideways; set on
    // reveal, consumed by the highlight pass once the row is rendered.
    let pendingSideReveal: number | null = null;
    $effect(() => {
        const t = findTarget;
        if (!t || t === revealedFind) return;
        if (!containerEl || containerHeight <= 0 || t.line >= cache.totalLines) return;
        revealedFind = t;
        untrack(() => {
            revealLine(t.line, { onlyIfOffscreen: true });
            pendingSideReveal = t.line;
        });
    });

    // Paint find matches inside the visible rows with the CSS Custom Highlight
    // API: ranges over the rendered text, no DOM changes, so ANSI colour spans
    // stay intact. Browsers without it still get the current-row tint.
    const canHighlight = typeof CSS !== "undefined" && "highlights" in CSS;
    $effect(() => {
        const finder = find?.open ? find.finder : null;
        const current = currentMatch;
        void renderedLines;
        if (!canHighlight || !surfaceEl || !finder || "error" in finder) return;
        const all: Range[] = [];
        const cur: Range[] = [];
        for (const el of surfaceEl.querySelectorAll<HTMLElement>("[data-find-line]")) {
            const isCurrent = Number(el.dataset.findLine) === current;
            for (const range of textRanges(el, finder.ranges(el.textContent))) {
                (isCurrent ? cur : all).push(range);
            }
        }
        CSS.highlights.set("rw-find", new Highlight(...all));
        CSS.highlights.set("rw-find-current", new Highlight(...cur));
        const first = cur[0];
        if (first && pendingSideReveal === current) {
            pendingSideReveal = null;
            if (!wrap) untrack(() => revealSideways(first));
        }
        return () => {
            CSS.highlights.delete("rw-find");
            CSS.highlights.delete("rw-find-current");
        };
    });

    // Maps [start, end) offsets in el's text onto DOM Ranges across its text nodes.
    function textRanges(el: HTMLElement, spans: Array<[number, number]>): Range[] {
        if (spans.length === 0) return [];
        const nodes: Array<{ node: Text; start: number }> = [];
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        let offset = 0;
        for (let n = walker.nextNode(); n; n = walker.nextNode()) {
            if (n instanceof Text) {
                nodes.push({ node: n, start: offset });
                offset += n.data.length;
            }
        }
        const ranges: Range[] = [];
        for (const [start, end] of spans) {
            // The last text node starting at or before each offset holds it.
            const a = nodes.findLast((t) => t.start <= start);
            const b = nodes.findLast((t) => t.start <= end);
            if (!a || !b) continue;
            const range = document.createRange();
            range.setStart(a.node, Math.min(start - a.start, a.node.data.length));
            range.setEnd(b.node, Math.min(end - b.start, b.node.data.length));
            ranges.push(range);
        }
        return ranges;
    }

    // Unwrapped long lines: scroll sideways so the current match is in view.
    function revealSideways(range: Range) {
        if (!containerEl) return;
        const box = containerEl.getBoundingClientRect();
        const rect = range.getBoundingClientRect();
        const left = box.left + gutterWidth;
        if (rect.left < left || rect.right > box.right) {
            containerEl.scrollLeft += rect.left - left - (box.width - gutterWidth) / 3;
        }
    }

    // Scrollbar ticks: one per match, at its share of the scroll height,
    // merged when they'd land on the same 2px of track.
    let findTicks = $derived.by(() => {
        if (!find?.open || totalHeight <= 0 || containerHeight <= 0) return [];
        // Matches are ascending, so equal slots are always adjacent.
        const ticks: Array<{ pct: number; current: boolean }> = [];
        let lastSlot = -1;
        for (const n of find.matches) {
            const pct = (lineTop(n) / totalHeight) * 100;
            const slot = Math.round((pct * containerHeight) / 200);
            if (n === currentMatch || slot !== lastSlot) {
                lastSlot = slot;
                ticks.push({ pct, current: n === currentMatch });
            }
        }
        return ticks;
    });

    $effect(() => {
        if (!containerEl) return;
        containerHeight = containerEl.clientHeight;
        containerWidth = containerEl.clientWidth;
        measureCharWidth();

        const resizeObserver = new ResizeObserver(() => {
            onResize();
        });
        resizeObserver.observe(containerEl);

        return () => {
            resizeObserver.disconnect();
        };
    });
</script>

{#snippet gutter(mark: string | number, tone: string)}
    <div
        class="sticky left-0 z-10 flex-shrink-0 bg-[var(--rw-con-bg)] pr-3 text-right {tone} select-none"
        style="width: {gutterWidth}px;"
    >
        {mark}
    </div>
{/snippet}

<div
    class="log-console relative flex h-full w-full flex-col overflow-hidden bg-[var(--rw-con-bg)] font-mono text-[12.5px] {className}"
>
    <!-- Hidden ruler: one monospace column is measured from this off-screen
         sample to size the horizontal scroll surface without per-line reflow. -->
    <span
        bind:this={rulerEl}
        aria-hidden="true"
        class="pointer-events-none absolute -top-[9999px] left-0 whitespace-pre select-none"
    >
        {RULER_SAMPLE}
    </span>

    <!-- --rw-console-top is the height of chrome a page floats over the console's
         top edge (the run header card): the log starts below it and scrolls up
         under it. Unset, the log starts at the edge. -->
    {#if error}
        <div
            class="mt-[var(--rw-console-top,0px)] flex shrink-0 items-center gap-2 border-b border-[var(--rw-con-line)] px-3.5 py-2 text-[11.5px]"
            style="color: var(--rw-con-bad); background-color: color-mix(in srgb, var(--rw-con-bad) 12%, transparent);"
        >
            Failed to load log: {error}
        </div>
    {/if}

    <div class="relative flex min-h-0 flex-1 flex-col">
        <div
            bind:this={containerEl}
            class="min-h-0 flex-1 overflow-auto pb-12 {error
                ? 'pt-2'
                : 'pt-[calc(var(--rw-console-top,0px)+8px)]'}"
            onscroll={onScroll}
            data-content-height={contentHeight}
        >
            <div
                bind:this={surfaceEl}
                class="relative"
                style="height: {contentHeight}px; min-height: calc(100% + {findRoom}px); width: {surfaceWidth}px; min-width: 100%;"
            >
                {#if cache.firstAvailableLine > 0}
                    <div
                        class="absolute right-0 left-0 flex items-center text-[var(--rw-con-warn)]"
                        style="top: {findRoom}px; height: {lineHeight}px; background-color: color-mix(in srgb, var(--rw-con-warn) 15%, transparent);"
                    >
                        <div
                            class="sticky left-0 z-10 flex-shrink-0 pr-3 text-right select-none"
                            style="width: {gutterWidth}px;"
                        ></div>
                        <div
                            class="sticky flex-shrink-0 pr-4 text-xs"
                            style="left: {gutterWidth}px;"
                        >
                            Log truncated: {cache.firstAvailableLine.toLocaleString()} earlier line{cache.firstAvailableLine ===
                            1
                                ? ""
                                : "s"} removed due to size limits
                        </div>
                    </div>
                {/if}

                {#each renderedLines as line (line.num)}
                    {const isAnchor = $derived(canExpand && line.frameCount > 0)}
                    <div
                        class="log-line absolute right-0 left-0 flex {wrap
                            ? 'items-start'
                            : 'items-center'} {flashLine === line.num
                            ? 'log-line--flash'
                            : ''} {currentMatch === line.num ? 'log-line--current' : ''}"
                        style="top: {lineTop(line.num)}px; height: {lineHeightPx(
                            line.num,
                        )}px; line-height: {lineHeight}px;"
                    >
                        <div
                            class="sticky left-0 z-10 flex flex-shrink-0 items-center justify-end gap-1 bg-[var(--rw-con-bg)] pr-3 text-right text-[var(--rw-con-gutter)] select-none"
                            style="width: {gutterWidth}px;"
                        >
                            {#if isAnchor}
                                <button
                                    type="button"
                                    class="frame-toggle {frames.line === line.num
                                        ? 'text-[var(--rw-con-accent)]'
                                        : 'text-[var(--rw-con-dim)] hover:text-[var(--rw-con-accent)]'}"
                                    title="{line.frameCount} earlier frame{line.frameCount === 1
                                        ? ''
                                        : 's'}, click to {frames.line === line.num
                                        ? 'hide'
                                        : 'rewind'}"
                                    aria-label="Toggle frame history for line {line.num + 1}"
                                    aria-expanded={frames.line === line.num}
                                    onclick={() => frames.toggle(line.num)}
                                >
                                    ↻
                                </button>
                            {/if}
                            {line.num + 1}
                        </div>
                        <div
                            class="min-w-0 flex-1 pr-4 text-[var(--rw-con-text)]"
                            data-find-line={line.num}
                        >
                            {#if line.text !== undefined}
                                <!-- eslint-disable-next-line svelte/no-at-html-tags -->
                                <span class={lineTextClass}>{@html ansiLineToHtml(line.text)}</span>
                            {:else}
                                <span class="text-[var(--rw-con-dim)] italic">Loading...</span>
                            {/if}
                        </div>
                    </div>
                {/each}

                {#if frames.line !== null}
                    <FrameHistoryBlock
                        history={frames}
                        top={lineTop(frames.line) + lineHeightPx(frames.line)}
                        {gutterWidth}
                    />
                {/if}

                {#each overlayRows as row, i (i)}
                    <div
                        class="log-line log-line--live absolute right-0 left-0 flex items-center"
                        style="top: {lineTop(cache.totalLines + i)}px; height: {lineHeight}px;"
                    >
                        {@render gutter("⋯", "text-[var(--rw-con-gutter)]")}
                        <!-- The cursor rides the end of the last live overlay row so a
                         still-being-appended line shows the caret inline, the way a
                         terminal parks it before the next byte arrives. -->
                        <div class="flex-1 pr-4 text-[var(--rw-con-text)]">
                            <AnsiLine
                                text={row}
                            />{#if !cache.finished && i === overlayRows.length - 1}<span
                                    class="stream-cursor"
                                    aria-hidden="true"
                                ></span>{/if}
                        </div>
                    </div>
                {/each}

                <!-- Streaming cursor on a fresh line: shown only when the last
                 committed line ended with a newline (no live tail). When output
                 is still being appended mid-line, the cursor rides the end of the
                 last overlay row instead (see the overlay loop above). -->
                {#if isStreaming && overlayRows.length === 0}
                    <div
                        class="streaming-indicator absolute right-0 left-0 flex items-center"
                        style="top: {lineTop(cache.totalLines)}px; height: {lineHeight}px;"
                    >
                        {@render gutter(cache.totalLines + 1, "text-[var(--rw-con-gutter)]")}
                        <div class="flex-1 pr-4">
                            <span class="stream-cursor" aria-hidden="true"></span>
                        </div>
                    </div>
                {/if}

                {#if cache.finished && cache.totalLines > 0}
                    <!-- Pinned to the visible width, not the scroll surface: one very
                     long line would otherwise centre the marker far off-screen. -->
                    <div
                        class="sentinel absolute right-0 left-0 select-none"
                        style="top: {lineTop(cache.totalLines)}px; height: {lineHeight * 2}px;"
                    >
                        <div
                            class="sticky left-0 flex justify-center px-4"
                            style:width={containerWidth ? `${String(containerWidth)}px` : "100%"}
                        >
                            <span
                                class="mt-[14px] border-t border-dashed pt-3 text-center text-[11px] tracking-wide {endTone ===
                                'warn'
                                    ? 'sentinel--warn'
                                    : 'sentinel--muted'}"
                            >
                                ── {endLabel} ──
                            </span>
                        </div>
                    </div>
                {/if}

                {#if cache.totalLines > 0}
                    {#each Array.from({ length: BLANK_LINES_AT_END }, (_, i) => i) as i (i)}
                        <div
                            class="absolute right-0 left-0 flex items-center"
                            style="top: {lineTop(
                                cache.finished
                                    ? cache.totalLines + 2 + i
                                    : cache.totalLines +
                                          overlayRows.length +
                                          (isStreaming && overlayRows.length === 0 ? 1 : 0) +
                                          i,
                            )}px; height: {lineHeight}px;"
                        >
                            {@render gutter("~", "opacity-0")}
                        </div>
                    {/each}
                {/if}

                {#if cache.totalLines === 0 && overlayRows.length === 0 && !loading && !fetcher?.isFetching}
                    <div
                        class="absolute inset-0 flex items-center justify-center text-[var(--rw-con-dim)]"
                    >
                        <div class="text-center">
                            {#if unavailable}
                                <div class="mb-1 text-lg">Log unavailable</div>
                                <div class="text-sm text-[var(--rw-con-gutter)]">
                                    It can't be loaded right now.
                                </div>
                            {:else if cache.finished}
                                <div class="mb-1 text-lg">No output</div>
                                <div class="text-sm text-[var(--rw-con-gutter)]">
                                    {emptyText ??
                                        redirectHint ??
                                        "The run ended without printing anything."}
                                </div>
                            {:else}
                                <div class="mb-1 text-lg">No output yet</div>
                                <div class="text-sm text-[var(--rw-con-gutter)]">
                                    Waiting for logs...
                                </div>
                            {/if}
                        </div>
                    </div>
                {/if}

                {#if cache.totalLines === 0 && (loading || fetcher?.isFetching)}
                    <div
                        class="absolute inset-0 flex items-center justify-center text-[var(--rw-con-dim)]"
                    >
                        <div class="flex items-center gap-2">
                            <span class="dot" style="animation-delay: 0ms;"></span>
                            <span class="dot" style="animation-delay: 150ms;"></span>
                            <span class="dot" style="animation-delay: 300ms;"></span>
                            <span class="ml-2">Loading logs...</span>
                        </div>
                    </div>
                {/if}
            </div>
        </div>

        {#if findTicks.length > 0}
            <div
                class="pointer-events-none absolute top-0 right-0 bottom-0 w-[10px]"
                aria-hidden="true"
            >
                {#each findTicks as tick (tick.pct)}
                    <div
                        class="find-tick {tick.current ? 'find-tick--current' : ''}"
                        style="top: {tick.pct}%;"
                    ></div>
                {/each}
            </div>
        {/if}

        <LogConsoleFooter
            {followTail}
            streaming={isStreaming}
            finished={cache.finished}
            fetching={fetcher?.isFetching ?? false}
            totalLines={cache.totalLines}
            totalBytes={cache.totalBytes}
            onFollow={enableAutoScroll}
        />
    </div>
</div>

<style>
    .log-console {
        tab-size: 8;
    }

    /* End-of-output marker: a centred label sitting under a dashed rule, the
       way the approved design closes a finished capture. */
    .sentinel--muted {
        color: var(--rw-con-gutter);
        border-top-color: var(--rw-con-gutter);
    }
    .sentinel--warn {
        color: var(--rw-con-warn);
        border-top-color: color-mix(in srgb, var(--rw-con-warn) 30%, transparent);
    }

    /* Subtle row hover, a faint wash of the console text colour. */
    .log-line:hover {
        background-color: color-mix(in srgb, var(--rw-con-text) 4%, transparent);
    }

    /* The selected find match: a steady tint, unlike the one-shot flash. */
    .log-line--current {
        background-color: color-mix(in srgb, var(--rw-con-warn) 14%, transparent);
    }

    :global(::highlight(rw-find)) {
        background-color: color-mix(in srgb, var(--rw-con-warn) 40%, transparent);
        color: inherit;
    }
    :global(::highlight(rw-find-current)) {
        background-color: var(--rw-con-warn);
        color: var(--rw-con-bg);
    }

    .find-tick {
        position: absolute;
        right: 1px;
        left: 1px;
        height: 2px;
        background-color: color-mix(in srgb, var(--rw-con-warn) 70%, transparent);
    }
    .find-tick--current {
        height: 3px;
        background-color: var(--rw-con-accent);
    }

    .log-line--flash {
        animation: log-line-flash 1.5s;
    }

    .frame-toggle {
        cursor: pointer;
        font-size: 0.85em;
        line-height: 1;
        background: transparent;
        border: none;
        padding: 0;
    }

    @keyframes log-line-flash {
        0% {
            background-color: color-mix(in srgb, var(--rw-con-warn) 45%, transparent);
        }
        100% {
            background-color: transparent;
        }
    }

    /* Blinking teal block caret shown while a run is actively streaming. One
       monospace cell wide so it reads as a terminal cursor parked at the write
       position, inline after a still-appending line, or alone on the next. */
    .stream-cursor {
        display: inline-block;
        width: 1ch;
        height: 1.1em;
        vertical-align: text-bottom;
        background-color: var(--rw-con-accent);
        animation: stream-cursor-blink 1.05s steps(2, start) infinite;
    }

    @keyframes stream-cursor-blink {
        0%,
        50% {
            opacity: 1;
        }
        50.01%,
        100% {
            opacity: 0;
        }
    }

    /* Reduced motion: keep the caret solid (still a clear "live" marker) rather
       than blinking. */
    @media (prefers-reduced-motion: reduce) {
        .stream-cursor {
            animation: none;
        }
    }

    .dot {
        display: inline-block;
        width: 4px;
        height: 4px;
        border-radius: 50%;
        background-color: currentColor;
        animation: dot-pulse 1s infinite;
    }

    @keyframes dot-pulse {
        0%,
        60%,
        100% {
            opacity: 0.3;
            transform: scale(0.8);
        }
        30% {
            opacity: 1;
            transform: scale(1);
        }
    }

    .log-console ::-webkit-scrollbar {
        width: 10px;
        height: 10px;
    }

    .log-console ::-webkit-scrollbar-track {
        background: transparent;
    }

    .log-console ::-webkit-scrollbar-thumb {
        background-color: var(--rw-con-gutter);
        border-radius: 5px;
        border: 2px solid transparent;
        background-clip: content-box;
    }

    .log-console ::-webkit-scrollbar-thumb:hover {
        background-color: var(--rw-con-dim);
        background-clip: content-box;
    }

    .log-console ::-webkit-scrollbar-corner {
        background: transparent;
    }
</style>
