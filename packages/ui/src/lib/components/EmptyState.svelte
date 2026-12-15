<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import type { Component } from "svelte";
    import Heading from "./Heading.svelte";

    interface Props {
        /** Says what's missing ("No runs yet"). */
        title: string;
        description?: string | undefined;
        icon?: Component;
        iconSize?: number;
        actions?: Snippet;
        class?: string;
    }

    let {
        title,
        description,
        icon,
        iconSize = 48,
        actions,
        class: className = "",
    }: Props = $props();

    const Icon = $derived(icon);
</script>

<div class="flex flex-col items-center justify-center px-4 py-12 text-center {className}">
    {#if Icon}
        <Icon size={iconSize} class="mb-4 text-on-surface-faint" />
    {/if}

    <Heading level={3} size="lg" class="mb-1">{title}</Heading>

    {#if description}
        <p class="mb-6 max-w-sm text-sm text-on-surface-muted">{description}</p>
    {/if}

    {#if actions}
        <div class="flex items-center gap-3">
            {@render actions()}
        </div>
    {/if}
</div>
