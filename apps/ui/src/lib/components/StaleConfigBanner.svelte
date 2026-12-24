<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { TriangleAlert, X } from "@lucide/svelte";
    import { toast, extractErrorMessage } from "@runwisp/ui";
    import { systemStore } from "#lib/stores/system.svelte.ts";
    import { authStore } from "#lib/stores/auth.svelte.ts";
    import { systemApi } from "#lib/api.ts";
    import { reloadSummary } from "./stale-config-banner.js";

    let dismissed = $state(false);
    let reloading = $state(false);

    // Re-arm the banner once staleness clears (a reload or restart), so the
    // next config edit shows it again even after a dismissal.
    $effect(() => {
        if (!systemStore.configStale) dismissed = false;
    });

    let visible = $derived(systemStore.configStale && !dismissed);

    // The banner itself clears reactively once the daemon's next config.stale
    // SSE tick reports fresh state (see system.svelte.ts), no extra refetch here.
    async function handleReload() {
        reloading = true;
        try {
            const result = await systemApi.reload();
            toast.success(reloadSummary(result));
        } catch (err) {
            toast.error(extractErrorMessage(err, "Failed to reload config"));
        } finally {
            reloading = false;
        }
    }
</script>

<!-- A card under the page header; on a task page it is a band inside the
     header + task strip card instead, so that card stays one piece. Frost, not
     a bevel: the page scrolls under it. -->
{#if visible}
    <div
        role="status"
        class="mx-2 mt-2 flex items-center gap-3 rounded-[3px] frost py-2 pr-2 pl-4 text-sm text-warning-soft-text shadow-card frost-raised [--rw-frost-wash:var(--color-warning)] group-has-[[data-testid=task-strip]]/main:m-0 group-has-[[data-testid=task-strip]]/main:rounded-none lg:mx-0"
    >
        <TriangleAlert size={16} class="shrink-0" />
        <span class="flex-1">
            <code class="font-semibold">runwisp.toml</code> has changed since it was loaded. The UI never
            edits config; your file is the source of truth.
        </span>
        {#if !authStore.current.readOnly}
            <button
                type="button"
                disabled={reloading}
                class="cursor-pointer rounded-[3px] px-2.5 py-1 font-mono font-semibold bevel-warning-soft-text bevel-strong hover:bevel-stronger active:translate-y-px disabled:opacity-50"
                onclick={handleReload}
            >
                {reloading ? "Reloading…" : "Reload"}
            </button>
        {/if}
        <button
            type="button"
            aria-label="Dismiss"
            class="cursor-pointer rounded-[3px] p-1 hover:bevel-warning-soft-text"
            onclick={() => (dismissed = true)}
        >
            <X size={16} />
        </button>
    </div>
{/if}
