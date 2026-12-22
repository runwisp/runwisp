// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { summarize, type UsageMetric } from "@runwisp/ui";

interface ResourceRow {
    name: string;
    cpu: readonly number[];
    memory: readonly number[];
}

export type ResourceSort = "average-memory" | { metric: UsageMetric; index: number };

function sortValue(row: ResourceRow, sort: ResourceSort): number {
    if (sort === "average-memory") return summarize(row.memory).average;
    return row[sort.metric][sort.index] ?? 0;
}

/** Visible resource rows, biggest user of what the reader is looking at first. */
export function sortResourceRows<T extends ResourceRow>(
    rows: readonly T[],
    sort: ResourceSort,
): T[] {
    return [...rows].sort((a, b) => {
        const difference = sortValue(b, sort) - sortValue(a, sort);
        return difference !== 0 ? difference : a.name.localeCompare(b.name);
    });
}
