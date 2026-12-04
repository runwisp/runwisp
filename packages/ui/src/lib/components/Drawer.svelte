<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import { X } from "@lucide/svelte";
    import Heading from "./Heading.svelte";
    import { ICON_BUTTON } from "./button-styles.js";
    import { trapFocus } from "../actions/focusTrap.js";
    import { modalDialogHandlers, showModal } from "../actions/modal-dialog.js";
    import { fade, fly } from "svelte/transition";

    type Side = "left" | "right" | "top" | "bottom";
    type DrawerSize = "sm" | "md" | "lg" | "xl";

    interface Props {
        open?: boolean;
        side?: Side;
        size?: DrawerSize;
        title?: string;
        closable?: boolean;
        onClose?: () => void;
        header?: Snippet;
        footer?: Snippet;
        children?: Snippet;
        class?: string;
    }

    let {
        open = $bindable(false),
        side = "right",
        size = "md",
        title,
        closable = true,
        onClose,
        header,
        footer,
        children,
        class: className = "",
    }: Props = $props();

    const titleId = $props.id();

    const sizeValues: Record<DrawerSize, string> = {
        sm: "320px",
        md: "400px",
        lg: "560px",
        xl: "720px",
    };

    const isHorizontal = $derived(side === "left" || side === "right");

    const panelStyle = $derived(
        isHorizontal
            ? `width: ${sizeValues[size]}; max-width: calc(100vw - 16px);`
            : `height: ${sizeValues[size]}; max-height: calc(100vh - 16px);`,
    );

    const positionClasses: Record<Side, string> = {
        left: "inset-y-2 left-2",
        right: "inset-y-2 right-2",
        top: "inset-x-2 top-2",
        bottom: "inset-x-2 bottom-2",
    };

    const flyParams: Record<Side, { x?: number; y?: number }> = {
        left: { x: -320 },
        right: { x: 320 },
        top: { y: -320 },
        bottom: { y: 320 },
    };

    function handleClose() {
        open = false;
        onClose?.();
    }

    const dialogHandlers = modalDialogHandlers({
        closable: () => closable,
        isOpen: () => open,
        close: handleClose,
    });
</script>

{#if open}
    <dialog
        use:showModal
        {...dialogHandlers}
        aria-labelledby={title ? titleId : undefined}
        class="fixed inset-0 m-0 h-full max-h-none w-full max-w-none border-0 bg-transparent p-0 text-inherit backdrop:bg-transparent"
    >
        <div
            class="pointer-events-none absolute inset-0 z-0 bg-backdrop backdrop-blur-sm"
            aria-hidden="true"
            transition:fade={{ duration: 150 }}
        ></div>

        <div
            use:trapFocus
            class="
                absolute z-10 flex flex-col
                rounded-[3px] border border-outline bg-surface-overlay shadow-lg
                {positionClasses[side]}
                {className}
            "
            style={panelStyle}
            transition:fly={{ ...flyParams[side], duration: 250 }}
        >
            {#if header}
                <div class="px-6 pt-5">
                    {@render header()}
                </div>
            {:else if title || closable}
                <div
                    class="flex items-start justify-between gap-4 px-6 pt-5 {children || footer
                        ? ''
                        : 'pb-5'}"
                >
                    <div>
                        {#if title}
                            <Heading level={2} size="lg" id={titleId}>{title}</Heading>
                        {/if}
                    </div>
                    {#if closable}
                        <button
                            onclick={handleClose}
                            class="{ICON_BUTTON} -m-1.5 p-1.5"
                            aria-label="Close"
                        >
                            <X size={18} />
                        </button>
                    {/if}
                </div>
            {/if}

            {#if children}
                <div class="flex-1 overflow-y-auto px-6 pt-4 {footer ? '' : 'pb-5'}">
                    {@render children()}
                </div>
            {/if}

            {#if footer}
                <div class="px-6 pt-5 pb-5">
                    {@render footer()}
                </div>
            {/if}
        </div>
    </dialog>
{/if}
