<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

<!-- First-load placeholder for the overview: the same grid, cards and headings
     as OverviewPage, with pulsing bars where the numbers and rows will land. -->
<script lang="ts">
    import { PageContainer, Card, Heading } from "@runwisp/ui";

    const PANEL_TITLES = ["Needs attention", "Running now", "Up next"];
</script>

{#snippet bar(cls: string)}
    <span class="block animate-pulse rounded-[3px] bg-outline-hover {cls}"></span>
{/snippet}

<PageContainer variant="wide" class="space-y-5">
    <div
        class="grid gap-5 xl:grid-cols-[minmax(0,1fr)_320px]"
        role="status"
        aria-label="Loading overview"
    >
        <div class="flex flex-col gap-5">
            <div class="lift relative grid rounded-[3px]">
                <Card padding="lg">
                    <div class="grid gap-x-6 gap-y-6 md:grid-cols-[minmax(0,1fr)_auto]">
                        <div class="space-y-2">
                            <span class="block font-mono text-xs text-on-surface-muted">
                                Last 24 hours
                            </span>
                            {@render bar("h-7 w-24")}
                            {@render bar("h-3 w-56")}
                            <div class="pt-3">{@render bar("h-24 w-full")}</div>
                        </div>
                        <div
                            class="flex flex-row gap-x-8 gap-y-5 border-t border-outline-faint pt-5 md:flex-col md:justify-center md:border-t-0 md:border-l md:pt-0 md:pl-6"
                        >
                            {#each [0, 1] as i (i)}
                                <div class="flex items-center gap-3">
                                    {@render bar("size-11 rounded-full")}
                                    <div class="space-y-1.5">
                                        {@render bar("h-5 w-12")}
                                        {@render bar("h-3 w-24")}
                                    </div>
                                </div>
                            {/each}
                            {@render bar("h-3 w-32")}
                        </div>
                    </div>
                </Card>
            </div>

            <div class="grid flex-1 gap-5 md:grid-cols-3">
                {#each PANEL_TITLES as title (title)}
                    <div class="lift relative grid rounded-[3px]">
                        <Card padding="none" bodyClass="px-4 pt-6 pb-4">
                            <div class="flex items-center justify-between gap-3">
                                <Heading level={3} size="sm">{title}</Heading>
                                {@render bar("h-6 w-6")}
                            </div>
                            <div class="mt-4 space-y-2">
                                {#each [0, 1] as i (i)}
                                    <div
                                        class="space-y-2 rounded-[3px] border border-outline-faint p-3"
                                    >
                                        {@render bar("h-3 w-3/5")}
                                        {@render bar("h-2.5 w-2/5")}
                                    </div>
                                {/each}
                            </div>
                        </Card>
                    </div>
                {/each}
            </div>
        </div>

        <div class="flex flex-col gap-5">
            <div class="lift relative grid rounded-[3px]">
                <Card padding="lg">
                    <Heading level={2} size="sm">Resources</Heading>
                    <div class="mt-4 space-y-4">
                        {#each ["CPU", "Memory"] as label (label)}
                            <div>
                                <span
                                    class="mb-1.5 block font-mono text-xs tracking-wide text-on-surface-muted"
                                >
                                    {label}
                                </span>
                                {@render bar("h-11 w-full")}
                            </div>
                        {/each}
                    </div>
                    <div class="mt-2 space-y-2">
                        {@render bar("h-2.5 w-24")}
                        {@render bar("h-3 w-28")}
                    </div>
                </Card>
            </div>

            <div class="lift relative grid rounded-[3px]">
                <Card padding="lg">
                    <div class="flex min-h-5 items-center justify-between gap-3">
                        <Heading level={2} size="sm">Recent activity</Heading>
                        {@render bar("h-3 w-14")}
                    </div>
                    <div class="mt-4 space-y-1.5">
                        {#each [0, 1, 2, 3, 4] as i (i)}
                            <div class="-mx-2.5 flex items-start gap-3 p-2.5">
                                {@render bar("size-8 shrink-0")}
                                <div class="flex-1 space-y-2 pt-0.5">
                                    {@render bar("h-3 w-4/5")}
                                    {@render bar("h-2.5 w-1/2")}
                                </div>
                            </div>
                        {/each}
                    </div>
                </Card>
            </div>
        </div>
    </div>

    <div class="lift relative grid rounded-[3px]">
        <Card padding="lg">
            <Heading level={2} size="sm">Tasks</Heading>
            <div class="mt-4 space-y-2">
                {#each [0, 1, 2, 3] as i (i)}
                    <div class="space-y-2 rounded-[3px] px-4 py-3 bevel-neutral">
                        {@render bar("h-3.5 w-48")}
                        {@render bar("h-2.5 w-96 max-w-full")}
                    </div>
                {/each}
            </div>
        </Card>
    </div>
</PageContainer>
