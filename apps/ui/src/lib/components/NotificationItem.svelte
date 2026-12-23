<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { ArrowRight, ArrowUpRight } from "@lucide/svelte";
    import { TickingNow, Link } from "@runwisp/ui";
    import { phrase, sparkline } from "#lib/utils/notification-rhythm.ts";
    import { authStore, notificationStore } from "#lib/stores/index.ts";
    import type { Notification } from "#lib/stores/notifications.svelte.ts";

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
    let title = $derived(notification.title || notification.kind);
    // "<task> failed" splits into the task's name and, on the quiet line below
    // it, what happened. Any other title stays whole, with its task below.
    let taskName = $derived(notification.taskName ?? "");
    let split = $derived(title.startsWith(`${taskName} `));
    let name = $derived(split ? taskName : title);
    let detail = $derived(split ? title.slice(taskName.length + 1) : taskName);
    let label = $derived(`${title}${unread ? " (unread)" : ""}`);
    let cardClass = $derived(
        unread ? "group bevel-neutral hover:bevel-primary" : "group hover:bevel-neutral",
    );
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

    let recentBlocks = $derived(sparkline(notification.occurrences, now, 60 * 60 * 1000));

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
        <p
            class="font-mono text-sm font-medium wrap-anywhere {unread
                ? 'text-on-surface'
                : 'text-on-surface-muted'}"
        >
            {name}
        </p>

        <div class="flex flex-wrap items-center gap-x-2 text-xs text-on-surface-muted">
            <span class="min-w-0 wrap-anywhere">
                {#if detail}
                    <span class={split ? "inline-block first-letter:uppercase" : "font-mono"}>
                        {detail}
                    </span> &middot;
                {/if}
                {rhythm}
            </span>
            {#if !compact && notification.count > 1 && recentBlocks}
                <span
                    aria-label="Recent occurrences sparkline"
                    class="font-mono tracking-tight tabular-nums"
                >
                    {recentBlocks}
                </span>
            {/if}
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
            <p class="text-xs font-medium text-primary-soft-text">Read the docs</p>
        {/if}
    </div>

    {#if taskName}
        <ArrowRight
            size={14}
            class="mt-0.5 shrink-0 text-on-surface-faint group-hover:text-primary"
        />
    {:else if docsUrl}
        <ArrowUpRight
            size={14}
            class="mt-0.5 shrink-0 text-on-surface-faint group-hover:text-primary"
        />
    {/if}
{/snippet}

<svelte:window onresize={measure} />

<!-- One box, so a list's spacing keeps the toggle with its card. -->
<div>
    {#if notification.taskName}
        <a
            href={notification.runId
                ? resolve(
                      `tasks/${encodeURIComponent(notification.taskName)}/${encodeURIComponent(notification.runId)}`,
                  )
                : resolve(`tasks/${encodeURIComponent(notification.taskName)}`)}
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
