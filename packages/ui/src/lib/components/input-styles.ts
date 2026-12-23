// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

export type InputSize = "sm" | "md" | "lg";

const BASE = `
    w-full rounded-[3px] border font-mono
    bg-surface-raised text-on-surface placeholder:text-on-surface-faint
    focus:outline-none focus:border-ring focus:ring-1 focus:ring-ring
    disabled:bg-surface-sunken disabled:text-on-surface-muted disabled:cursor-not-allowed
`;

const SIZES: Record<InputSize, string> = {
    sm: "text-sm px-3 py-1.5",
    md: "text-sm px-3.5 py-2",
    lg: "text-base px-4 py-2.5",
};

const NORMAL_BORDER = "border-outline hover:border-outline-hover shadow-sm";
const ERROR_BORDER = "border-danger-surface focus:border-danger-surface focus:ring-danger-surface";

/** Classes of a one-line text field; the caller adds the icon padding. */
export function inputClasses(size: InputSize, hasError: boolean): string {
    return `${BASE} ${SIZES[size]} ${hasError ? ERROR_BORDER : NORMAL_BORDER}`;
}
