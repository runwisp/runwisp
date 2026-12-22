// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { ChatBlock, ChatTurn } from "@runwisp/common";
import { formatDuration } from "@runwisp/ui";

/** Puts a block into the turn of `runId`: in place of the one with its ID, else at the end. */
export function putBlock(turns: ChatTurn[], runId: string, block: ChatBlock): ChatTurn[] {
    return turns.map((turn) => {
        if (turn.run.id !== runId) return turn;
        const blocks = turn.blocks ?? [];
        const known = blocks.some((b) => b.id === block.id);
        return {
            ...turn,
            blocks: known ? blocks.map((b) => (b.id === block.id ? block : b)) : [...blocks, block],
        };
    });
}

export interface TurnLayout {
    command: ChatBlock | undefined;
    prompt: ChatBlock | undefined;
    /** What led to the answer, folded into one line once the turn has ended. */
    folded: ChatBlock[];
    /** Shown as they are. */
    open: ChatBlock[];
}

/**
 * How a turn reads: the answer first. While the agent works everything shows in
 * order; once it's done, all before its last text is how it got there. A turn
 * that ended without an answer keeps its steps, since they are all there is.
 */
export function layoutTurn(blocks: readonly ChatBlock[], ended: boolean): TurnLayout {
    const body = blocks.filter((b) => b.kind !== "command" && b.kind !== "prompt");
    const answer = ended ? body.findLastIndex((b) => b.kind === "text") : 0;
    const cut = Math.max(answer, 0);
    return {
        command: blocks.find((b) => b.kind === "command"),
        prompt: blocks.find((b) => b.kind === "prompt"),
        folded: body.slice(0, cut),
        open: body.slice(cut),
    };
}

/** "7 steps · 31s" */
export function foldLabel(blocks: readonly ChatBlock[]): string {
    const steps = blocks.filter((b) => b.kind === "tool").length;
    const label = steps === 1 ? "1 step" : `${String(steps)} steps`;
    const first = blocks[0];
    const took = first && blockDuration({ ...first, endedAt: blocks.at(-1)?.endedAt ?? "" });
    const what = steps === 0 ? "Thought" : label;
    return took ? `${what} · ${took}` : what;
}

/** How long a block took, or undefined while it isn't known. */
export function blockDuration(block: Pick<ChatBlock, "startedAt" | "endedAt">): string | undefined {
    const ms = Date.parse(block.endedAt ?? "") - Date.parse(block.startedAt);
    if (Number.isNaN(ms)) return undefined;
    return ms < 10_000 ? `${(Math.max(ms, 0) / 1000).toFixed(1)}s` : formatDuration(ms);
}

/** The question a person has to answer for the chat to go on, if there is one. */
export function openQuestion(turn: ChatTurn | undefined): ChatBlock | undefined {
    return turn?.blocks?.find((b) => b.status === "waiting");
}

const SAFE_LINK = /^(https?:|mailto:)/i;

/** A link target from agent output, or undefined when it isn't one to follow. */
export function safeHref(href: string): string | undefined {
    return SAFE_LINK.test(href) ? href : undefined;
}
