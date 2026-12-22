// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import type { ChatBlock, ChatTurn, Run } from "@runwisp/common";
import { blockDuration, foldLabel, layoutTurn, putBlock, safeHref } from "./chat-blocks";

const AT = "2026-12-17T10:00:00.000Z";

function block(id: string, kind: ChatBlock["kind"], more: Partial<ChatBlock> = {}): ChatBlock {
    return { id, kind, status: "done", startedAt: AT, ...more };
}

const run: Run = {
    id: "r1",
    taskName: "t",
    status: "running",
    isFailure: false,
    exitCode: 0,
    triggeredBy: "ui",
    createdAt: AT,
    retryAttempt: 0,
    instanceIndex: 0,
};
const ids = (blocks: ChatBlock[]) => blocks.map((b) => b.id);

describe("layoutTurn", () => {
    const blocks = [
        block("c", "command"),
        block("p", "prompt"),
        block("t1", "text"),
        block("s1", "tool"),
        block("t2", "text"),
    ];

    it("shows everything in order while the agent works", () => {
        const layout = layoutTurn(blocks, false);
        expect(layout.command?.id).toBe("c");
        expect(layout.prompt?.id).toBe("p");
        expect(ids(layout.folded)).toEqual([]);
        expect(ids(layout.open)).toEqual(["t1", "s1", "t2"]);
    });

    it("folds what came before the answer once the turn is over", () => {
        const layout = layoutTurn(blocks, true);
        expect(ids(layout.folded)).toEqual(["t1", "s1"]);
        expect(ids(layout.open)).toEqual(["t2"]);
    });

    it("keeps an error, and the steps of a turn without an answer, in sight", () => {
        expect(ids(layoutTurn([...blocks, block("e", "error")], true).open)).toEqual(["t2", "e"]);
        const cut = layoutTurn([block("s1", "tool"), block("e", "error")], true);
        expect(ids(cut.folded)).toEqual([]);
        expect(ids(cut.open)).toEqual(["s1", "e"]);
    });
});

describe("putBlock", () => {
    const turns: ChatTurn[] = [
        { run: { ...run, id: "r0" }, blocks: [block("a", "text")] },
        { run, blocks: null },
    ];

    it("adds a new block and replaces a known one, in its own turn only", () => {
        const added = putBlock(turns, "r1", block("a", "text", { text: "Hel" }));
        const grown = putBlock(added, "r1", block("a", "text", { text: "Hello" }));
        expect(grown[1]?.blocks?.map((b) => b.text)).toEqual(["Hello"]);
        expect(grown[0]).toBe(turns[0]);
    });
});

describe("labels", () => {
    it("says how many steps and how long", () => {
        const end = "2026-12-17T10:00:31.000Z";
        const tools = [block("1", "tool"), block("2", "tool", { endedAt: end })];
        expect(foldLabel(tools)).toBe("2 steps · 31s");
        expect(foldLabel([block("1", "tool")])).toBe("1 step");
        expect(foldLabel([block("1", "thinking")])).toBe("Thought");
    });

    it("has no duration before the end", () => {
        expect(blockDuration({ startedAt: AT })).toBeUndefined();
        expect(blockDuration({ startedAt: AT, endedAt: "2026-12-17T10:00:00.400Z" })).toBe("0.4s");
    });
});

describe("safeHref", () => {
    it("follows web and mail links only", () => {
        expect(safeHref("https://runwisp.com")).toBe("https://runwisp.com");
        expect(safeHref("mailto:a@b.c")).toBe("mailto:a@b.c");
        for (const bad of ["javascript:alert(1)", " javascript:alert(1)", "data:text/html,x", "/x"])
            expect(safeHref(bad)).toBeUndefined();
    });
});
