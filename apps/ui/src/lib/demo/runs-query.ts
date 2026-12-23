// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The daemon's run queries (internal/storage/run_list.go, query/runs.sql)
// re-done over an in-memory list for the browser demo.

import type { Run, RunActivity } from "@runwisp/common";
import { isRecord } from "#lib/utils/parse.ts";
import { created, matchesFilter, parseFilter } from "#lib/utils/run-filter.ts";

/** Lists each streak of skipped runs once, as its newest run with skipStreak set. */
export function collapseSkips(runs: Run[]): Run[] {
    const streaks = new Map<string, Run[]>();
    for (const run of runs) {
        if (!run.streakId) continue;
        const key = `${run.taskName}/${run.streakId}`;
        streaks.set(key, [...(streaks.get(key) ?? []), run]);
    }
    const out: Run[] = [];
    for (const run of runs) {
        const members = run.streakId ? streaks.get(`${run.taskName}/${run.streakId}`) : undefined;
        if (!members) {
            out.push(run);
            continue;
        }
        const times = members.map(created);
        if (members.every((m) => m.id <= run.id)) {
            out.push({
                ...run,
                skipStreak: {
                    count: members.length,
                    firstAt: new Date(Math.min(...times)).toISOString(),
                    lastAt: new Date(Math.max(...times)).toISOString(),
                },
            });
        }
    }
    return out;
}

const duration = (r: Run) =>
    r.startedAt && r.endedAt ? Date.parse(r.endedAt) - Date.parse(r.startedAt) : 0;

const sortKeys: Record<string, (r: Run) => string | number> = {
    createdAt: created,
    startedAt: (r) => Date.parse(r.startedAt ?? r.createdAt),
    taskName: (r) => r.taskName,
    status: (r) => r.status,
    exitCode: (r) => r.exitCode ?? 0,
    duration,
};

export function sortRuns(runs: Run[], field: string, direction: string): Run[] {
    const key = sortKeys[field] ?? created;
    const sign = direction === "asc" ? 1 : -1;
    return [...runs].sort((a, b) => {
        const ka = key(a);
        const kb = key(b);
        if (ka === kb) return a.id < b.id ? 1 : -1;
        return ka < kb ? -sign : sign;
    });
}

/** GET /api/runs over runs, newest first unless params say otherwise. */
export function listRuns(runs: Run[], params: URLSearchParams): { items: Run[]; total: number } {
    let matched = runs.filter((r) =>
        matchesFilter(
            r,
            parseFilter((k) => params.get(k)),
        ),
    );
    if (params.get("collapseSkips") === "true") matched = collapseSkips(matched);
    const sorted = sortRuns(
        matched,
        params.get("sortField") ?? "createdAt",
        params.get("sortDirection") ?? "desc",
    );
    const positive = (key: string, fallback: number) => {
        const n = Number(params.get(key));
        return Number.isFinite(n) && n > 0 ? n : fallback;
    };
    const offset = positive("offset", 0);
    const limit = positive("limit", 50);
    return { items: sorted.slice(offset, offset + limit), total: sorted.length };
}

/** The runs a bulk action's RunSelector body picks. */
export function selectRuns(runs: Run[], selector: unknown): Run[] {
    if (!isRecord(selector)) return [];
    const ids = new Set(stringList(selector.ids));
    if (selector.matchAll !== true) return runs.filter((r) => ids.has(r.id));
    const body = isRecord(selector.filter) ? selector.filter : {};
    const filter = parseFilter((k) => body[k]);
    const except = new Set(stringList(selector.exceptIds));
    return runs.filter((r) => !except.has(r.id) && matchesFilter(r, filter));
}

function stringList(value: unknown): string[] {
    return Array.isArray(value)
        ? value.filter((v: unknown): v is string => typeof v === "string")
        : [];
}

// Missed runs never executed, so they count apart from failures.
// Replies to an agent chat are not runs of the task, so neither count has them.
const isTaskRun = (r: Run) => !r.message;
const isCountedFailure = (r: Run) => r.isFailure && r.endReason !== "missed";

export function runSummary(all: Run[]) {
    const runs = all.filter(isTaskRun);
    const failures = runs.filter(isCountedFailure);
    const lastFailure = failures
        .map((r) => r.endedAt ?? "")
        .sort((a, b) => a.localeCompare(b))
        .at(-1);
    return {
        total: runs.length,
        success: runs.filter((r) => r.endReason === "succeeded").length,
        failed: failures.length,
        missed: runs.filter((r) => r.endReason === "missed").length,
        ...(lastFailure ? { lastFailure } : {}),
    };
}

/** Runs per hour from `since`, by outcome. */
export function runActivity(runs: Run[], since: Date, hours: number): RunActivity {
    const start = since.getTime() - (since.getTime() % 60_000);
    const buckets = Array.from({ length: hours }, () => ({ succeeded: 0, failed: 0, other: 0 }));
    for (const run of runs.filter(isTaskRun)) {
        const bucket = buckets[Math.floor((created(run) - start) / 3_600_000)];
        if (!bucket) continue;
        if (run.endReason === "succeeded") bucket.succeeded++;
        else if (isCountedFailure(run)) bucket.failed++;
        else bucket.other++;
    }
    return { since: new Date(start).toISOString(), buckets };
}
