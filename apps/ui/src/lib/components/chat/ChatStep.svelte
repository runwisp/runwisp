<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { ChevronRight } from "@lucide/svelte";
    import type { ChatBlock } from "@runwisp/common";
    import { CodeBlock, Spinner } from "@runwisp/ui";
    import { blockDuration } from "./chat-blocks";

    // One thing the agent did: a line that opens to what went in and came out.
    let { block, asks = false }: { block: ChatBlock; asks?: boolean } = $props();

    const thinking = $derived(block.kind === "thinking");
    const name = $derived(thinking ? "Thinking" : (block.tool ?? "Tool"));
    const summary = $derived((thinking ? block.text : block.input)?.split("\n")[0] ?? "");
    const note = $derived.by(() => {
        if (block.answer === "deny") return "denied";
        if (block.status === "waiting") return asks ? "asks for approval" : "no answer";
        if (block.status !== "failed") return undefined;
        return block.exitCode ? `exit ${String(block.exitCode)}` : "failed";
    });
</script>

<details class="group/step min-w-0">
    <summary
        class="flex cursor-pointer list-none items-center gap-2 rounded-[3px] px-2 py-1 font-mono text-xs leading-5 hover:bevel-neutral"
    >
        {#if block.status === "running"}
            <Spinner size={12} label="" class="shrink-0 text-info-surface" />
        {:else}
            <ChevronRight
                size={12}
                class="shrink-0 text-on-surface-faint group-open/step:rotate-90"
            />
        {/if}
        <span class="max-w-1/2 shrink-0 truncate font-semibold text-on-surface-muted" title={name}>
            {name}
        </span>
        <span class="min-w-0 flex-1 truncate text-on-surface-faint" title={summary}>{summary}</span>
        {#if note}
            <span class="shrink-0 {asks ? 'text-warning-soft-text' : 'text-danger-soft-text'}">
                {note}
            </span>
        {/if}
        <span class="shrink-0 text-on-surface-faint tabular-nums">
            {blockDuration(block) ?? ""}
        </span>
    </summary>
    <div class="space-y-2 py-2 pr-2 pl-7">
        {#if thinking}
            <p class="text-sm whitespace-pre-wrap text-on-surface-muted">{block.text}</p>
        {:else}
            {#if block.input}
                <CodeBlock code={block.input} size="sm" class="max-h-80 overflow-y-auto" />
            {/if}
            {#if block.output}
                <CodeBlock
                    code={block.output}
                    size="sm"
                    variant="surface"
                    class="max-h-80 overflow-y-auto"
                />
            {/if}
        {/if}
    </div>
</details>
