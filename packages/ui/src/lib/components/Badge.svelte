<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import Spinner from "./Spinner.svelte";
    import Tooltip from "./Tooltip.svelte";

    type BadgeVariant = "default" | "primary" | "success" | "warning" | "danger" | "info";
    type BadgeSize = "sm" | "md" | "lg";
    type TooltipPosition = "top" | "bottom" | "left" | "right";

    interface Props {
        variant?: BadgeVariant;
        size?: BadgeSize;
        dot?: boolean;
        loading?: boolean;
        outline?: boolean;
        /** Shown in the styled tooltip on hover, focus or tap (see {@link Tooltip}); makes the badge focusable. */
        tooltip?: string;
        /** Side the tooltip opens on, pick one that has room, e.g. "bottom" near the top of the viewport. */
        tooltipPosition?: TooltipPosition;
        children?: Snippet;
        class?: string;
    }

    let {
        variant = "default",
        size = "md",
        dot = false,
        loading = false,
        outline = false,
        tooltip,
        tooltipPosition = "top",
        children,
        class: className = "",
    }: Props = $props();

    const baseClasses = `
		inline-flex items-center gap-1.5
		font-mono tracking-wide rounded-[3px]
		whitespace-nowrap
	`;

    const variantClasses: Record<BadgeVariant, { solid: string; outline: string }> = {
        default: {
            solid: "text-on-surface-muted bevel-neutral",
            outline: "bg-transparent border border-outline-hover text-on-surface-muted",
        },
        primary: {
            solid: "text-primary-soft-text bevel-primary-soft-text",
            outline: "bg-transparent border border-primary-soft-border text-primary-soft-text",
        },
        success: {
            solid: "text-success-soft-text bevel-success-soft-text",
            outline: "bg-transparent border border-success-soft-border text-success-soft-text",
        },
        warning: {
            solid: "text-warning-soft-text bevel-warning-soft-text",
            outline: "bg-transparent border border-warning-soft-border text-warning-soft-text",
        },
        danger: {
            solid: "text-danger-soft-text bevel-danger-soft-text",
            outline: "bg-transparent border border-danger-soft-border text-danger-soft-text",
        },
        info: {
            solid: "text-info-soft-text bevel-info-soft-text",
            outline: "bg-transparent border border-info-soft-border text-info-soft-text",
        },
    };

    const sizeClasses: Record<BadgeSize, string> = {
        sm: "text-2xs px-1.5 py-0.5",
        md: "text-xs px-2 py-0.5",
        lg: "text-sm px-2.5 py-1",
    };

    const dotColors: Record<BadgeVariant, string> = {
        default: "bg-on-surface-faint",
        primary: "bg-primary",
        success: "bg-success-surface",
        warning: "bg-warning-surface",
        danger: "bg-danger-surface",
        info: "bg-info",
    };

    const indicatorTextColors: Record<BadgeVariant, string> = {
        default: "text-on-surface-muted",
        primary: "text-primary",
        success: "text-success-soft-text",
        warning: "text-warning-soft-text",
        danger: "text-danger-soft-text",
        info: "text-info",
    };

    const spinnerPx: Record<BadgeSize, number> = { sm: 12, md: 14, lg: 16 };
</script>

{#snippet chip(extraClass: string)}
    <!-- Focusable when it has a tooltip: focus is how keyboard and touch open it. -->
    <span
        tabindex={tooltip ? 0 : undefined}
        class="{baseClasses} {outline
            ? variantClasses[variant].outline
            : variantClasses[variant].solid} {sizeClasses[size]} {extraClass}"
    >
        {#if dot}
            {#if loading}
                <Spinner size={spinnerPx[size]} label="" class={indicatorTextColors[variant]} />
            {:else}
                <span class="h-1.5 w-1.5 rounded-full {dotColors[variant]}"></span>
            {/if}
        {/if}
        {#if children}
            {@render children()}
        {/if}
    </span>
{/snippet}

{#if tooltip}
    <Tooltip content={tooltip} position={tooltipPosition} class={className} wide>
        {@render chip("")}
    </Tooltip>
{:else}
    {@render chip(className)}
{/if}
