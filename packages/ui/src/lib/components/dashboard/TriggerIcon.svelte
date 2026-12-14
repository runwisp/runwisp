<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Trigger } from "@runwisp/common";
    import {
        Braces,
        Clock,
        Infinity as InfinityIcon,
        MousePointerClick,
        Power,
        RadioTower,
        SquareTerminal,
        Webhook,
    } from "@lucide/svelte";

    /** What started a run, as a small icon that fits any row; the sentence is on hover. */
    let { trigger, size = 12 }: { trigger: Trigger; size?: number } = $props();

    const TRIGGERS = {
        cron: { icon: Clock, title: "Started on schedule" },
        api: { icon: Braces, title: "Started through the REST API" },
        ui: { icon: MousePointerClick, title: "Started from the UI" },
        cli: { icon: SquareTerminal, title: "Started from the command line" },
        station: { icon: RadioTower, title: "Started from Station" },
        service: { icon: InfinityIcon, title: "Started as a service" },
        startup: { icon: Power, title: "Started when the daemon started" },
        hook: { icon: Webhook, title: "Started by a webhook" },
    } satisfies Record<Trigger, unknown>;

    const t = $derived(TRIGGERS[trigger]);
</script>

<span class="inline-flex shrink-0" title={t.title} aria-label={t.title} role="img">
    <t.icon {size} aria-hidden="true" />
</span>
