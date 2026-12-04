<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import { Info, CircleCheckBig, TriangleAlert, CircleX, X } from "@lucide/svelte";

    type AlertVariant = "info" | "success" | "warning" | "danger";

    interface Props {
        variant?: AlertVariant;
        title?: string;
        dismissible?: boolean;
        onDismiss?: () => void;
        icon?: Snippet;
        actions?: Snippet;
        children?: Snippet;
        class?: string;
    }

    let {
        variant = "info",
        title,
        dismissible = false,
        onDismiss,
        icon,
        actions,
        children,
        class: className = "",
    }: Props = $props();

    const variantConfig: Record<
        AlertVariant,
        { bg: string; border: string; icon: typeof Info; iconColor: string }
    > = {
        info: {
            bg: "text-info-soft-text bevel-info-soft-text",
            border: "border-transparent",
            icon: Info,
            iconColor: "text-info-soft-text",
        },
        success: {
            bg: "text-success-soft-text bevel-success-soft-text",
            border: "border-transparent",
            icon: CircleCheckBig,
            iconColor: "text-success-soft-text",
        },
        warning: {
            bg: "text-warning-soft-text bevel-warning-soft-text",
            border: "border-transparent",
            icon: TriangleAlert,
            iconColor: "text-warning-soft-text",
        },
        danger: {
            bg: "text-danger-soft-text bevel-danger-soft-text",
            border: "border-transparent",
            icon: CircleX,
            iconColor: "text-danger-soft-text",
        },
    };

    const config = $derived(variantConfig[variant]);
</script>

<div
    class="
		flex gap-3 rounded-[3px] border p-4
		{config.bg} {config.border}
		{className}
	"
    role="alert"
>
    <div class="shrink-0">
        {#if icon}
            {@render icon()}
        {:else}
            {@const IconComponent = config.icon}
            <IconComponent size={20} class={config.iconColor} />
        {/if}
    </div>

    <div class="min-w-0 flex-1">
        {#if title}
            <h4 class="mb-1 font-mono text-sm font-semibold text-on-surface">{title}</h4>
        {/if}
        {#if children}
            <div class="text-sm text-on-surface-muted">
                {@render children()}
            </div>
        {/if}
        {#if actions}
            <div class="mt-3">
                {@render actions()}
            </div>
        {/if}
    </div>

    {#if dismissible}
        <button
            onclick={onDismiss}
            class="shrink-0 rounded-[3px] p-1 text-on-surface-faint hover:text-on-surface hover:bevel-neutral"
            aria-label="Dismiss"
        >
            <X size={16} />
        </button>
    {/if}
</div>
