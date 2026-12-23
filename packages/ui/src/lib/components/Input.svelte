<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import type { HTMLInputAttributes } from "svelte/elements";
    import { CircleAlert } from "@lucide/svelte";
    import FormField from "./FormField.svelte";
    import { inputClasses, type InputSize } from "./input-styles.js";

    interface Props extends Omit<HTMLInputAttributes, "size"> {
        size?: InputSize;
        label?: string;
        hint?: string;
        error?: string | undefined;
        leadingIcon?: Snippet;
        trailingIcon?: Snippet;
        class?: string;
    }

    let {
        size = "md",
        value = $bindable(),
        id,
        label,
        hint,
        error = $bindable(),
        leadingIcon,
        trailingIcon,
        disabled = false,
        class: className = "",
        oninput,
        ...restProps
    }: Props = $props();

    const generatedId = $props.id();
    const inputId = $derived(id ?? generatedId);
</script>

<FormField id={inputId} {label} {hint} {error} class={className}>
    <div class="group relative">
        {#if leadingIcon}
            <div
                class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-on-surface-faint group-focus-within:text-on-surface-muted"
            >
                {@render leadingIcon()}
            </div>
        {/if}

        <input
            id={inputId}
            class="
				{inputClasses(size, Boolean(error))}
				{leadingIcon ? 'pl-10' : ''}
				{trailingIcon || error ? 'pr-10' : ''}
			"
            {disabled}
            bind:value
            aria-invalid={error ? "true" : undefined}
            oninput={(e) => {
                if (error) error = undefined;
                oninput?.(e);
            }}
            {...restProps}
        />

        {#if error}
            <div
                class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-danger-soft-text"
            >
                <CircleAlert size={18} />
            </div>
        {:else if trailingIcon}
            <div
                class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-on-surface-faint group-focus-within:text-on-surface-muted"
            >
                {@render trailingIcon()}
            </div>
        {/if}
    </div>
</FormField>
