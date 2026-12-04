// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger" | "success";
export type ButtonSize = "xs" | "sm" | "md" | "lg";

export const BUTTON_BASE = `
    group
    inline-flex items-center justify-center gap-2
    font-mono font-medium tracking-normal
    cursor-pointer select-none border
    focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2
    disabled:opacity-50 disabled:cursor-not-allowed
    active:translate-y-px
`;

// Every variant is a soft bevel (DESIGN.md "Buttons"): tinted glass in the tone,
// never a solid fill. The filled ones get a stronger tint so the action that
// matters still reads first; hover deepens it.
export const BUTTON_VARIANTS: Record<ButtonVariant, string> = {
    primary: `
        text-primary border-transparent font-semibold bevel-primary bevel-strong
        hover:bevel-stronger
    `,
    secondary: `
        text-on-surface border-transparent bevel-neutral
        hover:text-primary hover:bevel-primary
    `,
    ghost: `
        bg-transparent text-on-surface-muted border-transparent
        hover:bevel-neutral hover:text-on-surface
    `,
    danger: `
        text-danger-soft-text border-transparent font-semibold bevel-danger-soft-text bevel-strong
        hover:bevel-stronger
    `,
    success: `
        text-success-soft-text border-transparent font-semibold bevel-success-soft-text bevel-strong
        hover:bevel-stronger
    `,
};

/** An icon button in a toolbar (sort, filter, fold, wrap, ⋯), sized by the caller: flat until
 *  hovered, a neutral bevel on hover, a primary bevel while its menu is open
 *  or its setting is on. Same box, hover and press for every one of them. */
export const ICON_BUTTON = `
    inline-flex shrink-0 cursor-pointer items-center justify-center gap-1 rounded-[3px]
    text-on-surface-muted hover:bevel-neutral hover:text-on-surface active:translate-y-px
    focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2
`;
export const ICON_BUTTON_ON = "bevel-primary text-primary hover:bevel-primary hover:text-primary";

export const BUTTON_SIZES: Record<ButtonSize, string> = {
    xs: "text-xs px-2.5 py-1 rounded-[3px]",
    sm: "text-sm px-3 py-1.5 rounded-[3px]",
    md: "text-sm px-4 py-2 rounded-[3px]",
    lg: "text-base px-6 py-2.5 rounded-[3px]",
};
