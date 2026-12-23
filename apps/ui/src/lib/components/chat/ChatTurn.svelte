<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { ChevronRight } from "@lucide/svelte";
    import type { ChatBlock, ChatTurn } from "@runwisp/common";
    import { Alert, CodeBlock, Spinner, formatTimeHM, formatFullDateTime } from "@runwisp/ui";
    import { blockDuration, foldLabel, layoutTurn } from "./chat-blocks";
    import ChatStep from "./ChatStep.svelte";
    import Markdown from "./Markdown.svelte";

    let {
        turn,
        agent,
        onShowLog,
        signInCommand,
        question,
    }: {
        turn: ChatTurn;
        agent: string;
        /** Opens the run's log: where the command's whole output is. */
        onShowLog: (() => void) | undefined;
        signInCommand: string | undefined;
        /** The block that waits for an answer, if the chat has one. */
        question: ChatBlock | undefined;
    } = $props();

    const ended = $derived(turn.run.status === "ended");
    const blocks = $derived(turn.blocks ?? []);
    const layout = $derived(layoutTurn(blocks, ended));
    const busy = $derived(blocks.some((b) => b.status === "running" || b.status === "waiting"));
    const ANSWERED = {
        allow: "Allowed it.",
        allow_in_chat: "Allowed it for this chat.",
        deny: "Said no.",
    };
    // The reply's words come from the run until its first block is in.
    const said = $derived(
        layout.prompt?.answer ? ANSWERED[layout.prompt.answer] : turn.run.message,
    );
    // Endings the blocks don't explain themselves.
    const ENDINGS: Record<string, string> = {
        stopped: "Stopped.",
        timeout: "Ran out of time.",
        crashed: "Cut off: the daemon was killed while the agent worked.",
        daemon_stopped: "Cut off: the daemon was stopped while the agent worked.",
    };
    const ending = $derived(turn.run.endReason && ENDINGS[turn.run.endReason]);
</script>

{#snippet step(block: ChatBlock)}
    {#if block.kind === "text"}
        <Markdown text={block.text ?? ""} />
    {:else if block.kind === "error"}
        <Alert variant="danger">{block.text}</Alert>
    {:else}
        <ChatStep {block} asks={block === question} />
    {/if}
{/snippet}

<section class="flex min-w-0 flex-col gap-3" data-testid="chat-turn" data-run={turn.run.id}>
    {#if layout.command}
        {const command = $derived(layout.command)}
        {const failed = $derived(command.status === "failed")}
        <button
            type="button"
            onclick={onShowLog}
            disabled={!onShowLog}
            title={onShowLog && "Open the log"}
            class="flex min-w-0 items-center gap-3 rounded-[3px] px-3 py-2 text-left font-mono text-xs leading-5 bevel-neutral enabled:hover:bevel-primary"
        >
            <span class="min-w-0 flex-1 truncate text-on-surface">
                <span class="text-on-surface-faint">$</span>
                {command.input}
            </span>
            <span
                class="shrink-0 tabular-nums {failed
                    ? 'text-danger-soft-text'
                    : 'text-on-surface-faint'}"
            >
                {command.exitCode === undefined
                    ? ""
                    : `exit ${String(command.exitCode)} · `}{blockDuration(command) ?? ""}
            </span>
        </button>
    {/if}

    {#if said !== undefined}
        <div class="ml-auto max-w-[85%] rounded-[3px] px-3.5 py-2.5 bevel-primary">
            <p
                class="mb-0.5 font-mono text-2xs text-on-surface-faint"
                title={formatFullDateTime(turn.run.createdAt)}
            >
                You · {formatTimeHM(turn.run.createdAt)}
            </p>
            <p class="text-sm wrap-anywhere whitespace-pre-wrap text-on-surface">
                {said}
            </p>
        </div>
    {:else if layout.prompt}
        <details class="group/prompt min-w-0">
            <summary
                class="flex cursor-pointer list-none items-center gap-2 rounded-[3px] px-2 py-1 text-sm hover:bevel-neutral"
            >
                <ChevronRight
                    size={12}
                    class="shrink-0 text-on-surface-faint group-open/prompt:rotate-90"
                />
                <span class="shrink-0 font-mono text-xs font-semibold text-on-surface-muted">
                    Prompt
                </span>
                <span class="min-w-0 truncate text-on-surface-muted group-open/prompt:invisible">
                    {layout.prompt.text}
                </span>
            </summary>
            <p
                class="py-2 pr-2 pl-7 text-sm wrap-anywhere whitespace-pre-wrap text-on-surface-muted"
            >
                {layout.prompt.input ?? layout.prompt.text}
            </p>
        </details>
    {/if}

    {#if layout.folded.length > 0}
        <details class="group/fold min-w-0">
            <summary
                class="inline-flex cursor-pointer list-none items-center gap-2 rounded-[3px] px-2 py-1 font-mono text-xs leading-5 text-on-surface-muted hover:bevel-neutral"
            >
                <ChevronRight
                    size={12}
                    class="shrink-0 text-on-surface-faint group-open/fold:rotate-90"
                />
                {foldLabel(layout.folded)}
            </summary>
            <div class="mt-1 ml-3.5 flex min-w-0 flex-col gap-1 border-l border-outline pl-2">
                {#each layout.folded as block (block.id)}
                    {@render step(block)}
                {/each}
            </div>
        </details>
    {/if}

    {#each layout.open as block (block.id)}
        {@render step(block)}
    {/each}

    {#if signInCommand}
        <div class="space-y-2 text-sm text-on-surface-muted">
            <p>Sign in on the machine RunWisp runs on, then reply here to go on:</p>
            <CodeBlock code={signInCommand} prompt="$" size="sm" />
        </div>
    {/if}

    {#if !ended && !busy}
        <p class="flex items-center gap-2 px-2 text-sm text-on-surface-muted">
            <Spinner size={12} label="" class="text-info-surface" />
            {agent} is working
        </p>
    {:else if ending}
        <p class="px-2 text-sm text-on-surface-muted">{ending}</p>
    {/if}
</section>
