// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { RunOutputMatch } from "@runwisp/ui";
import { SvelteMap } from "svelte/reactivity";
import { tasksApi } from "#lib/api.ts";

/**
 * Finds the runs of a task whose output contains a text. The API answers in
 * pages from the newest run back, so `matches` grows while `loading`.
 */
export class OutputSearch {
    /** The trimmed query the matches are for. */
    query = $state("");
    /** Run id → its first matching line. Null until the first page is in. */
    matches = $state.raw<SvelteMap<string, RunOutputMatch> | null>(null);
    loading = $state(false);
    /** Older runs weren't searched; the matches found so far stay. */
    failed = $state(false);
    #seq = 0;

    async run(taskName: string, rawQuery: string): Promise<void> {
        const query = rawQuery.trim();
        const seq = ++this.#seq;
        this.query = query;
        this.matches = null;
        this.failed = false;
        this.loading = query !== "";
        if (!query) return;
        try {
            let cursor: string | undefined;
            do {
                const page = await tasksApi.searchLogs(taskName, {
                    q: query,
                    firstPerRun: true,
                    limit: 200,
                    ...(cursor ? { cursor } : {}),
                });
                if (seq !== this.#seq) return; // a newer query superseded this one
                this.matches ??= new SvelteMap();
                for (const hit of page.items) {
                    this.matches.set(hit.runId, { line: hit.n, text: hit.text });
                }
                cursor = page.nextCursor;
            } while (cursor);
        } catch {
            if (seq === this.#seq) this.failed = true;
        } finally {
            if (seq === this.#seq) this.loading = false;
        }
    }
}
