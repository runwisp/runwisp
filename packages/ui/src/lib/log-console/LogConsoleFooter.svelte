<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { formatBytes } from "../utils/format.js";

    let {
        followTail,
        streaming,
        finished,
        fetching,
        totalLines,
        totalBytes,
        onFollow,
    }: {
        followTail: boolean;
        streaming: boolean;
        finished: boolean;
        fetching: boolean;
        totalLines: number;
        totalBytes: number;
        onFollow: () => void;
    } = $props();
</script>

<!-- A frosted card floating over the bottom of the log (the console pads its
     scroller so the last line clears it). Its right end is the follow control:
     "Auto-scroll" while pinned to the tail of a live log, a "Scroll to bottom" button once
     the reader scrolls up. -->
<div
    class="absolute inset-x-2 bottom-2 z-10 flex items-center justify-between gap-3 rounded-[3px] frost py-1.5 pr-1.5 pl-3 text-[11px] tracking-wide text-[var(--rw-con-dim)] shadow-float"
>
    <div class="flex min-w-0 items-center gap-3">
        {#if streaming}
            <div class="flex items-center gap-1.5 text-[var(--rw-con-accent)]">
                <div class="h-1.5 w-1.5 animate-pulse rounded-full bg-[var(--rw-con-accent)]"></div>
                Streaming
            </div>
        {:else if finished}
            <span>Stream ended</span>
        {/if}
        {#if fetching}
            <span>Fetching...</span>
        {/if}
    </div>
    <div class="flex shrink-0 items-center gap-4 tabular-nums">
        <span>{totalLines.toLocaleString()} {totalLines === 1 ? "line" : "lines"}</span>
        {#if totalBytes > 0}
            <span>{formatBytes(totalBytes)}</span>
        {/if}
        {#if followTail && !finished}
            <span class="inline-flex h-6 items-center gap-1.5 pr-1.5 text-[var(--rw-con-ok)]">
                {@render arrow()}
                Auto-scroll
            </span>
        {:else if !followTail && totalLines > 0}
            <button
                type="button"
                class="inline-flex h-6 console-button items-center gap-1.5 px-2 console-button-on"
                onclick={onFollow}
            >
                {@render arrow()}
                Scroll to bottom
            </button>
        {/if}
    </div>
</div>

{#snippet arrow()}
    <svg
        class="h-3 w-3"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        stroke-width="2.2"
        stroke-linecap="round"
        stroke-linejoin="round"
        aria-hidden="true"
    >
        <line x1="12" y1="5" x2="12" y2="19" />
        <polyline points="6 13 12 19 18 13" />
    </svg>
{/snippet}
