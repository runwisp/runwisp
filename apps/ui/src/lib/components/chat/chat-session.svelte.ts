// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { appUrl } from "#lib/base-path.ts";
import type { Chat, ChatAnswer, ChatBlock, ChatTurn, Run } from "@runwisp/common";
import { createLogger } from "@runwisp/common";
import { extractErrorMessage, runPhaseOrder, toast } from "@runwisp/ui";
import { runsApi } from "#lib/api.ts";
import { browserAuthEventSourceFactory } from "#lib/adapters/browser.ts";
import { getMessageEventData } from "#lib/utils/event-source.ts";
import { safeParseJSON } from "#lib/utils/parse.ts";
import { createReconnectingConnection } from "#lib/utils/sse-reconnect.ts";
import { z } from "#lib/zod.ts";
import { openQuestion, putBlock } from "./chat-blocks";

const logger = createLogger("Chat");

const RETRY_MS = 2000;

/**
 * How long a new question can't be answered, so that the second click of a
 * double click doesn't answer one that has only just replaced another.
 */
const ANSWER_DELAY_MS = 500;

const blockSchema: z.ZodType<ChatBlock> = z.object({
    id: z.string(),
    kind: z.enum(["command", "prompt", "text", "thinking", "tool", "error"]),
    status: z.enum(["running", "waiting", "done", "failed"]),
    startedAt: z.string(),
    endedAt: z.string().exactOptional(),
    text: z.string().exactOptional(),
    tool: z.string().exactOptional(),
    input: z.string().exactOptional(),
    output: z.string().exactOptional(),
    exitCode: z.number().exactOptional(),
    code: z.enum(["signed_out", "usage_limit", "not_installed", "expired"]).exactOptional(),
    call: z.string().exactOptional(),
    answer: z.enum(["allow", "allow_in_chat", "deny"]).exactOptional(),
});

/** Streams one turn's blocks, each whole whenever it changes, until `onDone`. */
function streamChat(
    runId: string,
    onBlock: (block: ChatBlock) => void,
    onDone: () => void,
): () => void {
    const path = appUrl(`/api/runs/${runId}/chat/stream`);
    const connection = createReconnectingConnection({
        resolve: () => ({ url: path, label: path }),
        createEventSource: browserAuthEventSourceFactory,
        logger,
        onCreated: (es) => {
            es.addEventListener("block", (event) => {
                const parsed = safeParseJSON(getMessageEventData(event) ?? "", blockSchema);
                if (parsed.success) onBlock(parsed.data);
                else logger.warn("Unreadable chat block", parsed.error);
            });
            es.addEventListener("done", () => {
                connection.dispose();
                onDone();
            });
        },
        onOpen: () => undefined,
        onError: () => undefined,
        shouldReconnect: () => true,
    });
    connection.connect();
    return () => {
        connection.dispose();
    };
}

/** The chats left with something written in them, which is neither lost nor sent yet. */
// eslint-disable-next-line svelte/prefer-svelte-reactivity -- nothing renders from it
const unsent = new Map<string, ChatSession>();

/**
 * Opens a chat, with what was written in it before. `onTurn` is called with the
 * run a reply or a late answer started.
 */
export function openChat(chatId: string, onTurn: (run: Run) => void): ChatSession {
    const session = unsent.get(chatId) ?? new ChatSession(chatId);
    unsent.delete(chatId);
    session.onTurn = onTurn;
    return session;
}

/**
 * One open chat: its turns, kept live, and what can be done in it. It may
 * outlive the component that opened it (see `leave`), so it derives nothing.
 */
export class ChatSession {
    /** Undefined once nobody looks at the chat any more. */
    onTurn: ((run: Run) => void) | undefined;

    #chat = $state.raw<Chat | undefined>();
    #error = $state<string | undefined>();
    #held = $state("");
    #sending = $state(false);
    #streamed: { runId: string; close: () => void } | undefined;
    #seq = 0;
    #closed = false;
    #asked: string | undefined;
    #answerable = $state(false);
    #answerTimer: ReturnType<typeof setTimeout> | undefined;

    /** What is typed but not sent. */
    draft = $state("");

    constructor(private readonly chatId: string) {}

    get turns(): ChatTurn[] {
        return this.#chat?.turns ?? [];
    }
    get last(): ChatTurn | undefined {
        return this.turns.at(-1);
    }
    get working(): boolean {
        return !!this.last && this.last.run.status !== "ended";
    }
    get question(): ChatBlock | undefined {
        return openQuestion(this.last);
    }

    /** The loaded chat, without its turns; undefined while loading. */
    get info(): Omit<Chat, "turns"> | undefined {
        return this.#chat;
    }
    get error(): string | undefined {
        return this.#error;
    }
    get sending(): boolean {
        return this.#sending;
    }
    get canAnswer(): boolean {
        return this.#answerable && !this.#sending;
    }
    /** A message that waits for the agent to finish its turn. */
    get held(): string {
        return this.#held;
    }

