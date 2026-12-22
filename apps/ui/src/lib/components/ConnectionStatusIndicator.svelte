<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { Globe, MessageSquareHeart, TriangleAlert } from "@lucide/svelte";
    import { formatDuration, Link, Popover, StatusDot, type StatusDotTone } from "@runwisp/ui";
    import {
        connectionStore,
        feedbackStore,
        systemStore,
        type ConnectionStatus,
    } from "#lib/stores/index.ts";
    import { appEventStream } from "#lib/stores/app-stream.ts";
    import { stalledCopy } from "#lib/utils/connection-copy.ts";

    interface Theme {
        label: string;
        container: string;
        title: string;
        color: string;
        tone: StatusDotTone;
        pulse: boolean;
    }

    const THEMES: Record<ConnectionStatus, Theme> = {
        connected: {
            label: "Connected",
            container: "border-transparent frost shadow-card frost-sidebar",
            title: "Connected to the runner API",
            color: "text-on-surface-muted",
            tone: "success",
            pulse: true,
        },
        connecting: {
            label: "Connecting",
            container:
                "border-transparent frost shadow-card frost-sidebar [--rw-frost-wash:var(--color-warning)]",
            title: "Attempting to reach the runner API",
            color: "text-warning-soft-text",
            tone: "warning",
            pulse: true,
        },
        disconnected: {
            label: "Offline",
            container:
                "border-transparent frost shadow-card frost-sidebar [--rw-frost-wash:var(--color-danger)] hover:[--rw-frost-wash-strength:16%]",
            title: "Click to retry connecting to the runner API",
            color: "text-danger-soft-text",
            tone: "danger",
            pulse: false,
        },
        stalled: {
            // Label and title come from stalledCopy, which depends on tab sharing.
            label: "",
            container:
                "border-transparent frost shadow-card frost-sidebar [--rw-frost-wash:var(--color-warning)]",
            title: "",
            color: "text-warning-soft-text",
            tone: "warning",
            pulse: false,
        },
    };

    let status = $derived(connectionStore.status);
    // Stalled copy depends on whether this tab shares one connection across tabs:
    // only the degraded per-tab mode can honestly blame "too many tabs".
    let copy = $derived(stalledCopy(appEventStream.sharing));
    let theme = $derived(
        status === "stalled"
            ? { ...THEMES.stalled, label: copy.label, title: copy.title }
            : THEMES[status],
    );

    let subtitle = $derived.by(() => {
        if (status === "connected") return `v${systemStore.version}`;
        if (status === "connecting") return "Reconnecting…";
        if (status === "stalled") return copy.hint;
        const since = connectionStore.disconnectedSince;
        if (typeof since === "number")
            return "Down for " + formatDuration(connectionStore.now - since);
        return "Not reachable";
    });
</script>

{#snippet body()}
    <StatusDot tone={theme.tone} pulse={theme.pulse} />
    <div class="flex min-w-0 flex-col">
        <span class="font-mono text-xs font-medium {theme.color}">{theme.label}</span>
        <span class="flex items-center gap-1 font-mono text-2xs {theme.color}">
            <span class="truncate">{subtitle}</span>
            {#if status === "connected" && systemStore.updateAvailable}
                <Popover placement="top" class="shrink-0 leading-none">
                    {#snippet trigger()}
                        <span
                            class="flex cursor-pointer items-center text-warning-surface hover:text-warning-soft-text"
                            title="A newer runwisp release is available"
                        >
                            <TriangleAlert size={12} />
                            <span class="sr-only">Update available</span>
                        </span>
                    {/snippet}
                    <div class="flex w-56 flex-col gap-1 font-sans text-xs">
                        <span class="flex items-center gap-1.5 font-medium text-on-surface">
                            <TriangleAlert size={14} class="shrink-0 text-warning-surface" />
                            Update available
                        </span>
                        <span class="text-on-surface-muted">
                            <span class="font-mono text-on-surface">
                                {systemStore.latestVersion}
                            </span>
                            is out, you're on
                            <span class="font-mono">v{systemStore.version}</span>.
                        </span>
                        <Link
                            href="https://runwisp.com/releases/"
                            external
                            variant="primary"
                            class="mt-1"
                        >
                            View release notes ↗
                        </Link>
                    </div>
                </Popover>
            {/if}
            {#if status === "connected" && systemStore.timezone}
                <span class="shrink-0 text-on-surface-faint">·</span>
                <span
                    title={systemStore.timezoneSource === "system"
                        ? "Detected from the host system; pin [daemon] timezone in runwisp.toml to make it explicit."
                        : "Set in runwisp.toml under [daemon] timezone."}
                    class="flex min-w-0 shrink items-center gap-0.5 truncate"
                >
                    <Globe size={10} class="shrink-0 text-on-surface-faint" />
                    <span class="truncate">{systemStore.timezone}</span>
                </span>
            {/if}
        </span>
        {#if status === "connected" && (systemStore.name || systemStore.fingerprint)}
            <span
                class="truncate font-mono text-2xs text-on-surface-faint"
                title={systemStore.name ? "Instance name" : "Instance fingerprint"}
            >
                {systemStore.name || systemStore.fingerprint}
            </span>
        {/if}
    </div>
{/snippet}

{#if status === "connected" || status === "stalled"}
    <div
        class="mx-2 flex items-center gap-3 rounded-[3px] border p-3 {theme.container}"
        title={theme.title}
    >
        {@render body()}
        {#if status === "connected" && systemStore.checkUpdates && !feedbackStore.open}
            <button
                type="button"
                title="Send feedback"
                aria-label="Send feedback"
                class="ml-auto shrink-0 rounded-[3px] p-1 text-on-surface-faint hover:text-primary hover:bevel-neutral"
                onclick={feedbackStore.show}
            >
                <MessageSquareHeart size={14} />
            </button>
        {/if}
    </div>
{:else}
    <button
        type="button"
        onclick={connectionStore.retryNow}
        disabled={status === "connecting"}
        title={theme.title}
        class="mx-2 flex w-[calc(100%-1rem)] items-center gap-3 rounded-[3px] border p-3 text-left disabled:cursor-progress {theme.container}"
    >
        {@render body()}
    </button>
{/if}
