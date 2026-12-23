<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { Calendar, Ban, Check, Clock, Pause, X } from "@lucide/svelte";
    import type { Component } from "svelte";
    import { fade } from "svelte/transition";
    import Spinner from "./Spinner.svelte";

    type Status =
        "running" | "success" | "failed" | "pending" | "paused" | "scheduled" | "cancelled";
    type Size = "sm" | "md" | "lg";

    interface Props {
        status: Status;
        size?: Size;
        showLabel?: boolean;
        pulse?: boolean;
        label?: string;
        class?: string;
    }

    let {
        status,
        size = "md",
        showLabel = true,
        pulse = false,
        label = undefined,
        class: className = "",
    }: Props = $props();

    // `icon` is undefined for "running", which shows the spinner.
    const STATUS_CONFIG: Record<
        Status,
        {
            label: string;
            classes: string;
            iconColor: string;
            icon: Component | undefined;
            strokeWidth: number;
        }
    > = {
        running: {
            label: "Running",
            classes: "text-info-soft-text bevel-info-soft-text",
            iconColor: "text-info-surface",
            icon: undefined,
            strokeWidth: 3,
        },
        success: {
            label: "Success",
            classes: "text-success-soft-text bevel-success-soft-text",
            iconColor: "text-success-surface",
            icon: Check,
            strokeWidth: 3,
        },
        failed: {
            label: "Failed",
            classes: "text-danger-soft-text bevel-danger-soft-text",
            iconColor: "text-danger-surface",
            icon: X,
            strokeWidth: 3,
        },
        pending: {
            label: "Pending",
            classes: "text-warning-soft-text bevel-warning-soft-text",
            iconColor: "text-warning-surface",
            icon: Clock,
            strokeWidth: 3,
        },
        paused: {
            label: "Paused",
            classes: "text-on-surface-muted bevel-neutral",
            iconColor: "text-on-surface-faint",
            icon: Pause,
            strokeWidth: 0,
        },
        scheduled: {
            label: "Scheduled",
            classes: "text-primary-soft-text bevel-primary-soft-text",
            iconColor: "text-primary",
            icon: Calendar,
            strokeWidth: 2.5,
        },
        cancelled: {
            label: "Cancelled",
            classes: "text-on-surface-faint bevel-neutral opacity-75",
            iconColor: "text-on-surface-faint",
            icon: Ban,
            strokeWidth: 2.5,
        },
    };

    const SIZE_CONFIG: Record<Size, { classes: string; iconSize: number }> = {
        sm: { classes: "px-2 py-0.5 text-2xs gap-1.5", iconSize: 10 },
        md: { classes: "px-2.5 py-0.5 text-xs gap-1.5", iconSize: 12 },
        lg: { classes: "px-3 py-1 text-sm gap-2", iconSize: 14 },
    };

    const config = $derived(STATUS_CONFIG[status]);
    const sizeConfig = $derived(SIZE_CONFIG[size]);
</script>

<div
    class="inline-flex items-center justify-center rounded-[3px] font-mono tracking-wide {config.classes} {sizeConfig.classes} {className}"
    role="status"
    in:fade={{ duration: 150 }}
>
    <span class="flex shrink-0 items-center justify-center {config.iconColor}">
        {#if !config.icon || pulse}
            <Spinner size={sizeConfig.iconSize} label="" />
        {:else}
            {const Icon = $derived(config.icon)}
            <Icon
                size={sizeConfig.iconSize}
                strokeWidth={config.strokeWidth}
                fill={status === "paused" ? "currentColor" : "none"}
            />
        {/if}
    </span>

    {#if showLabel}
        <span class="truncate">{label ?? config.label}</span>
    {/if}
</div>
