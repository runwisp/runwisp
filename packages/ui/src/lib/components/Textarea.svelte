<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { HTMLTextareaAttributes } from "svelte/elements";
    import { CircleAlert } from "@lucide/svelte";

    interface Props extends HTMLTextareaAttributes {
        label?: string;
        hint?: string;
        error?: string;
        resize?: "none" | "vertical" | "horizontal" | "both";
        class?: string;
        value?: string;
    }

    let {
        label,
        hint,
        error,
        disabled = false,
        resize = "vertical",
        class: className = "",
        value = $bindable(""),
        id,
        ...restProps
    }: Props = $props();

    // Without an id the label isn't tied to the field and it has no name.
    const generatedId = $props.id();
    const textareaId = $derived(id ?? generatedId);

    const resizeClasses: Record<string, string> = {
        none: "resize-none",
        vertical: "resize-y",
        horizontal: "resize-x",
        both: "resize",
    };

    const textareaClasses = `
		w-full px-3.5 py-2.5 rounded-[3px] border font-mono
		text-sm bg-surface-raised text-on-surface placeholder:text-on-surface-faint
		focus:outline-none focus:ring-1
		disabled:bg-surface-sunken disabled:text-on-surface-muted disabled:cursor-not-allowed
			`;

    const normalBorder =
        "border-outline hover:border-outline-hover shadow-sm focus:border-ring focus:ring-ring";
    const errorBorder =
        "border-danger-surface focus:border-danger-surface focus:ring-danger-surface";
</script>

<div class="space-y-1.5 {className}">
    {#if label}
        <label class="block font-mono text-xs font-medium text-on-surface-muted" for={textareaId}>
            {label}
        </label>
    {/if}

    <div class="relative">
        <textarea
            class="
					{textareaClasses}
					{error ? errorBorder : normalBorder}
					{resizeClasses[resize]}
				"
            {disabled}
            id={textareaId}
            bind:value
            {...restProps}></textarea>

        {#if error}
            <div class="pointer-events-none absolute top-3 right-3 text-danger-soft-text">
                <CircleAlert size={18} />
            </div>
        {/if}
    </div>

    {#if error}
        <p class="font-sans text-xs text-danger-soft-text">{error}</p>
    {:else if hint}
        <p class="font-sans text-xs text-on-surface-muted">{hint}</p>
    {/if}
</div>
