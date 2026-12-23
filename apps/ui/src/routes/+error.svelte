<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { page } from "$app/state";
    import { resolve } from "$app/paths";
    import { ErrorState, Link } from "@runwisp/ui";
    import ConnectionLostPanel from "#lib/components/ConnectionLostPanel.svelte";
    import { connectionStore } from "#lib/stores/index.ts";

    // If the daemon is unreachable the likely cause is a failed dynamic import
    // on navigation, show the polished disconnect UX rather than a raw 500.
    let showConnectionLost = $derived(connectionStore.status !== "connected");

    // Once the daemon is back, reload so SvelteKit can fetch the missing route
    // chunk and mount the requested page.
    $effect(() => connectionStore.onReconnect(() => location.reload()));
</script>

{#if showConnectionLost}
    <ConnectionLostPanel />
{:else if page.status === 404}
    <ErrorState
        title="Page not found"
        message="There is nothing at {page.url.pathname}."
        actions={overviewLink}
    />
{:else}
    <ErrorState
        message={page.error?.message ?? "This page could not be shown."}
        onRetry={() => location.reload()}
        actions={overviewLink}
    />
{/if}

{#snippet overviewLink()}
    <Link href={resolve("/")} variant="primary">Back to Overview</Link>
{/snippet}
