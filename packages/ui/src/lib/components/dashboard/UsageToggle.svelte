<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!-- What a run uses or used, opening its CPU and memory chart when there is one. -->
<script lang="ts">
    import { ChartLine } from "@lucide/svelte";

    let {
        text,
        live,
        open,
        onToggle,
    }: {
        text: string;
        live: boolean;
        open: boolean;
        onToggle: (() => void) | undefined;
    } = $props();

    let title = $derived(
        live
            ? "Live CPU (100% = the whole machine) and memory of the run's processes"
            : "CPU time and most memory the run's processes used",
    );
    let testid = $derived(live ? "run-live-usage" : "run-usage");
</script>

{#if onToggle}
    <button
        type="button"
        data-testid={testid}
        aria-expanded={open}
        onclick={() => onToggle()}
        title="{title}. {open ? 'Hide' : 'Show'} the chart."
        class="relative inline-flex cursor-pointer items-baseline gap-1 border-b border-dotted border-outline-hover text-on-surface-muted after:absolute after:inset-x-0 after:-inset-y-1.5 after:content-[''] hover:text-primary aria-expanded:text-primary"
    >
        <ChartLine size={11} class="self-center" />{text}
    </button>
{:else}
    <span data-testid={testid} class="text-on-surface-muted" {title}>{text}</span>
{/if}
