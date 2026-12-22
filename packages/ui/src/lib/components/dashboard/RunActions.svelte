<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import {
        ChevronDown,
        Download,
        Ellipsis,
        Maximize2,
        Play,
        RotateCw,
        Search,
        Square,
        TextWrap,
        Trash,
    } from "@lucide/svelte";
    import type { Snippet } from "svelte";
    import AlertDialog from "../AlertDialog.svelte";
    import Dropdown from "../Dropdown.svelte";
    import { ICON_BUTTON, ICON_BUTTON_ON } from "../button-styles.js";
    import Popover from "../Popover.svelte";
    import { runLogDownloadUrl } from "./run-helpers.js";

    let {
        runId,
        taskName,
        isRunning,
        canDelete,
        onRun,
        onRunAgain,
        onStop,
        onDelete,
        stopLabel = "Stop",
        wrap,
        onToggleWrap,
        onExpand,
        onFind,
        view,
        onView,
        facts,
    }: {
        runId: string;
        taskName: string;
        isRunning: boolean;
        canDelete: boolean;
        onRun: (() => void) | undefined;
        onRunAgain: (() => void) | undefined;
        onStop: ((runId: string) => void) | undefined;
        onDelete: ((runId: string) => void) | undefined;
        stopLabel?: string | undefined;
        // Console controls: the console has no toolbar of its own, so its
        // view toggles sit here beside the run's actions.
        wrap: boolean;
        onToggleWrap: () => void;
        onExpand: () => void;
        // Opens find in this run's log; omitted when the log isn't searchable.
        onFind: (() => void) | undefined;
        // Which body is open, for a run that has both; undefined when it only
        // has a log. The console's controls go with the log.
        view: "chat" | "log" | undefined;
        onView: (view: "chat" | "log") => void;
        // The header's facts that didn't fit on its line, atop the ⋯ menu.
        facts: Snippet | undefined;
    } = $props();

    let confirmDeleteOpen = $state(false);

    // The rarely used, run-level extras fold into one ⋯ menu.
    let menu = $derived([
        ...(onFind && view !== "chat"
            ? [{ label: "Find in log", icon: Search, title: "Ctrl+F", onClick: onFind }]
            : []),
        {
            label: "Download log",
            icon: Download,
            href: runLogDownloadUrl(runId),
            download: `${taskName}-${runId}.log`,
            title: "The full log, rotated and current parts as one file",
        },
        ...(canDelete && onDelete
            ? [
                  { divider: true },
                  {
                      label: "Delete run",
                      icon: Trash,
                      danger: true,
                      onClick: () => (confirmDeleteOpen = true),
                  },
              ]
            : []),
    ]);
    // Dropdown half of the Run split button (the "reuse parameters" variant).
    let runMenuOpen = $state(false);
</script>

<!-- Run-level actions: run (split) · stop, then the console's view toggles
     (wrap, expand) and a ⋯ menu with find, download and delete. Task-level
     ones (pause, service start/stop/restart) live on the task header. -->
<div class="flex flex-wrap items-center gap-2">
    {#if onRun}
        <!-- Split button: Run (defaults) + an arrow for the reuse-parameters
                 variant, shown only when there is one. -->
        <div class="inline-flex overflow-hidden rounded-[3px] bevel-primary bevel-strong">
            <button
                type="button"
                onclick={() => onRun()}
                title="Run this task now with default options"
                class="inline-flex h-9 cursor-pointer items-center gap-1.5 px-3 font-mono text-sm font-semibold text-primary hover:bevel-primary hover:bevel-stronger active:translate-y-px"
            >
                <Play size={15} fill="currentColor" stroke="none" />
                <span class="@max-xs:hidden">Run</span>
            </button>
            {#if onRunAgain}
                <Popover bind:open={runMenuOpen} placement="bottom-end">
                    {#snippet trigger()}
                        <span
                            class="flex h-9 cursor-pointer items-center border-l border-primary-soft-border px-2 text-primary hover:bevel-primary hover:bevel-stronger"
                            title="More run options"
                            aria-label="More run options"
                        >
                            <ChevronDown size={15} />
                        </span>
                    {/snippet}
                    <button
                        type="button"
                        onclick={() => {
                            runMenuOpen = false;
                            onRunAgain();
                        }}
                        class="flex w-56 items-start gap-2.5 text-left"
                    >
                        <RotateCw size={15} class="mt-0.5 shrink-0 text-on-surface-muted" />
                        <span class="flex flex-col">
                            <span class="font-mono text-sm font-medium text-on-surface">
                                Run again
                            </span>
                            <span class="text-xs text-on-surface-muted">
                                Reuse this run's parameters
                            </span>
                        </span>
                    </button>
                </Popover>
            {/if}
        </div>
    {/if}
    {#if onRunAgain && !onRun && !isRunning}
        <!-- No Run button here (the page has its own), so re-running with this
             run's parameters stands alone. -->
        <button
            type="button"
            onclick={() => onRunAgain()}
            title="Run again, reusing this run's parameters"
            aria-label="Run again"
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-[3px] px-3 font-mono text-sm font-medium text-primary bevel-primary hover:bevel-primary-soft-text active:translate-y-px @max-md:px-2.5"
        >
            <RotateCw size={15} />
            <span class="@max-md:hidden">Run again</span>
        </button>
    {/if}
    {#if isRunning && onStop}
        <button
            type="button"
            onclick={() => onStop(runId)}
            aria-label={stopLabel}
            class="inline-flex h-9 cursor-pointer items-center gap-1.5 rounded-[3px] px-3 font-mono text-sm font-medium text-danger-surface bevel-danger-surface hover:bevel-danger-soft-text active:translate-y-px"
        >
            <Square size={15} fill="currentColor" stroke="none" />
            <span class="@max-xs:hidden">{stopLabel}</span>
        </button>
    {/if}
    <div class="flex items-center gap-0.5">
        {#if view}
            {#each [["chat", "Chat"], ["log", "Log"]] as const as [id, label] (id)}
                <button
                    type="button"
                    onclick={() => onView(id)}
                    class="{ICON_BUTTON} h-8 px-2.5 font-mono text-[13px] leading-5 {view === id
                        ? ICON_BUTTON_ON
                        : ''}"
                    aria-pressed={view === id}
                >
                    {label}
                </button>
            {/each}
        {/if}
        {#if view !== "chat"}
            <button
                type="button"
                onclick={onToggleWrap}
                class="{ICON_BUTTON} p-2 {wrap ? ICON_BUTTON_ON : ''}"
                title={wrap ? "Unwrap lines" : "Wrap long lines"}
                aria-pressed={wrap}
                aria-label="Toggle line wrapping"
            >
                <TextWrap size={16} />
            </button>
            <button
                type="button"
                onclick={onExpand}
                class="{ICON_BUTTON} p-2"
                title="Maximize console · F"
                aria-label="Maximize console"
            >
                <Maximize2 size={16} />
            </button>
        {/if}
        <Dropdown items={menu} header={facts} triggerLabel="More run actions">
            {#snippet trigger()}<Ellipsis size={16} />{/snippet}
        </Dropdown>
    </div>
</div>

<AlertDialog
    bind:open={confirmDeleteOpen}
    title="Delete this run?"
    description="Its captured output is removed from disk. This can't be undone."
    confirmLabel="Delete run"
    confirmIcon={Trash}
    onConfirm={() => onDelete?.(runId)}
/>
