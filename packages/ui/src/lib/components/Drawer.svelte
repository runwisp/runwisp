<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import DialogBody from "./DialogBody.svelte";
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
            class="pointer-events-none absolute inset-0 z-0 scrim"
            aria-hidden="true"
            transition:fade={{ duration: 150 }}
        ></div>

        <div
            use:trapFocus
            class="
                absolute z-10 flex flex-col
                rounded-[3px] glass
                {positionClasses[side]}
                {className}
            "
            style={panelStyle}
            transition:fly={{ ...flyParams[side], duration: 250 }}
        >
            <DialogBody
                {title}
                {titleId}
                {closable}
                onClose={handleClose}
                {header}
                {footer}
                {children}
            />
        </div>
    </dialog>
{/if}
