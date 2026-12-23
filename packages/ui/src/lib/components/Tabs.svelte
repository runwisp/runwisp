<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import type { Component } from "svelte";

    interface Tab {
        id: string;
        label: string;
        icon?: Component;
        badge?: string | number;
        dirty?: boolean;
        disabled?: boolean;
    }

    interface Props {
        tabs: Tab[];
        activeTab?: string;
        onChange?: (tabId: string) => void;
        variant?: "underline" | "pills" | "enclosed";
        fullWidth?: boolean;
        /** Scroll the tab bar sideways instead of wrapping when the labels outgrow it. */
        scrollable?: boolean;
        children?: Snippet<[string]>;
        class?: string;
    }

    let {
        tabs,
        activeTab = $bindable(),
        onChange,
        variant = "underline",
        fullWidth = false,
        scrollable = false,
        children,
        class: className = "",
    }: Props = $props();

    $effect(() => {
        if (!activeTab && tabs.length > 0) {
            const firstId = tabs[0]?.id;
            if (firstId) activeTab = firstId;
        }
    });

    const renderedActiveTab = $derived(activeTab ?? tabs[0]?.id ?? "");

    function handleTabClick(tabId: string) {
        if (tabs.find((t) => t.id === tabId)?.disabled) return;
        activeTab = tabId;
        onChange?.(tabId);
    }

    // Every variant is the same chip (DESIGN.md "Selected / active is a
    // bevel-primary"): flat and muted at rest, the neutral bevel on hover, the
    // primary bevel on the active tab. Variants differ only in the track.
    function getTabButtonClasses(tab: Tab): string {
        const isActive = activeTab === tab.id;
        return `${fullWidth ? "flex-1" : ""}
            inline-flex h-8 items-center justify-center gap-2 rounded-[3px] px-3
            font-mono text-[13px] leading-5 active:translate-y-px
            disabled:cursor-not-allowed disabled:opacity-50
            ${
                isActive
                    ? "bevel-primary text-primary"
                    : "text-on-surface-muted hover:bevel-neutral hover:text-on-surface"
            }`;
    }
</script>

{#snippet tablist()}
    <div
        class="
			{variant === 'pills' ? 'rounded-[3px] bg-surface-sunken p-1' : ''}
			{variant === 'enclosed' ? 'rounded-[3px] border border-outline p-1' : ''}
			{scrollable ? 'w-max min-w-full whitespace-nowrap' : ''}
		"
        role="tablist"
    >
        <nav class="flex gap-1" aria-label="Tabs">
            {#each tabs as tab (tab.id)}
                <button
                    onclick={() => handleTabClick(tab.id)}
                    class={getTabButtonClasses(tab)}
                    role="tab"
                    id="tab-{tab.id}"
                    aria-selected={activeTab === tab.id}
                    aria-controls="tabpanel-{tab.id}"
                    disabled={tab.disabled}
                >
                    {#if tab.icon}
                        {const Icon = $derived(tab.icon)}
                        <Icon
                            size={15}
                            class={activeTab === tab.id ? "text-primary" : "text-on-surface-faint"}
                        />
                    {/if}
                    <span>{tab.label}</span>
                    {#if tab.dirty}
                        <span
                            class="h-1.5 w-1.5 rounded-full {activeTab === tab.id
                                ? 'bg-warning-surface'
                                : 'bg-on-surface-faint'}"
                            aria-label="Unsaved changes"
                            title="Unsaved changes"
                        ></span>
                    {/if}
                    {#if tab.badge || tab.badge === 0}
                        <span
                            class="font-mono text-xs tabular-nums {activeTab === tab.id
                                ? 'text-primary/70'
                                : 'text-on-surface-faint'}"
                        >
                            {tab.badge}
                        </span>
                    {/if}
                </button>
            {/each}
        </nav>
    </div>
{/snippet}

<div class={className}>
    {#if scrollable}
        <div class="overflow-x-auto">
            {@render tablist()}
        </div>
    {:else}
        {@render tablist()}
    {/if}

    {#if children && renderedActiveTab}
        <div
            id="tabpanel-{renderedActiveTab}"
            role="tabpanel"
            aria-labelledby="tab-{renderedActiveTab}"
            class="mt-4"
        >
            {@render children(renderedActiveTab)}
        </div>
    {/if}
</div>
