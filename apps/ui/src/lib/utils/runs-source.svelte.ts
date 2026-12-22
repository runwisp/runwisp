// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { Run, Trigger } from "@runwisp/common";
import { displayStatus, TRIGGERS } from "@runwisp/common";
import {
    runPhaseOrder,
    exitCodeRange,
    runFilterParams,
    FAILURE_STATUS_TOKEN,
    RunMotion,
    type ExitCodeRange,
    type RunsListFilters,
} from "@runwisp/ui";
import { SvelteSet } from "svelte/reactivity";
import { runsApi } from "#lib/api.ts";

const PAGE_SIZE = 50;

export interface RunsSource {
    readonly items: Run[];
    readonly total: number;
    readonly loading: boolean;
    /** True once the first fetch has settled. Latches on; never resets. */
    readonly loaded: boolean;
    readonly error: Error | null;
    readonly filters: RunsListFilters | null;
    readonly done: boolean;
    setFilters(next: RunsListFilters): void;
    loadMore(): void;
    /**
     * Re-fetch the first page with the current filters, replacing the list. For
     * resyncing after a genuine SSE reconnect whose gap outlived the server's
     * replay buffer, it delivers true DB state, not a mask over live counts.
     */
    refresh(): void;
    upsert(run: Run): void;
    /**
     * Show a run fetched on its own (a deep link past the loaded pages) at the
     * end of the list. It already counts toward `total`, and the page that
     * holds it later takes it over instead of listing it twice.
     */
    reveal(run: Run): void;
    remove(runId: string): void;
    /**
     * Runs that arrived (in flight, via upsert(): a trigger or a scheduled
     * firing) or left (remove(), or a live update that no longer matches the
     * filters) moments ago. Drives the list animations; page fetches, filter
     * changes and pagination never mark anything.
     */
    readonly motion: RunMotion;
}

type RunsQuery = NonNullable<Parameters<typeof runsApi.getAll>[0]>;

// Two filter states that send the same query need no refetch.
function filtersEqual(a: RunsListFilters | null, b: RunsListFilters): boolean {
    if (!a) return false;
    return (
        a.sortDirection === b.sortDirection &&
        a.sortField === b.sortField &&
        JSON.stringify(runFilterParams(a)) === JSON.stringify(runFilterParams(b))
    );
}

// Narrow a free string to a known Trigger (or undefined) without a cast, the
// query param type is the trigger union, so a plain string won't assign.
function asTrigger(value: string | undefined): Trigger | undefined {
    return TRIGGERS.find((t) => t === value);
}

function buildQuery(offset: number, f: RunsListFilters): RunsQuery {
    const { triggeredBy, exitCodeMin, exitCodeMax, ...rest } = runFilterParams(f);
    // Consecutive skips come back as one row per streak, with skipStreak set.
    const params: RunsQuery = { limit: PAGE_SIZE, offset, collapseSkips: true, ...rest };
    if (f.sortDirection) params.sortDirection = f.sortDirection;
    if (f.sortField) params.sortField = f.sortField;
    const trigger = asTrigger(triggeredBy);
    if (trigger) params.triggeredBy = trigger;
    if (exitCodeMin !== undefined) params.exitCodeMin = String(exitCodeMin);
    if (exitCodeMax !== undefined) params.exitCodeMax = String(exitCodeMax);
    return params;
}

// Match a run's phase OR its end reason against the set, mirroring the server
// gate, so a "failed" filter matches an ended run. The failure sentinel resolves
// to the run's per-task `isFailure` classification, mirroring splitFailureToken +
// the SQL is_failure OR-branch on the server.
function matchesStatus(run: Run, statuses: string[]): boolean {
    if (statuses.length === 0) return true;
    if (statuses.includes(FAILURE_STATUS_TOKEN) && run.isFailure) return true;
    const display = displayStatus(run.status, run.endReason);
    return statuses.includes(display) || statuses.includes(run.status);
}

function matchesTimeRange(run: Run, after?: string, before?: string): boolean {
    const created = Date.parse(run.createdAt);
    if (after && created < Date.parse(after)) return false;
    if (before && created > Date.parse(before)) return false;
    return true;
}

// Exit-code gating mirrors the server's inclusive [min, max] range. In-flight
// runs carry exitCode 0, so a positive lower bound drops them, exactly as the
// server query would.
function matchesExitCode(run: Run, range: ExitCodeRange): boolean {
    if (range.min !== undefined && run.exitCode < range.min) return false;
    if (range.max !== undefined && run.exitCode > range.max) return false;
    return true;
}

