// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { untrack } from "svelte";
import type { Run } from "@runwisp/common";
import { createRunActions } from "./run-actions";
import type { LiveRuns } from "./live-runs.svelte";

interface RunSelectionOptions {
    live: LiveRuns;
    /** The deep-linked run id from the URL, if any. */
    getInitialRunId: () => string | null;
    /** With no explicit pick, start on a running run before the newest. */
    preferRunning?: boolean;
    /** A run picked from outside the list (e.g. one just triggered). */
    getSelectRunId?: () => string | null;
    /** Called when a deep link or outside pick seeds the selection. */
    onSeeded: () => void;
    /** Reports explicit selections upward so the URL can mirror the run. */
    onSelectRun?: ((runId: string | null) => void) | undefined;
}

/**
 * Run selection shared by the /runs view and a task's page, plus the bulk run
 * actions (which drop a selection whose run was deleted). Seeds the selection
 * from the deep link and reports it upward, so it must be called during
 * component init (it registers effects).
 */
export function createRunSelection(opts: RunSelectionOptions) {
    const { source, deepLink } = opts.live;
    let userSelectedRunId = $state<string | null>(untrack(() => opts.getInitialRunId()));
    // The run the fallback landed on. It stays put while it's in the list, so a
    // run started elsewhere (a schedule, the CLI) doesn't yank the view to it;
    // only a run triggered here is picked, via getSelectRunId.
    let autoRunId = $state<string | null>(null);

    // The deep-linked run genuinely doesn't exist: its id is the current URL
    // selection, the fetch confirmed it missing, and it isn't in the list. Show
    // a "not found" panel rather than silently falling back to another run
    // while the URL still points at the dead id.
    const deepLinkMissing = $derived(
        deepLink.notFound &&
            userSelectedRunId !== null &&
            userSelectedRunId === opts.getInitialRunId() &&
            !source.items.some((r) => r.id === userSelectedRunId),
    );

    const deepLinkPending = $derived(
        source.items.length > 0 &&
            userSelectedRunId !== null &&
            userSelectedRunId === opts.getInitialRunId() &&
            deepLink.isPending(userSelectedRunId),
    );

    const selectedRunId = $derived.by(() => {
        const items = source.items;
        if (userSelectedRunId && items.some((r) => r.id === userSelectedRunId)) {
            return userSelectedRunId;
        }
        if (deepLinkMissing || deepLinkPending) return null;
        if (autoRunId && items.some((r) => r.id === autoRunId)) return autoRunId;
        if (opts.preferRunning === true) {
            const running = items.find((r) => r.status === "running");
            if (running) return running.id;
        }
        return items[0]?.id ?? null;
    });

    // Latch the fallback's pick. Not reported upward: the URL names explicit picks only.
    $effect(() => {
        if (!userSelectedRunId) autoRunId = selectedRunId;
    });

    const selectedRun = $derived(source.items.find((r) => r.id === selectedRunId));

    // Seed from the deep link (on load and on later URL changes) and from an
    // outside pick. These must stay before the report effect: on the first
    // flush effects run in declaration order, so the selection is seeded
    // before it is reported; otherwise the initial null would clobber the link.
    $effect(() => {
        const id = opts.getInitialRunId();
        if (!id) return;
        userSelectedRunId = id;
        opts.onSeeded();
    });

    $effect(() => {
        const id = opts.getSelectRunId?.();
        if (!id) return;
        userSelectedRunId = id;
        opts.onSeeded();
    });

    $effect(() => {
        opts.onSelectRun?.(userSelectedRunId);
    });

    const actions = createRunActions({
        getItems: () => source.items,
        onOptimisticRemove: (ids) => {
            for (const id of ids) source.remove(id);
        },
        onOptimisticRestore: (runs) => {
            for (const run of runs) source.upsert(run);
        },
        onRemoved: (ids) => {
            if (userSelectedRunId && ids.has(userSelectedRunId)) userSelectedRunId = null;
        },
    });

    return {
        ...actions,
        get userSelectedRunId() {
            return userSelectedRunId;
        },
        set userSelectedRunId(id: string | null) {
            userSelectedRunId = id;
        },
        get deepLinkMissing() {
            return deepLinkMissing;
        },
        get deepLinkPending() {
            return deepLinkPending;
        },
        get selectedRunId() {
            return selectedRunId;
        },
        get selectedRun() {
            return selectedRun;
        },
        /**
         * Selects a run that may not be in the list (one of a folded skip streak).
         * One the filters hide stays unselected rather than switching to another
         * run: a reply's turn still shows in the chat it continues.
         */
        open(run: Run): void {
            source.reveal(run);
            if (source.items.some((r) => r.id === run.id)) userSelectedRunId = run.id;
        },
    };
}
