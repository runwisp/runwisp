<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { CircleAlert, Clock } from "@lucide/svelte";
    import { formatDurationExact, parseDuration } from "../utils/format.js";
    import FormField from "./FormField.svelte";
    import { inputClasses, type InputSize } from "./input-styles.js";

    interface Props {
        id?: string;
        value?: number | null;
        label?: string;
        hint?: string;
        error?: string;
        disabled?: boolean;
        class?: string;
        placeholder?: string;
        size?: InputSize;
    }

    let {
        id,
        value = $bindable(),
        label,
        hint,
        error = $bindable(),
        disabled = false,
        class: className = "",
        placeholder = "e.g. 5m 30s",
        size = "md",
        ...restProps
    }: Props = $props();

    const generatedId = $props.id();
    const inputId = $derived(id ?? generatedId);

    let textValue = $state("");
    let parsedHuman = $state("");
    let isFocused = $state(false);

    const showParsed = $derived(isFocused && Boolean(parsedHuman));

    $effect(() => {
        if (!isFocused) {
            textValue = value != null ? formatDurationExact(value) : "";
        }
    });

    function handleInput(e: Event & { currentTarget: EventTarget & HTMLInputElement }) {
        const val = e.currentTarget.value;
        textValue = val;

        const msValue = parseDuration(val);
        value = msValue;

        if (msValue !== null) {
            parsedHuman = formatDurationExact(msValue);
            if (error) error = undefined;
        } else {
            parsedHuman = "";
        }
    }

    function handleFocus() {
        isFocused = true;
    }

    function handleBlur() {
        isFocused = false;
        parsedHuman = "";
    }
</script>

<FormField
    id={inputId}
    {label}
    hint={showParsed ? undefined : hint}
    error={showParsed ? undefined : error}
    class={className}
>
    <div class="group relative">
        <div
            class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-on-surface-faint group-focus-within:text-primary"
        >
            <Clock size={16} />
        </div>

        <input
            id={inputId}
            type="text"
            class="
                {inputClasses(size, Boolean(error))}
                pl-10
                {error ? 'pr-10' : ''}
            "
            {disabled}
            value={textValue}
            {placeholder}
            oninput={handleInput}
            onfocus={handleFocus}
            onblur={handleBlur}
            aria-invalid={error ? "true" : undefined}
            {...restProps}
        />

        {#if error}
            <div
                class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-danger-soft-text"
            >
                <CircleAlert size={18} />
            </div>
        {/if}
    </div>

    {#if showParsed}
        <p class="font-sans text-xs font-medium text-primary">
            {parsedHuman}
        </p>
    {/if}
</FormField>
