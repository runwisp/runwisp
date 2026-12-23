// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Chat, ChatAnswer, ChatBlock, Run } from "@runwisp/common";
import { toast } from "@runwisp/ui";
import { makeRun } from "../../../../test/fixtures";

const { api, streams } = vi.hoisted(() => ({
    api: {
        getChat: vi.fn<(id: string) => Promise<Chat>>(),
        reply: vi.fn<(id: string, message: string) => Promise<Run>>(),
        answer: vi.fn<(id: string, blockId: string, answer: ChatAnswer) => Promise<Run>>(),
    },
    streams: new Array<{
        url: string;
        closed: boolean;
        emit: (type: string, data?: unknown) => void;
    }>(),
}));

vi.mock("#lib/api.ts", () => ({ runsApi: api }));
vi.mock("#lib/adapters/browser.ts", () => ({
    browserAuthEventSourceFactory: (url: string) => {
        const listeners = new Map<string, (event: { data: string }) => void>();
        const stream = {
            url,
            closed: false,
            emit: (type: string, data: unknown = {}) =>
                listeners.get(type)?.({ data: JSON.stringify(data) }),
        };
        streams.push(stream);
        return {
            readyState: 1,
            onopen: null,
            onerror: null,
            addEventListener: (type: string, listener: (event: { data: string }) => void) =>
                listeners.set(type, listener),
            close: () => (stream.closed = true),
        };
    },
}));

const { openChat } = await import("./chat-session.svelte");

const live = makeRun("r1", { status: "running" });
const ended = makeRun("r1");
const question: ChatBlock = {
    id: "q",
    kind: "tool",
    status: "waiting",
    startedAt: "2026-12-17T10:00:00.000Z",
};
const chat = (run: Run, blocks: ChatBlock[] = [], more: Partial<Chat> = {}): Chat => ({
    agent: "claude",
    turns: [{ run, blocks }],
    ...more,
});
const settle = () => vi.advanceTimersByTimeAsync(0);

// Sessions with something unsent outlive a test, so each one gets a chat of its own.
async function open(loaded: Chat) {
    api.getChat.mockResolvedValue(loaded);
    const id = crypto.randomUUID();
    const onTurn = vi.fn();
    const session = openChat(id, onTurn);
    await session.load("r1");
    return { id, session, onTurn };
}

beforeEach(() => {
    vi.useFakeTimers();
    vi.resetAllMocks();
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    streams.length = 0;
});
afterEach(() => {
    for (const t of toast.items) toast.remove(t.id);
    vi.useRealTimers();
});

