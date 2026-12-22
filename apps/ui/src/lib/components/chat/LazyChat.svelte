<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import type { ComponentProps } from "svelte";
    import type ChatPanel from "./ChatPanel.svelte";

    // Loads the chat's code the first time one is opened, so a dashboard
    // without agents never fetches it.
    let props: ComponentProps<typeof ChatPanel> = $props();
</script>

{#await import("./ChatPanel.svelte") then { default: Panel }}
    {#key props.run.chatId}
        <Panel {...props} />
    {/key}
{:catch}
    <p class="p-6 pt-[calc(var(--rw-console-top)+1.5rem)] text-sm text-danger-soft-text">
        The chat couldn't be loaded. Reload the page to try again.
    </p>
{/await}
