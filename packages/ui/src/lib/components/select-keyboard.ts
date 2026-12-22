// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

/**
 * Move the highlighted option in a Select by `delta`, wrapping at both ends.
 * Returns -1 when there are no options. A current index that is out of range
 * (e.g. filtering shrank the list) is treated as no focus: ArrowDown lands on
 * the first option and ArrowUp on the last, instead of producing NaN.
 */
export function moveFocusIndex(current: number, delta: 1 | -1, optionCount: number): number {
    if (optionCount <= 0) return -1;
    const inRange = Number.isInteger(current) && current >= 0 && current < optionCount;
    const base = inRange ? current : delta === 1 ? -1 : optionCount;
    return (base + delta + optionCount) % optionCount;
}