    async load(runId: string): Promise<void> {
        const seq = ++this.#seq;
        try {
            const chat = await runsApi.getChat(runId);
            if (seq !== this.#seq || this.#closed) return;
            this.#show(chat);
            this.#error = undefined;
        } catch (err) {
            if (seq !== this.#seq || this.#closed) return;
            this.#error = extractErrorMessage(err, "Failed to load chat");
            // Retried while there is nothing to show yet, or something to send.
            if (!this.#chat || this.#held || this.working) {
                setTimeout(() => {
                    if (seq === this.#seq && !this.#closed) void this.load(runId);
                }, RETRY_MS);
            }
            return;
        }
        this.#follow();
        this.#release();
    }

    /** Takes in the chat's runs as the run list knows them: a turn started elsewhere shows up here. */
    sync(runs: Run[]): void {
        const newest = this.last?.run.id;
        if (!newest) return;
        const started = runs.find((run) => run.id > newest);
        if (started) {
            void this.load(started.id);
            return;
        }
        this.#setTurns(
            this.turns.map((turn) => {
                const run = runs.find((r) => r.id === turn.run.id);
                if (!run || runPhaseOrder(run.status) < runPhaseOrder(turn.run.status)) return turn;
                return { ...turn, run };
            }),
        );
    }

    /** Sends the draft, or holds it until the agent has finished its turn. */
    async send(): Promise<void> {
        const message = this.draft.trim();
        if (!message || this.#sending) return;
        this.draft = "";
        if (this.working) this.#held = join(this.#held, message);
        else await this.#post(message);
    }

    /** Puts the held message back into the reply box. */
    unhold(): void {
        this.draft = join(this.#held, this.draft);
        this.#held = "";
    }

    async answer(answer: ChatAnswer): Promise<void> {
        const block = this.question;
        if (!block || !this.canAnswer) return;
        await this.#start((id) => runsApi.answer(id, block.id, answer), "Failed to answer");
    }

    /** Ends the session once what was written in it is sent: now, or later. */
    leave(): void {
        this.onTurn = undefined;
        if (this.#held || this.#sending || this.draft.trim()) unsent.set(this.chatId, this);
        else this.#close();
    }

    #close(): void {
        unsent.delete(this.chatId);
        this.#closed = true;
        this.#streamed?.close();
    }

    async #post(message: string): Promise<void> {
        const sent = await this.#start((id) => runsApi.reply(id, message), "Failed to send");
        if (!sent) this.draft = join(message, this.draft);
        else if (!this.onTurn) this.leave();
    }

    async #start(request: (runId: string) => Promise<Run>, failure: string): Promise<boolean> {
        const from = this.last?.run.id;
        if (!from) return false;
        this.#sending = true;
        try {
            const run = await request(from);
            if (run.id === from) return true;
            // The run list may have brought it in already.
            if (!this.turns.some((turn) => turn.run.id === run.id)) {
                this.#setTurns([...this.turns, { run, blocks: [] }]);
                this.#follow();
            }
            this.onTurn?.(run);
            return true;
        } catch (err) {
            toast.error(extractErrorMessage(err, failure));
            void this.load(from);
            return false;
        } finally {
            this.#sending = false;
        }
    }

    #setTurns(turns: ChatTurn[]): void {
        if (this.#chat) this.#show({ ...this.#chat, turns });
    }

    #show(chat: Chat): void {
        this.#chat = chat;
        const id = this.question?.id;
        if (id === this.#asked) return;
        this.#asked = id;
        this.#answerable = false;
        clearTimeout(this.#answerTimer);
        this.#answerTimer = setTimeout(() => (this.#answerable = true), ANSWER_DELAY_MS);
    }

    #follow(): void {
        const run = this.last?.run;
        if (!run || run.status === "ended" || this.#streamed?.runId === run.id) return;
        this.#streamed?.close();
        this.#streamed = {
            runId: run.id,
            close: streamChat(
                run.id,
                (block) => {
                    this.#setTurns(putBlock(this.turns, run.id, block));
                },
                // Once more from the server: how the turn ended, and whether a
                // reply is possible now.
                () => void this.load(run.id),
            ),
        };
    }

    /** Sends what was held, unless the turn ended in something to sort out first. */
    #release(): void {
        if (!this.#held || this.working) return;
        if (this.question || this.#chat?.replyBlocked) {
            this.unhold();
            return;
        }
        const message = this.#held;
        this.#held = "";
        void this.#post(message);
    }
}

function join(first: string, second: string): string {
    return [first, second].filter(Boolean).join("\n\n");
}
