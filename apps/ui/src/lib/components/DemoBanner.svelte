<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { X } from "@lucide/svelte";
    import { DEMO } from "#lib/demo/index.ts";

    // Not remembered on purpose: every visit (and reload) shows it again.
    let dismissed = $state(false);
</script>

<!-- The static browser demo (VITE_DEMO) explains itself; never shown by a real daemon. -->
{#if DEMO && !dismissed}
    <div
        role="status"
        class="mx-2 mt-2 flex items-center gap-3 rounded-[3px] frost py-2 pr-2 pl-4 text-sm text-on-surface-muted shadow-card frost-raised group-has-[[data-testid=task-strip]]/main:m-0 group-has-[[data-testid=task-strip]]/main:rounded-none lg:mx-0"
    >
        <span class="flex-1">
            <span class="font-semibold text-on-surface">Demo:</span> sample runs and logs, kept in memory
            only and gone when you reload or close the tab. Click anything.
        </span>
        <a
            href="https://docs.runwisp.com/getting-started/quick-start/"
            class="shrink-0 rounded-[3px] px-2.5 py-1 font-mono font-semibold text-primary bevel-primary bevel-strong hover:bevel-stronger active:translate-y-px"
        >
            Install RunWisp →
        </a>
        <button
            type="button"
            aria-label="Dismiss"
            class="cursor-pointer rounded-[3px] p-1 hover:bevel-neutral"
            onclick={() => (dismissed = true)}
        >
            <X size={16} />
        </button>
    </div>
{/if}
