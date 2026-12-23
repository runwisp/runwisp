<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { SendHorizontal } from "@lucide/svelte";
    import { Button, CodeBlock, formatTimeHM } from "@runwisp/ui";
    import type { ChatSession } from "./chat-session.svelte";

    // The bar under a chat: the agent's question while it has one, else the
    // reply box, else why there is none.
    let { session, agent, readOnly }: { session: ChatSession; agent: string; readOnly: boolean } =
        $props();

    const ASK_WAIT_MS = 5 * 60_000;

    const question = $derived(session.question);
    const waitsUntil = $derived.by(() => {
        const since = session.last?.run.waitingSince;
        return since ? formatTimeHM(new Date(Date.parse(since) + ASK_WAIT_MS)) : undefined;
    });
    const blocked = $derived(
        readOnly ? "You're signed in read-only, so you can't reply." : session.info?.replyBlocked,
    );

    function onkeydown(event: KeyboardEvent) {
        // Enter also confirms an input method's suggestion, and on a touch
        // keyboard it is the only way to a new line.
        if (event.key !== "Enter" || event.shiftKey || event.isComposing) return;
        if (matchMedia("(pointer: coarse)").matches) return;
        event.preventDefault();
        void session.send();
    }
</script>

<div class="mx-auto max-w-[49rem] rounded-[3px] frost p-2.5 shadow-float">
    {#if blocked}
        <p class="px-1.5 py-1 text-sm text-on-surface-muted">{blocked}</p>
    {:else if question}
        <div class="space-y-2.5 p-1" role="group" aria-label="{agent} asks for approval">
            <p class="text-sm text-on-surface">
                {agent} asks to use
                <span class="font-mono font-semibold">{question.tool}</span>
                <span class="text-on-surface-muted">
                    {waitsUntil
                        ? `· waits until ${waitsUntil}, then stops`
                        : "· it stopped waiting; your answer makes it go on"}
                </span>
            </p>
            <CodeBlock code={question.input ?? ""} size="sm" class="max-h-60 overflow-y-auto" />
            {#if question.output}
                <!-- What an edit would change: the path alone says nothing. -->
                <CodeBlock
                    code={question.output}
                    size="sm"
                    variant="surface"
                    class="max-h-60 overflow-y-auto"
                />
            {/if}
            <div class="flex flex-wrap gap-2">
                <Button
                    variant="primary"
                    size="sm"
                    disabled={!session.canAnswer}
                    onclick={() => session.answer("allow")}
                >
                    Allow
                </Button>
                <Button
                    size="sm"
                    variant="secondary"
                    disabled={!session.canAnswer}
                    title="Don't ask again in this chat for exactly this"
                    onclick={() => session.answer("allow_in_chat")}
                >
                    Allow for this chat
                </Button>
                <Button
                    size="sm"
                    variant="danger"
                    disabled={!session.canAnswer}
                    onclick={() => session.answer("deny")}
                >
                    Deny
                </Button>
            </div>
        </div>
    {:else}
        {#if session.held}
            <div class="mb-2 flex items-baseline gap-2 px-1.5 text-sm">
                <span class="shrink-0 text-on-surface-faint">Sent when {agent} is done:</span>
                <span class="min-w-0 flex-1 truncate text-on-surface">{session.held}</span>
                <button
                    type="button"
                    class="shrink-0 font-mono text-xs text-on-surface-muted hover:text-primary"
                    onclick={() => {
                        session.unhold();
                    }}
                >
                    Edit
                </button>
            </div>
        {/if}
        <div class="flex items-end gap-2">
            <textarea
                bind:value={session.draft}
                {onkeydown}
                rows="1"
                placeholder="Reply to {agent}…"
                aria-label="Reply to {agent}"
                class="field-sizing-content max-h-52 min-h-9 w-full resize-none rounded-[3px] border-0 bg-transparent px-1.5 py-2 font-sans text-sm leading-5 text-on-surface placeholder:text-on-surface-faint focus:ring-0 focus:outline-none"
            ></textarea>
            <Button
                variant="primary"
                size="md"
                disabled={session.sending || !session.draft.trim()}
                onclick={() => session.send()}
                title="Enter sends, Shift+Enter starts a new line"
            >
                {#snippet icon()}<SendHorizontal size={15} />{/snippet}
                Send
            </Button>
        </div>
    {/if}
</div>
