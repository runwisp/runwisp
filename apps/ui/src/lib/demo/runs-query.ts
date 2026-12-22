// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The daemon's run queries (internal/storage/run_list.go, query/runs.sql)
// re-done over an in-memory list for the browser demo.

import type { Run, RunActivity } from "@runwisp/common";
import { isRecord } from "#lib/utils/parse.ts";

export interface RunFilter {
    status: string | undefined;
    taskName: string | undefined;
    streakId: string | undefined;
    triggeredBy: string | undefined;
    createdAfter: string | undefined;
    createdBefore: string | undefined;
    exitCodeMin: number | undefined;
    exitCodeMax: number | undefined;
    retriesOnly: boolean;
    isFailure: boolean;
    search: string | undefined;
}

/** Reads a filter from query params or a JSON RunFilter body alike. */
export function parseFilter(get: (key: string) => unknown): RunFilter {
    const str = (key: string) => {
        const v = get(key);
        return typeof v === "string" && v !== "" ? v : undefined;
    };
    const num = (key: string) => {
        const v = get(key);
        const n = typeof v === "string" && v !== "" ? Number(v) : v;
        return typeof n === "number" && Number.isFinite(n) ? n : undefined;
    };
    const bool = (key: string) => get(key) === true || get(key) === "true";
    return {
        status: str("status"),
        taskName: str("taskName"),
        streakId: str("streakId"),
        triggeredBy: str("triggeredBy"),
        createdAfter: str("createdAfter"),
        createdBefore: str("createdBefore"),
        exitCodeMin: num("exitCodeMin"),
        exitCodeMax: num("exitCodeMax"),
        retriesOnly: bool("retriesOnly"),
        isFailure: bool("isFailure"),
        search: str("search")?.toLowerCase(),
    };
}

// A status token matches a run's phase or end reason; "failure" (or isFailure)
// matches any run marked as a failure. Any one match is enough.
function matchesStatus(run: Run, f: RunFilter): boolean {
    const tokens = (f.status ?? "")
        .split(",")
        .map((t) => t.trim())
        .filter(Boolean);
    const wantFailure = f.isFailure || tokens.includes("failure");
    if (tokens.length === 0 && !wantFailure) return true;
    return (
        tokens.includes(run.status) ||
        tokens.includes(run.endReason ?? "") ||
        (wantFailure && run.isFailure)
    );
}

const created = (run: Run) => Date.parse(run.createdAt);

const checks: ((run: Run, f: RunFilter) => boolean)[] = [
    matchesStatus,
    (r, f) => !f.taskName || r.taskName === f.taskName,
    (r, f) => !f.streakId || r.streakId === f.streakId,
    (r, f) => !f.triggeredBy || r.triggeredBy === f.triggeredBy,
    (r, f) => !f.createdAfter || created(r) >= Date.parse(f.createdAfter),
    (r, f) => !f.createdBefore || created(r) <= Date.parse(f.createdBefore),
    (r, f) => f.exitCodeMin === undefined || r.exitCode >= f.exitCodeMin,
    (r, f) => f.exitCodeMax === undefined || r.exitCode <= f.exitCodeMax,
    (r, f) => !f.retriesOnly || r.retryAttempt > 0,
    (r, f) =>
        !f.search ||
        r.taskName.toLowerCase().includes(f.search) ||
        r.id.toLowerCase().includes(f.search),
];

export function matchesFilter(run: Run, f: RunFilter): boolean {
    return checks.every((check) => check(run, f));
}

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
    exitCode: (r) => r.exitCode,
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
