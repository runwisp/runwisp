// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("#lib/api.ts", () => ({
    tasksApi: { searchLogs: vi.fn() },
}));

import { tasksApi } from "#lib/api.ts";
import { OutputSearch } from "./output-search.svelte";

const page = (runId: string, nextCursor?: string) => ({
    items: [{ runId, n: 3, stream: "stdout", text: `needle in ${runId}`, ts: 0 }],
    nextCursor,
});

beforeEach(() => {
    vi.resetAllMocks();
});

describe("OutputSearch", () => {
    it("follows the cursor to matches in older runs", async () => {
        vi.mocked(tasksApi.searchLogs)
            .mockResolvedValueOnce(page("new", "c1"))
            .mockResolvedValueOnce(page("old"));
        const search = new OutputSearch();
        await search.run("backup", " needle ");
        expect([...(search.matches?.keys() ?? [])]).toEqual(["new", "old"]);
        expect(tasksApi.searchLogs).toHaveBeenLastCalledWith(
            "backup",
            expect.objectContaining({ q: "needle", cursor: "c1", firstPerRun: true }),
        );
        expect(search.loading).toBe(false);
        expect(search.failed).toBe(false);
    });

    it("keeps the matches it has when a later page fails", async () => {
        vi.mocked(tasksApi.searchLogs)
            .mockResolvedValueOnce(page("new", "c1"))
            .mockRejectedValueOnce(new Error("offline"));
        const search = new OutputSearch();
        await search.run("backup", "needle");
        expect(search.failed).toBe(true);
        expect(search.loading).toBe(false);
        expect(search.matches?.size).toBe(1);
    });

    it("drops the pages of a superseded query", async () => {
        let answer: (value: ReturnType<typeof page>) => void = () => undefined;
        vi.mocked(tasksApi.searchLogs)
            .mockReturnValueOnce(
                new Promise((resolve) => {
                    answer = resolve;
                }),
            )
            .mockResolvedValueOnce(page("second"));
        const search = new OutputSearch();
        const first = search.run("backup", "one");
        await search.run("backup", "two");
        answer(page("first", "c1"));
        await first;
        expect([...(search.matches?.keys() ?? [])]).toEqual(["second"]);
        expect(tasksApi.searchLogs).toHaveBeenCalledTimes(2);
    });
});
