<!-- SPDX-FileCopyrightText: PoppyCake, s.r.o. -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

<script lang="ts">
    import type { Snippet } from "svelte";
    import DialogBody from "./DialogBody.svelte";

    interface Props {
        open?: boolean;
        title?: string;
        description?: string | undefined;
        size?: "sm" | "md" | "lg" | "xl" | "full";
        closable?: boolean;
        onClose?: () => void;
        header?: Snippet;
        footer?: Snippet;
        // Explicitly nullable so callers can pass `children={cond ? snip : undefined}`
        // to suppress the padded body band entirely when there's nothing to show.
        children?: Snippet | undefined;
        class?: string;
    }

    import { trapFocus } from "../actions/focusTrap.js";
    import { modalDialogHandlers, showModal } from "../actions/modal-dialog.js";

    let {
        open = $bindable(false),
        title,
        description,
        size = "md",
        closable = true,
        onClose,
        header,
        footer,
        children,
        class: className = "",
    }: Props = $props();

    const titleId = $props.id();

    const sizeClasses: Record<string, string> = {
        sm: "max-w-sm",
        md: "max-w-md",
        lg: "max-w-lg",
        xl: "max-w-xl",
        full: "max-w-4xl",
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
        class="
			fixed inset-0 m-0 flex h-full max-h-none w-full max-w-none
			items-center justify-center border-0 bg-transparent p-4
			text-inherit backdrop:bg-transparent
		"
    >
        <div class="pointer-events-none absolute inset-0 z-0 scrim" aria-hidden="true"></div>

        <div
            use:trapFocus
            class="
				relative z-10 w-full {sizeClasses[size]}
				flex max-h-[90vh] flex-col
				rounded-[3px] glass
				{className}
			"
        >
            <DialogBody
                {title}
                {titleId}
                {description}
                {closable}
                onClose={handleClose}
                {header}
                {footer}
                {children}
            />
        </div>
    </dialog>
{/if}
