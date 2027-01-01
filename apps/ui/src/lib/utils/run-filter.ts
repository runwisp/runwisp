// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The daemon's run filter (addFilter in internal/storage/run_list.go) for runs
// already in the browser: live updates and the demo.

import type { Run } from "@runwisp/common";

/** Reads a filter from query params or a JSON RunFilter body alike. */
export function parseFilter(get: (key: string) => unknown) {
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

type RunFilter = ReturnType<typeof parseFilter>;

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

// A run that hasn't ended has no exit code, so it matches no exit code filter.
function matchesExitCode(run: Run, f: RunFilter): boolean {
    const { exitCodeMin: min, exitCodeMax: max } = f;
    if (min === undefined && max === undefined) return true;
    return (
        run.exitCode !== undefined &&
        run.exitCode >= (min ?? -Infinity) &&
        run.exitCode <= (max ?? Infinity)
    );
}

export const created = (run: Run) => Date.parse(run.createdAt);

const checks: ((run: Run, f: RunFilter) => boolean)[] = [
    matchesStatus,
    (r, f) => !f.taskName || r.taskName === f.taskName,
    (r, f) => !f.streakId || r.streakId === f.streakId,
    (r, f) => !f.triggeredBy || r.triggeredBy === f.triggeredBy,
    (r, f) => !f.createdAfter || created(r) >= Date.parse(f.createdAfter),
    (r, f) => !f.createdBefore || created(r) <= Date.parse(f.createdBefore),
    matchesExitCode,
    (r, f) => !f.retriesOnly || r.retryAttempt > 0,
    (r, f) =>
        !f.search ||
        r.taskName.toLowerCase().includes(f.search) ||
        r.id.toLowerCase().includes(f.search),
];

/** Whether the server would list run under f. */
export function matchesFilter(run: Run, f: RunFilter): boolean {
    return checks.every((check) => check(run, f));
}