describe("ChatSession", () => {
    it("follows a live turn's blocks and loads the chat again when it is done", async () => {
        const { session } = await open(chat(live));
        expect(session.working).toBe(true);
        expect(streams.map((s) => s.url)).toEqual(["/api/runs/r1/chat/stream"]);

        streams[0]?.emit("block", question);
        streams[0]?.emit("block", { id: "broken" });
        expect(session.turns[0]?.blocks).toEqual([question]);
        expect(session.question).toEqual(question);

        api.getChat.mockResolvedValue(chat(ended));
        streams[0]?.emit("done");
        await settle();
        expect(session.working).toBe(false);
        expect(session.info?.agent).toBe("claude");
        expect(streams.map((s) => s.closed)).toEqual([true]);
    });

    it("retries a chat that failed to load", async () => {
        api.getChat.mockRejectedValueOnce(new Error("offline")).mockResolvedValue(chat(ended));
        const session = openChat("failing", vi.fn());
        await session.load("r1");
        expect(session.error).toContain("offline");
        await vi.advanceTimersByTimeAsync(2000);
        expect(session.error).toBeUndefined();
        expect(session.turns).toHaveLength(1);
    });

    it("sends a message as a new turn", async () => {
        const { session, onTurn } = await open(chat(ended));
        const next = makeRun("r2", { status: "running" });
        api.reply.mockResolvedValue(next);
        await session.send();
        expect(api.reply).not.toHaveBeenCalled();

        session.draft = "  go on ";
        const sent = session.send();
        expect(session.sending).toBe(true);
        await sent;
        expect(api.reply).toHaveBeenCalledWith("r1", "go on");
        expect(session.last?.run).toEqual(next);
        expect(session.draft).toBe("");
        expect(onTurn).toHaveBeenCalledWith(next);
        expect(streams.at(-1)?.url).toBe("/api/runs/r2/chat/stream");
    });

    it("puts a message that wasn't sent back into the reply box", async () => {
        const { session } = await open(chat(ended));
        api.reply.mockRejectedValue(new Error("refused"));
        session.draft = "go on";
        await session.send();
        expect(session.draft).toBe("go on");
        expect(session.sending).toBe(false);
        expect(toast.items.map((t) => t.type)).toEqual(["error"]);
    });

    it("holds messages until the agent has finished its turn", async () => {
        const { session } = await open(chat(live));
        session.draft = "one";
        await session.send();
        session.draft = "two";
        await session.send();
        expect(session.held).toBe("one\n\ntwo");
        expect(api.reply).not.toHaveBeenCalled();

        api.reply.mockResolvedValue(makeRun("r2"));
        api.getChat.mockResolvedValue(chat(ended));
        streams[0]?.emit("done");
        await settle();
        expect(api.reply).toHaveBeenCalledWith("r1", "one\n\ntwo");
        expect(session.held).toBe("");
    });

    it.each([
        ["asks something", chat(ended, [question])],
        ["can't be replied to", chat(ended, [], { replyBlocked: "expired" })],
    ])("gives a held message back when the turn %s", async (_, after) => {
        const { session } = await open(chat(live));
        session.draft = "next";
        await session.send();
        api.getChat.mockResolvedValue(after);
        await session.load("r1");
        expect(session.held).toBe("");
        expect(session.draft).toBe("next");
        expect(api.reply).not.toHaveBeenCalled();
    });

    it("answers the open question, in the same run or a new one", async () => {
        const { session, onTurn } = await open(chat(ended, [question]));
        api.answer.mockResolvedValue(ended);
        await vi.advanceTimersByTimeAsync(500);
        await session.answer("allow");
        expect(api.answer).toHaveBeenCalledWith("r1", "q", "allow");
        expect(onTurn).not.toHaveBeenCalled();

        api.answer.mockResolvedValue(makeRun("r2"));
        await session.answer("deny");
        expect(onTurn).toHaveBeenCalledOnce();
        await session.answer("deny");
        expect(api.answer).toHaveBeenCalledTimes(2);
    });

    it("doesn't take a double click for an answer to the next question", async () => {
        const { session } = await open(chat(live, [question]));
        api.answer.mockResolvedValue(live);
        await vi.advanceTimersByTimeAsync(500);
        await session.answer("allow");
        streams[0]?.emit("block", { ...question, status: "running" });
        streams[0]?.emit("block", { ...question, id: "q2" });
        await session.answer("allow");
        expect(api.answer).toHaveBeenCalledOnce();

        await vi.advanceTimersByTimeAsync(500);
        await session.answer("allow");
        expect(api.answer).toHaveBeenLastCalledWith("r1", "q2", "allow");
    });

    it("takes in runs from the run list, but never an older state", async () => {
        const { session } = await open(chat(live));
        session.sync([makeRun("r1", { status: "pending" })]);
        expect(session.last?.run.status).toBe("running");
        session.sync([ended]);
        expect(session.last?.run.status).toBe("ended");

        session.sync([makeRun("r2"), ended]);
        await settle();
        expect(api.getChat).toHaveBeenLastCalledWith("r2");
    });

    it("keeps an unsent draft for the next time the chat is opened", async () => {
        const { id, session } = await open(chat(live));
        session.draft = "later";
        session.leave();
        expect(streams[0]?.closed).toBe(false);
        expect(openChat(id, vi.fn())).toBe(session);

        session.draft = "";
        session.leave();
        expect(streams[0]?.closed).toBe(true);
        expect(openChat(id, vi.fn())).not.toBe(session);
    });

    it("still sends a held message after the chat was left, then ends", async () => {
        const { id, session } = await open(chat(live));
        session.draft = "after you";
        await session.send();
        session.leave();

        api.reply.mockResolvedValue(makeRun("r2", { status: "running" }));
        api.getChat.mockResolvedValue(chat(ended));
        streams[0]?.emit("done");
        await settle();
        expect(api.reply).toHaveBeenCalledWith("r1", "after you");
        expect(streams.at(-1)?.closed).toBe(true);
        expect(openChat(id, vi.fn())).not.toBe(session);
    });
});
