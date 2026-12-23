<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Run } from "@runwisp/common";
    import { formatFullDateTime, formatTimeHM } from "../../utils/format.js";
    import { groupSkips, skipGroupPace, skipStreakCadence } from "./run-helpers.js";

    let {
        run,
        fetchStreak,
        onOpenRun,
    }: {
        /** A skipped run with a streakId. */
        run: Run;
        /** Every run of a streak, newest first, at most `limit`. */
        fetchStreak: (streakId: string) => Promise<{ runs: Run[]; total: number }>;
        /** Shows one of the streak's runs in the panel. */
        onOpenRun: (run: Run) => void;
    } = $props();

    let members = $state<{ runs: Run[]; total: number } | undefined>(undefined);

    // Refetch when the streak or its newest run changes (a live skip joins it).
    $effect(() => {
        const streakId = run.streakId;
        void run.skipStreak?.lastAt;
        members = undefined;
        if (!streakId) return;
        let stale = false;
        fetchStreak(streakId)
            .then((res) => {
                if (!stale) members = res;
            })
            .catch(() => {
                // The run's own panel still shows; the streak just isn't listed.
            });
        return () => {
            stale = true;
        };
    });

    const groups = $derived(members ? groupSkips(members.runs) : []);
    const first = $derived(groups[0]?.runs[0]);
    const last = $derived(groups.at(-1)?.runs.at(-1));
    const cadence = $derived(
        members && first && last
            ? skipStreakCadence({
                  count: members.runs.length,
                  firstAt: first.createdAt,
                  lastAt: last.createdAt,
              })
            : undefined,
    );
</script>

{#if members && members.runs.length > 1 && first && last}
    <section
        class="shrink-0 rounded-[3px] frost px-[18px] py-3 font-mono text-[12px] text-on-surface-muted shadow-float"
        data-testid="skip-streak"
    >
        <p class="mb-1.5 text-on-surface">
            Skipped {String(members.total)}× between {formatTimeHM(first.createdAt)} and {formatTimeHM(
                last.createdAt,
            )}{cadence ? ", " + cadence : ""}{members.total > members.runs.length
                ? " (newest " + String(members.runs.length) + " listed)"
                : ""}
        </p>
        <ul class="flex max-h-48 flex-col gap-1 overflow-y-auto">
            {#each groups as group (group.runs[0]?.id)}
                {const start = $derived(group.runs[0])}
                {const end = $derived(group.runs.at(-1))}
                {#if start && end}
                    <li>
                        {#if group.runs.length === 1}
                            {@render stamp(start)}
                            {#if group.reason}<span> · {group.reason}</span>{/if}
                        {:else}
                            <details>
                                <summary class="cursor-pointer">
                                    {formatTimeHM(start.createdAt)} → {formatTimeHM(end.createdAt)}
                                    · {skipGroupPace(group)}{group.reason
                                        ? " · " + group.reason
                                        : ""}
                                </summary>
                                <div class="mt-1 flex flex-wrap gap-x-2 gap-y-0.5 pl-4">
                                    {#each group.runs as member (member.id)}
                                        {@render stamp(member)}
                                    {/each}
                                </div>
                            </details>
                        {/if}
                    </li>
                {/if}
            {/each}
        </ul>
    </section>
{/if}

{#snippet stamp(member: Run)}
    <button
        type="button"
        class="cursor-pointer tabular-nums hover:text-primary {member.id === run.id
            ? 'font-semibold text-on-surface'
            : ''}"
        title={formatFullDateTime(member.createdAt)}
        onclick={() => onOpenRun(member)}
    >
        {formatTimeHM(member.createdAt)}
    </button>
{/snippet}
