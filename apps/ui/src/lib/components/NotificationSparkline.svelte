<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { sparkline } from "#lib/utils/notification-rhythm.ts";

    interface Props {
        occurrences: string[];
        now: Date;
        windowMs?: number;
        cells?: number;
        class?: string;
    }

    let {
        occurrences,
        now,
        windowMs = 60 * 60 * 1000,
        cells = 8,
        class: className = "",
    }: Props = $props();

    let rendered = $derived(sparkline(occurrences, now, windowMs, cells));
</script>

{#if rendered}
    <span
        aria-label="Recent occurrences sparkline"
        class="font-mono tracking-tight tabular-nums {className}"
    >
        {rendered}
    </span>
{/if}
