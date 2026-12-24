// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { untrack } from "svelte";
import type { Run } from "@runwisp/common";

/**
 * Restores a deep-linked run (/runs/{runId}, /tasks/{name}/{runId}) that isn't
 * in the loaded list: fetches it once, upserts it when found, and latches
 * "not found" otherwise so a dead permalink shows a panel instead of quietly
 * selecting another run. Only the newest link's lookup may change state; an
 * older one finishing late is dropped.
 */
export class RunDeepLink {
    #notFound = $state(false);
    /** The link whose lookup finished while the list lacked it. */
    #settledId = $state<string | null>(null);
    #lookupId: string | null = null;
    readonly #fetchRun: (runId: string) => Promise<Run>;
    readonly #upsert: (run: Run) => void;

    constructor(fetchRun: (runId: string) => Promise<Run>, upsert: (run: Run) => void) {
        this.#fetchRun = fetchRun;
        this.#upsert = upsert;
    }

    /** The deep-linked run resolved to no run. */
    get notFound(): boolean {
        return this.#notFound;
    }

    /**
     * A link missing from the list isn't looked up yet, so callers show a
     * loading state. True from the render that lacks the run, not from the
     * effect after it: a stand-in run swapped out mid-render crashes Svelte.
     */
    isPending(runId: string): boolean {
        return this.#settledId !== runId;
    }

    /** Call from an $effect with the current link and the loaded runs. */
    resolve(runId: string | null, items: readonly Run[]): void {
        // An empty list is loading (a new filter), so look the link up again after it.
        if (!runId || items.length === 0 || items.some((r) => r.id === runId)) {
            this.#notFound = false;
            this.#settledId = null;
            this.#lookupId = null;
            return;
        }
        if (untrack(() => this.#settledId) === runId || this.#lookupId === runId) return;
        // A new id: clear a not-found latched by a previous dead link so it
        // doesn't flash "Run not found" for this (possibly valid) run.
        this.#notFound = false;
        this.#settledId = null;
        this.#lookupId = runId;
        void this.#lookup(runId);
    }

    async #lookup(runId: string): Promise<void> {
        let run: Run | undefined;
        try {
            run = await this.#fetchRun(runId);
        } catch {
            // Not found / not authorized is treated as missing.
        }
        if (this.#lookupId !== runId) return; // a newer link superseded this one
        this.#lookupId = null;
        this.#settledId = runId;
        if (run) this.#upsert(run);
        else this.#notFound = true;
    }
}
