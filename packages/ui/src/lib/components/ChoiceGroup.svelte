<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<!--
  A row of small mono buttons that pick one of a few options, the picked one
  pressed: a chart's time range or scale.
-->
<script module lang="ts">
    export interface ChoiceGroupProps<T> {
        /** What the group picks, for screen readers: "Time range". */
        label: string;
        options: readonly { label: string; value: T }[];
        value: T;
        onselect: (value: T) => void;
        class?: string;
    }
</script>

<script lang="ts" generics="T">
    let { label, options, value, onselect, class: className = "" }: ChoiceGroupProps<T> = $props();
</script>

<div class="flex gap-1 font-mono text-[11px] {className}" role="group" aria-label={label}>
    {#each options as option (option.label)}
        <button
            type="button"
            aria-pressed={value === option.value}
            onclick={() => onselect(option.value)}
            class="min-h-6 cursor-pointer rounded-[3px] px-2 py-0.5 text-on-surface-muted hover:text-primary aria-pressed:text-primary aria-pressed:bevel-primary pointer-coarse:min-h-9 pointer-coarse:px-3"
        >
            {option.label}
        </button>
    {/each}
</div>
