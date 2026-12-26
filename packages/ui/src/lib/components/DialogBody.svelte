<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!-- The inside of a Modal's or Drawer's panel. Not exported: use those. -->
<script lang="ts">
    import type { Snippet } from "svelte";
    import { X } from "@lucide/svelte";
    import Heading from "./Heading.svelte";
    import { ICON_BUTTON } from "./button-styles.js";

    interface Props {
        title: string | undefined;
        /** The dialog's aria-labelledby. */
        titleId: string;
        description?: string | undefined;
        closable: boolean;
        onClose: () => void;
        header: Snippet | undefined;
        footer: Snippet | undefined;
        children: Snippet | undefined;
    }

    let { title, titleId, description, closable, onClose, header, footer, children }: Props =
        $props();
</script>

{#if header}
    <div class="px-6 pt-5">
        {@render header()}
    </div>
{:else if title || closable}
    <div
        class="flex items-start justify-between gap-4 px-6 pt-5 {children || footer ? '' : 'pb-5'}"
    >
        <div>
            {#if title}
                <Heading level={2} size="lg" id={titleId}>{title}</Heading>
            {/if}
            {#if description}
                <p class="mt-1 text-sm text-on-surface-muted">{description}</p>
            {/if}
        </div>
        {#if closable}
            <button onclick={onClose} class="{ICON_BUTTON} -m-1.5 p-1.5" aria-label="Close">
                <X size={18} />
            </button>
        {/if}
    </div>
{/if}

{#if children}
    <div class="flex-1 overflow-y-auto px-6 pt-4 {footer ? '' : 'pb-5'}">
        {@render children()}
    </div>
{/if}

{#if footer}
    <div class="px-6 pt-5 pb-5">
        {@render footer()}
    </div>
{/if}
