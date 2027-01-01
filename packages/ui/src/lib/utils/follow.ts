// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

/**
 * Whether a view that keeps up with growing content still does after a scroll
 * event. Content can arrive between scrolling to the end and the event, so being
 * short of the end only means the reader left it if they moved up. Content that
 * shrinks moves them up too, but to its very end.
 */
export function followsEnd(
    el: Pick<HTMLElement, "scrollTop" | "scrollHeight" | "clientHeight">,
    lastTop: number,
    following: boolean,
    slack: number,
): boolean {
    const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
    return el.scrollTop < lastTop ? distance <= 1 : following || distance < slack;
}
