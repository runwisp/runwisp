<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    interface Props {
        checked?: boolean;
        disabled?: boolean;
        size?: "sm" | "md" | "lg";
        label?: string;
        description?: string;
        onchange?: (checked: boolean) => void;
        class?: string;
    }

    let {
        checked = $bindable(),
        disabled = false,
        size = "md",
        label,
        description,
        onchange,
        class: className = "",
    }: Props = $props();

    function toggle() {
        if (disabled) return;
        checked = !checked;
        onchange?.(checked);
    }

    // Exact pixel geometry: track = 2 * thumb + 4 (1px border + 1px gap each side),
    // so the thumb travels exactly one thumb width.
    const sizeClasses: Record<
        "sm" | "md" | "lg",
        { track: string; thumb: string; translate: string; text: string }
    > = {
        sm: {
            track: "h-[18px] w-8",
            thumb: "size-3.5",
            translate: "translate-x-3.5",
            text: "text-sm",
        },
        md: {
            track: "h-[22px] w-10",
            thumb: "size-[18px]",
            translate: "translate-x-[18px]",
            text: "text-sm",
        },
        lg: {
            track: "h-7 w-[52px]",
            thumb: "size-6",
            translate: "translate-x-6",
            text: "text-base",
        },
    };

    const sizeConfig = $derived(sizeClasses[size]);
</script>

<label
    class="inline-flex items-start gap-3 {disabled
        ? 'cursor-not-allowed opacity-50'
        : 'cursor-pointer'} {className}"
>
    <button
        type="button"
        role="switch"
        aria-checked={checked}
        aria-label={label ?? description ?? "Toggle"}
        {disabled}
        onclick={toggle}
        class="relative block shrink-0 rounded-[3px] border {sizeConfig.track}
            focus:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2
            {checked
            ? 'border-transparent bevel-primary bevel-stronger'
            : 'border-outline bg-surface-sunken shadow-[inset_0_1px_2px_rgb(0_0_0/0.08)] dark:shadow-[inset_0_1px_2px_rgb(0_0_0/0.4)]'}
            {disabled ? 'cursor-not-allowed' : 'cursor-pointer'}"
    >
        <!-- A key in a slot: a raised white key when off, a solid teal key on
             teal glass when on. It slides, the one motion here, since it shows
             where the state went. -->
        <span
            class="absolute top-px left-px rounded-[2px] transition-transform duration-150 ease-out
                {checked
                ? 'bg-primary keycap'
                : 'border border-outline-hover bg-surface-raised shadow-[inset_0_1px_0_rgb(255_255_255/0.9),0_1px_2px_rgb(16_41_43/0.14)] dark:bg-outline-hover dark:shadow-[inset_0_1px_0_rgb(255_255_255/0.12)]'}
                {sizeConfig.thumb}
                {checked ? sizeConfig.translate : 'translate-x-0'}"
        ></span>
    </button>

    {#if label || description}
        <div class="flex flex-col gap-0.5">
            {#if label}
                <span class="{sizeConfig.text} font-mono font-medium text-on-surface">{label}</span>
            {/if}
            {#if description}
                <span class="text-sm text-on-surface-muted">{description}</span>
            {/if}
        </div>
    {/if}
</label>
