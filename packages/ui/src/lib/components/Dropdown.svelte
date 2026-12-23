<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import type { Component } from "svelte";
    import { EllipsisVertical, Check } from "@lucide/svelte";
    import { floating, isOutsideClick } from "../actions/floating.js";
    import { portal } from "../actions/portal.js";
    import { trapFocus } from "../actions/focusTrap.js";
    import Separator from "./Separator.svelte";
    import { ICON_BUTTON, ICON_BUTTON_ON } from "./button-styles.js";

    interface MenuItem {
        label?: string;
        icon?: Component;
        href?: string;
        /** File name for an `href` the browser should save rather than open. */
        download?: string;
        onClick?: () => void;
        danger?: boolean;
        disabled?: boolean;
        /** Why a disabled item is disabled, shown under its label (visible on touch and keyboard, unlike `title`). */
        disabledReason?: string;
        divider?: boolean;
        selected?: boolean;
        title?: string;
    }

    interface Props {
        items?: MenuItem[];
        trigger?: Snippet;
        /** Shown above `items`, divided from them. */
        header?: Snippet | undefined;
        children?: Snippet;
        align?: "left" | "right";
        triggerLabel?: string;
        /** Trigger box: `sm` is the 28px toolbar square (run list header). */
        size?: "sm" | "md";
        class?: string;
    }

    let {
        items = [],
        trigger,
        header,
        children,
        align = "right",
        triggerLabel = "Options",
        size = "md",
        class: className = "",
    }: Props = $props();

    let open = $state(false);
    let triggerEl = $state<HTMLElement | null>(null);
    let menuEl = $state<HTMLElement | null>(null);
    let transformOrigin = $state("top right");

    // Flip the transform origin vertically when the menu flips above the trigger.
    function placed(placement: string) {
        transformOrigin = `${placement.startsWith("top") ? "bottom" : "top"} ${align}`;
    }

    function handleItemClick(item: MenuItem) {
        if (item.divider) return;
        if (item.disabled) return;
        item.onClick?.();
        open = false;
    }

    function handleOutsideClick(e: MouseEvent) {
        if (open && isOutsideClick(e, triggerEl, menuEl)) open = false;
    }

    function handleKeyDown(e: KeyboardEvent) {
        if (e.key === "Escape" && open) open = false;
    }
</script>

<!-- Capture phase: a trigger that stops its click (Popover's) must still close
     this menu, so opening one menu shuts any other. -->
<svelte:window onclickcapture={handleOutsideClick} onkeydown={handleKeyDown} />

<div class="dropdown-container relative inline-block {className}">
    <button
        type="button"
        onclick={(e) => {
            e.stopPropagation();
            open = !open;
        }}
        bind:this={triggerEl}
        aria-label={triggerLabel}
        aria-expanded={open}
        class="{ICON_BUTTON} {size === 'sm' ? 'h-7 min-w-7 px-1.5' : 'p-2'} {open
            ? ICON_BUTTON_ON
            : ''}"
    >
        {#if trigger}
            {@render trigger()}
        {:else}
            <EllipsisVertical size={18} />
        {/if}
    </button>

    {#if open}
        <div
            use:portal
            use:trapFocus={{ preventScroll: true }}
            use:floating={{
                reference: triggerEl,
                placement: align === "right" ? "bottom-end" : "bottom-start",
                offset: 4,
                padding: 8,
                onPlace: placed,
            }}
            bind:this={menuEl}
            role="menu"
            class="
				z-[9999]
				min-w-48 overflow-y-auto
				rounded-[3px]
				border frost py-1 shadow-lg
			"
            style="transform-origin: {transformOrigin};"
        >
            {#if children}
                {@render children()}
            {:else}
                {#if header}
                    {@render header()}
                    <Separator class="my-1" />
                {/if}
                {#each items as item, idx (idx)}
                    {#if item.divider}
                        <Separator class="my-1" />
                    {:else if item.href}
                        <a
                            href={item.href}
                            download={item.download}
                            onclick={() => (open = false)}
                            title={item.title}
                            role="menuitem"
                            class="
									mx-1 flex items-center gap-3 rounded-[3px] px-3 py-2 font-mono text-sm
									{item.danger
                                ? 'text-danger-soft-text hover:bg-danger-soft'
                                : 'text-on-surface-muted hover:text-on-surface hover:bevel-neutral'}
									{item.disabled ? 'cursor-not-allowed opacity-50' : ''}
															"
                        >
                            {#if item.icon}
                                {const Icon = $derived(item.icon)}
                                <Icon size={16} class="opacity-70" />
                            {/if}
                            {item.label}
                        </a>
                    {:else}
                        <button
                            type="button"
                            onclick={() => handleItemClick(item)}
                            disabled={item.disabled}
                            title={item.title}
                            role="menuitem"
                            class="
									mx-1 box-border flex w-full max-w-[calc(100%-8px)] items-center gap-3 rounded-[3px] px-3 py-2 text-left font-mono text-sm
									{item.danger
                                ? 'text-danger-soft-text hover:bg-danger-soft'
                                : 'text-on-surface-muted hover:text-on-surface hover:bevel-neutral'}
									disabled:cursor-not-allowed
									disabled:opacity-50
							"
                        >
                            {#if item.icon}
                                {const Icon = $derived(item.icon)}
                                <Icon size={16} class="opacity-70" />
                            {/if}
                            {#if item.disabled && item.disabledReason}
                                <span class="flex min-w-0 flex-col">
                                    {item.label}
                                    <span class="font-sans text-xs text-on-surface-faint">
                                        {item.disabledReason}
                                    </span>
                                </span>
                            {:else}
                                {item.label}
                            {/if}
                            {#if item.selected}
                                <Check size={16} class="ml-auto text-primary" />
                            {/if}
                        </button>
                    {/if}
                {/each}
            {/if}
        </div>
    {/if}
</div>
