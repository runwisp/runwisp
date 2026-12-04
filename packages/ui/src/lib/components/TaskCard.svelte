<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";

    type TaskCardAccent = "danger" | "wisp" | "aurora";

    interface Props {
        accent?: TaskCardAccent;
        onclick?: () => void;
        children: Snippet;
        class?: string;
    }

    let { accent = "wisp", onclick, children, class: className = "" }: Props = $props();

    // A card is a soft bevel (DESIGN.md "Badges"): "danger" is an alarm, so it
    // carries the tint; the others are neutral keys that lift to teal on hover
    // and leave state to their content (a status dot, a badge).
    const accentClasses: Record<TaskCardAccent, string> = {
        danger: "bevel-danger-soft-text hover:bevel-danger-surface",
        wisp: "bevel-neutral hover:bevel-primary",
        aurora: "bevel-neutral hover:bevel-primary",
    };
</script>

<button
    type="button"
    class="group w-full rounded-[3px] p-3 text-left {accentClasses[accent]} {className}"
    {onclick}
>
    {@render children()}
</button>