function matchesSearch(run: Run, search: string): boolean {
    const query = search.trim().toLowerCase();
    if (!query) return true;
    return run.id.toLowerCase().includes(query) || run.taskName.toLowerCase().includes(query);
}

function matchesFilters(run: Run, f: RunsListFilters): boolean {
    if (f.taskName && run.taskName !== f.taskName) return false;
    if (!matchesStatus(run, f.statuses)) return false;
    if (!matchesTimeRange(run, f.createdAfter, f.createdBefore)) return false;
    if (f.triggeredBy && run.triggeredBy !== f.triggeredBy) return false;
    if (!matchesExitCode(run, exitCodeRange(f.exitCode))) return false;
    if (f.retriesOnly === true && run.retryAttempt <= 0) return false;
    return matchesSearch(run, f.search);
}

/** True when filters use the server default sort (createdAt DESC). */
function isCreatedAtDesc(f: RunsListFilters): boolean {
    return !f.sortField && f.sortDirection !== "asc";
}

/**
 * True when a new run sorts first: shortest-first puts it on top, since an
 * in-flight run counts as zero duration and ties break newest-first.
 */
function isShortestFirst(f: RunsListFilters): boolean {
    return f.sortField === "duration" && f.sortDirection === "asc";
}

export function createRunsSource(): RunsSource {
    let items = $state<Run[]>([]);
    let total = $state(0);
    let loading = $state(false);
    let loaded = $state(false);
    let error = $state<Error | null>(null);
    let currentFilters = $state<RunsListFilters | null>(null);
    let fetchToken = 0;
    const motion = new RunMotion();
    // Revealed runs not yet reached by a page fetch. They sit in `items` but
    // not at their server rank, so they're left out of the next page offset.
    const revealed = new SvelteSet<string>();

    function pagedCount(): number {
        return items.length - revealed.size;
    }

    const done = $derived(currentFilters !== null && items.length >= total);

    // A live upsert() or remove() can mutate `items` while a page request is in
    // flight, shifting every later run's true server-side rank, forward on an
    // insert, back on a removal. Either way the page fetched at `offset` no
    // longer lines up with what's already loaded: applying it directly would
    // re-deliver an already-loaded run (rank shifted forward) or silently skip
    // one (rank shifted back). `expectedLength` is the pre-fetch length; a
    // mismatch means drift occurred, so retry from the corrected offset
    // instead of guessing.
    function resolvePage(
        res: { runs: Run[]; total: number },
        replace: boolean,
        expectedLength: number,
    ): void {
        if (replace) {
            revealed.clear();
            items = res.runs;
        } else if (items.length !== expectedLength) {
            void fetchPage(pagedCount(), false);
            return;
        } else {
            const pageIds = res.runs.map((r) => r.id);
            const paged = items.filter((r) => !revealed.has(r.id));
            const pending = items.filter((r) => revealed.has(r.id) && !pageIds.includes(r.id));
            for (const id of pageIds) revealed.delete(id);
            items = [...paged, ...res.runs, ...pending];
        }
        total = res.total;
    }

    async function fetchPage(offset: number, replace: boolean): Promise<void> {
        if (!currentFilters) return;
        const f = currentFilters;
        const expectedLength = replace ? 0 : items.length;
        const token = ++fetchToken;
        loading = true;
        try {
            const res = await runsApi.getAll(buildQuery(offset, f));
            if (token !== fetchToken) return;
            resolvePage(res, replace, expectedLength);
            error = null;
        } catch (err) {
            if (token !== fetchToken) return;
            error = err instanceof Error ? err : new Error(String(err));
        } finally {
            if (token === fetchToken) {
                loading = false;
                loaded = true;
            }
        }
    }

    function setFilters(next: RunsListFilters): void {
        if (filtersEqual(currentFilters, next)) return;
        currentFilters = { ...next };
        motion.clear();
        revealed.clear();
        items = [];
        total = 0;
        void fetchPage(0, true);
    }

    function loadMore(): void {
        if (loading || !currentFilters) return;
        if (items.length >= total) return;
        void fetchPage(pagedCount(), false);
    }

    function refresh(): void {
        if (!currentFilters) return;
        void fetchPage(0, true);
    }

    function replaceExisting(idx: number, update: Run, f: RunsListFilters): void {
        const existing = items[idx];
        // An SSE run doesn't carry its streak's summary; keep the row's.
        const run =
            existing?.skipStreak && !update.skipStreak
                ? { ...update, skipStreak: existing.skipStreak }
                : update;
        // Never regress a run's status (e.g. the pending HTTP response from
        // trigger arriving after SSE already advanced the row to succeeded).
        if (existing && runPhaseOrder(run.status) < runPhaseOrder(existing.status)) {
            return;
        }
        const next = [...items];
        if (!matchesFilters(run, f)) {
            motion.markRemoved(run.id);
            revealed.delete(run.id);
            next.splice(idx, 1);
            items = next;
            if (total > 0) total -= 1;
            return;
        }
        next[idx] = run;
        items = next;
    }

    function insertNew(run: Run, f: RunsListFilters): void {
        if (!matchesFilters(run, f)) return;
        // Triggered and scheduled runs always arrive in flight. A terminal run
        // inserted here is a deep-link fetch or an undo restore, not news.
        if (run.status === "pending" || run.status === "running") motion.markArrived(run.id);
        if (isCreatedAtDesc(f)) {
            const ts = Date.parse(run.createdAt);
            const insertAt = items.findIndex((r) => Date.parse(r.createdAt) < ts);
            const next = [...items];
            if (insertAt === -1) next.push(run);
            else next.splice(insertAt, 0, run);
            items = next;
        } else if (isShortestFirst(f)) {
            items = [run, ...items];
        } else if (items.length >= total) {
            // Oldest-first or longest-first: a new run sorts last (the newest
            // overall, or zero duration so far). Only safe to append directly
            // once every earlier page is already loaded, otherwise it would
            // visually sit ahead of not-yet-loaded runs that belong before it.
            items = [...items, run];
        }
        total += 1;
    }

    function reveal(run: Run): void {
        const f = currentFilters;
        if (!f) return;
        if (items.some((r) => r.id === run.id)) {
            upsert(run);
            return;
        }
        if (!matchesFilters(run, f)) return;
        revealed.add(run.id);
        items = [...items, run];
    }

    // A skip that continues a streak already listed joins its row as the
    // newest member instead of getting its own. False when there's no such row.
    function mergeIntoStreak(run: Run, f: RunsListFilters): boolean {
        const streak = run.streakId;
        if (!streak || !matchesFilters(run, f)) return false;
        const gi = items.findIndex((r) => r.id !== run.id && r.streakId === streak);
        const group = items[gi];
        if (!group) return false;
        // Older than the row's newest member: the row already counts it.
        if (Date.parse(run.createdAt) < Date.parse(group.createdAt)) return true;
        const prior = group.skipStreak ?? {
            count: 1,
            firstAt: group.createdAt,
            lastAt: group.createdAt,
        };
        const merged: Run = {
            ...run,
            skipStreak: { count: prior.count + 1, firstAt: prior.firstAt, lastAt: run.createdAt },
        };
        const own = items.findIndex((r) => r.id === run.id);
        const at = own === -1 ? gi : Math.min(gi, own);
        const next = items.filter((r) => r.id !== run.id && r.id !== group.id);
        next.splice(at, 0, merged);
        // The run had a row of its own (it arrived before it was a skip).
        if (own !== -1 && total > 0) total -= 1;
        revealed.delete(run.id);
        items = next;
        return true;
    }

    function upsert(run: Run): void {
        const f = currentFilters;
        if (!f) return;
        if (mergeIntoStreak(run, f)) return;
        const idx = items.findIndex((r) => r.id === run.id);
        if (idx === -1) insertNew(run, f);
        else replaceExisting(idx, run, f);
    }

    function remove(runId: string): void {
        const idx = items.findIndex((r) => r.id === runId);
        // Only touch total when the run was actually present. The optimistic
        // remove and the server's run.deleted SSE echo both call this for the
        // same id; decrementing on the second (idx === -1) call would drift the
        // count below the true total and can prematurely mark the list "done".
        if (idx === -1) return;
        revealed.delete(runId);
        motion.markRemoved(runId);
        const next = [...items];
        next.splice(idx, 1);
        items = next;
        if (total > 0) total -= 1;
    }

    return {
        get items() {
            return items;
        },
        get total() {
            return total;
        },
        get loading() {
            return loading;
        },
        get loaded() {
            return loaded;
        },
        get error() {
            return error;
        },
        get filters() {
            return currentFilters;
        },
        get done() {
            return done;
        },
        setFilters,
        loadMore,
        refresh,
        upsert,
        reveal,
        remove,
        motion,
    };
}
