<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { TickingNow, Heading, Link } from "@runwisp/ui";
    import { phrase } from "$lib/utils/notification-rhythm";
    import NotificationSparkline from "./NotificationSparkline.svelte";
    import { authStore, notificationStore } from "$lib/stores";
    import type { Notification } from "$lib/stores/notifications.svelte";

    interface Props {
        notification: Notification;
        compact?: boolean;
        onclick?: () => void;
    }

    let { notification, compact = false, onclick }: Props = $props();

    // Daemon-level warnings about the operator's setup open the docs page that
    // explains the fix. Keys are notification kinds the daemon emits.
    const DOCS_BY_KIND: Record<string, string> = {
        "daemon.untrusted_proxy": "https://docs.runwisp.com/operations/auth/#reverse-proxies",
    };
    let docsUrl = $derived(DOCS_BY_KIND[notification.kind]);

    // Unread is a card with a solid dot; read is a flat row with a hollow dot
    // and a muted title. Opening one marks it read.
    let unread = $derived(!notification.readAt);
    let label = $derived(`${notification.title || notification.kind}${unread ? " (unread)" : ""}`);
    let cardClass = $derived(unread ? "bevel-neutral hover:bevel-primary" : "hover:bevel-neutral");
    function open(): void {
        if (unread && !authStore.current.readOnly) void notificationStore.markRead(notification.id);
        onclick?.();
    }

    // Tick once every 30s so relative-time labels and the sparkline window
    // advance without waiting for an SSE event.
    const ticker = new TickingNow();
    $effect(() => ticker.start());
    let now = $derived(ticker.now);

    let rhythm = $derived(
        phrase({
            count: notification.count,
            createdAt: notification.createdAt,
            lastOccurredAt: notification.lastOccurredAt,
            occurrences: notification.occurrences,
            now,
        }),
    );

    // A long body is clamped to two lines; the toggle under the card shows the
    // rest. It sits outside the card, since the card is often a link.
    let bodyEl = $state<HTMLParagraphElement>();
    let expanded = $state(false);
    let clamped = $state(false);
    function measure(): void {
        if (bodyEl && !expanded) clamped = bodyEl.scrollHeight > bodyEl.clientHeight;
    }
    $effect(() => {
        void notification.body;
        measure();
    });

    let dotClass = $derived.by(() => {
        switch (notification.severity) {
            case "error":
                return unread ? "bg-danger-surface" : "border border-danger-surface";
            case "warn":
                return unread ? "bg-warning-surface" : "border border-warning-surface";
            default:
                return unread ? "bg-info" : "border border-info";
        }
    });
</script>

{#snippet body()}
    <span class="mt-1.5 inline-block h-2 w-2 shrink-0 rounded-full {dotClass}" aria-hidden="true"
    ></span>

    <div class="min-w-0 flex-1 space-y-1">
        <div class="flex items-baseline justify-between gap-2">
            <Heading
                level={3}
                size="sm"
                class="truncate hover:text-primary-soft-text {unread
                    ? ''
                    : 'text-on-surface-muted!'}"
            >
                {notification.title || notification.kind}
            </Heading>
            <span class="shrink-0 text-2xs text-on-surface-faint">{rhythm}</span>
        </div>

        {#if !compact && notification.body}
            <p
                bind:this={bodyEl}
                class="text-xs whitespace-pre-line text-on-surface-muted {expanded
                    ? ''
                    : 'line-clamp-2'}"
            >
                {notification.body}
            </p>
        {/if}

        {#if docsUrl}
            <span
                class="inline-flex items-center gap-1 rounded-[3px] px-1.5 py-0.5 font-mono text-2xs font-medium text-primary-soft-text bevel-primary"
            >
                Read the docs <span aria-hidden="true">↗</span>
            </span>
        {/if}

        {#if notification.runId}
            <span
                class="inline-flex items-center gap-1 rounded-[3px] px-1.5 py-0.5 font-mono text-2xs font-medium text-primary-soft-text bevel-primary"
            >
                View run <span aria-hidden="true">→</span>
            </span>
        {/if}

        <div class="flex items-center justify-between gap-2 text-2xs text-on-surface-faint">
            {#if notification.taskName}
                <span class="truncate font-mono">{notification.taskName}</span>
            {:else}
                <span></span>
            {/if}
            <NotificationSparkline
                occurrences={notification.occurrences}
                {now}
                class="text-on-surface-muted"
            />
        </div>
    </div>
{/snippet}

<svelte:window onresize={measure} />

<!-- One box, so a list's spacing keeps the toggle with its card. -->
<div>
    {#if notification.taskName}
        <a
            href={notification.runId
                ? resolve(
                      `/tasks/${encodeURIComponent(notification.taskName)}/${encodeURIComponent(notification.runId)}`,
                  )
                : resolve(`/tasks/${encodeURIComponent(notification.taskName)}`)}
            onclick={open}
            data-testid="notification-item"
            class="flex gap-3 rounded-[3px] border border-transparent p-3 no-underline {cardClass}"
            aria-label={label}
        >
            {@render body()}
        </a>
    {:else if docsUrl}
        <Link
            href={docsUrl}
            external
            variant="unstyled"
            onclick={open}
            data-testid="notification-item"
            class="flex gap-3 rounded-[3px] border border-transparent p-3 no-underline {cardClass}"
            aria-label={label}
        >
            {@render body()}
        </Link>
    {:else}
        <article
            data-testid="notification-item"
            class="flex gap-3 rounded-[3px] border border-transparent p-3 {unread
                ? 'bevel-neutral'
                : ''}"
            aria-label={label}
        >
            {@render body()}
        </article>
    {/if}

    {#if clamped}
        <button
            type="button"
            class="mt-1 pl-8 text-2xs font-medium text-on-surface-muted hover:text-primary"
            aria-expanded={expanded}
            onclick={() => (expanded = !expanded)}
        >
            {expanded ? "Show less" : "Show more"}
        </button>
    {/if}
</div>
