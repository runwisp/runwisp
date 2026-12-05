<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import { CaseSensitive, ChevronDown, ChevronUp, Regex, Search, X } from "@lucide/svelte";
    import type { LogFind } from "./log-find.svelte.js";

    let {
        find,
        input = $bindable(null),
        onClose,
    }: {
        find: LogFind;
        input?: HTMLInputElement | null;
        onClose: () => void;
    } = $props();

    const count = $derived(find.matches.length);
    const noMatches = $derived(find.status === "done" && count === 0 && find.query !== "");
    const label = $derived.by(() => {
        if (!find.query) return "";
        if (find.status === "error") return find.error ?? "Search failed";
        if (find.status === "searching" && count === 0) return "Searching…";
        if (noMatches) return "No matches";
        const position = find.index >= 0 ? (find.index + 1).toLocaleString() : "–";
        return `${position} of ${count.toLocaleString()}${find.capped ? "+" : ""}`;
    });

    // What a key does in the find box. Shift+Home/End are left to the input
    // so they still select text.
    function keyAction(e: KeyboardEvent): (() => void) | undefined {
        const plain: Record<string, () => void> = {
            Enter: () => (e.shiftKey ? find.prev() : find.next()),
            PageUp: () => find.page(-1),
            PageDown: () => find.page(1),
            ...(e.shiftKey ? {} : { Home: () => find.first(), End: () => find.last() }),
        };
        if (!e.altKey) return plain[e.key];
        if (e.code === "KeyC") return () => (find.caseSensitive = !find.caseSensitive);
        if (e.code === "KeyR") return () => (find.regex = !find.regex);
        return undefined;
    }

    function onKeydown(e: KeyboardEvent) {
        if (e.key === "Escape") {
            // Stop here so a maximized console stays maximized.
            e.stopPropagation();
            onClose();
            return;
        }
        const action = keyAction(e);
        if (!action) return;
        e.preventDefault();
        action();
    }

    function keepFocus(e: MouseEvent) {
        if (e.target instanceof Element && e.target.closest("button")) e.preventDefault();
    }

    const invalid = $derived(noMatches || find.status === "error");

    // Toggles sit inside the field, VS Code style: a quiet glyph that fills
    // with the accent when on.
    const toggleClass = (on: boolean) =>
        `flex size-6 shrink-0 items-center justify-center console-button ${on ? "console-button-on" : ""}`;
    const iconButton = "flex size-6 shrink-0 items-center justify-center console-button";
</script>

<!-- A frosted card floating over the top right of the log, like the status
     card at its foot, below any chrome over the console's top (--rw-console-top). Mouse clicks on the bar's buttons leave focus in the
     input, so typing carries on; keyboard users still tab to them. -->
<div
    onmousedown={keepFocus}
    class="absolute inset-x-2 top-[calc(var(--rw-console-top,0px)+8px)] z-20 flex items-center gap-2 rounded-[3px] frost py-1.5 pr-1.5 pl-1.5 font-mono text-[11.5px] text-[var(--rw-con-dim)] shadow-float md:left-auto md:w-[34rem]"
    role="search"
>
    <!-- A soft well in the card, no ring: the box only opens focused, so the
         caret is the focus cue. It tints red when nothing matches. -->
    <div
        class="flex h-7 min-w-0 flex-1 items-center gap-1.5 rounded-[3px] pr-0.5 pl-2 shadow-[inset_0_1px_0_rgb(0_0_0/0.05)] {invalid
            ? 'bg-[color-mix(in_srgb,var(--rw-con-bad)_12%,transparent)]'
            : 'bg-[color-mix(in_srgb,var(--rw-con-text)_7%,transparent)]'}"
    >
        <Search size={13} class="shrink-0 opacity-60" />
        <input
            bind:this={input}
            bind:value={find.query}
            onkeydown={onKeydown}
            type="text"
            spellcheck="false"
            autocomplete="off"
            placeholder="Find in this log"
            aria-label="Find in this log"
            aria-invalid={invalid}
            class="h-full min-w-0 flex-1 border-0 bg-transparent p-0 font-mono text-[12px] outline-none! placeholder:text-[var(--rw-con-gutter)] focus:[box-shadow:none] {invalid
                ? 'text-[var(--rw-con-bad)]'
                : 'text-[var(--rw-con-text)]'}"
        />
        <button
            type="button"
            class={toggleClass(find.caseSensitive)}
            aria-pressed={find.caseSensitive}
            aria-label="Match case"
            title="Match case (Alt+C)"
            onclick={() => (find.caseSensitive = !find.caseSensitive)}
        >
            <CaseSensitive size={15} />
        </button>
        <button
            type="button"
            class={toggleClass(find.regex)}
            aria-pressed={find.regex}
            aria-label="Regular expression"
            title="Regular expression (Alt+R)"
            onclick={() => (find.regex = !find.regex)}
        >
            <Regex size={14} />
        </button>
    </div>
    <span
        class="min-w-[9ch] truncate whitespace-nowrap tabular-nums {invalid
            ? 'text-[var(--rw-con-bad)]'
            : ''}"
        aria-live="polite"
        data-testid="log-find-count"
    >
        {label}
    </span>
    <div class="flex shrink-0 items-center">
        <button
            type="button"
            class={iconButton}
            disabled={count === 0}
            aria-label="Previous match"
            title="Previous match (Shift+Enter)"
            onclick={() => find.prev()}
        >
            <ChevronUp size={15} />
        </button>
        <button
            type="button"
            class={iconButton}
            disabled={count === 0}
            aria-label="Next match"
            title="Next match (Enter)"
            onclick={() => find.next()}
        >
            <ChevronDown size={15} />
        </button>
    </div>
    <button
        type="button"
        class={iconButton}
        aria-label="Close find"
        title="Close (Esc)"
        onclick={onClose}
    >
        <X size={15} />
    </button>
</div>
