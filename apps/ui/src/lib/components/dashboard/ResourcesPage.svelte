<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<script lang="ts">
    import { resolve } from "$app/paths";
    import { PageHeader, ResourceUsage } from "@runwisp/ui";
    import { systemApi } from "#lib/api.ts";
    import { taskStore } from "#lib/stores/index.ts";

    // The axis and the request share one clock, so a daemon whose clock is off
    // never pushes buckets past the chart's edge.
    async function fetchUsage(span: number) {
        const to = Date.now();
        const from = to - span;
        const history = await systemApi.getUsageHistory(new Date(from), new Date(to));
        return { history, from, to };
    }
</script>

<div class="mx-auto max-w-5xl space-y-4">
    <PageHeader title="Resources">
        {#snippet subtitle()}
            CPU and memory of this machine, and what uses it
        {/snippet}
    </PageHeader>

    <ResourceUsage
        {fetchUsage}
        order={taskStore.items.map((t) => t.name)}
        describeTask={(name) => ({
            label: name,
            href: resolve(`tasks/${encodeURIComponent(name)}`),
        })}
        empty="No history in this range yet. RunWisp reads the machine every 5 seconds while it runs."
    />
</div>
