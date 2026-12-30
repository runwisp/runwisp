// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Picks the docs pages a mistyped or outdated address most likely meant.

export type PageLink = { href: string; label: string };

const MIN_SCORE = 0.4;
// Words sharing fewer letter pairs than this only look alike by chance.
const MIN_SIMILARITY = 0.55;
// A match this far behind the best one is noise beside it.
const MIN_SHARE_OF_BEST = 0.75;
// The address is what was mistyped, so a page's own address outranks its label.
const LABEL_WEIGHT = 0.9;

function words(text: string): string[] {
    return text.toLowerCase().match(/[a-z0-9]+/g) ?? [];
}

function pairs(text: string): Set<string> {
    return new Set(Array.from({ length: text.length - 1 }, (_, i) => text.slice(i, i + 2)));
}

// Dice coefficient over letter pairs: 1 is the same word, 0 no likeness.
function similarity(a: string, b: string): number {
    if (a === b) return 1;
    if (a.length < 2 || b.length < 2) return 0;
    const left = pairs(a);
    const right = pairs(b);
    const shared = [...left].filter((pair) => right.has(pair)).length;
    const dice = (2 * shared) / (left.size + right.size);
    return dice < MIN_SIMILARITY ? 0 : dice;
}

function segmentScore(segment: string[], page: PageLink): number {
    const inHref = words(page.href);
    const inLabel = words(page.label);
    const best = segment.map((word) =>
        Math.max(
            0,
            ...inHref.map((w) => similarity(word, w)),
            ...inLabel.map((w) => LABEL_WEIGHT * similarity(word, w)),
        ),
    );
    const mean = best.reduce((sum, score) => sum + score, 0) / best.length;
    // `run-task` against `runtask`: the same name, split differently.
    const slug = page.href.split("/").findLast((part) => part !== "") ?? "";
    return Math.max(mean, similarity(segment.join(""), words(slug).join("")));
}

export function closestPages(path: string, pages: PageLink[], limit: number): PageLink[] {
    const segments = path
        .replace(/(\/index)?\.(html?|mdx?)$/i, "")
        .split("/")
        .map(words)
        .filter((segment) => segment.length > 0);
    const last = segments.pop();
    if (!last) return [];

    // The last part names the page; the folders before it only break near ties.
    const score = (page: PageLink) => {
        const folders = segments.map((segment) => segmentScore(segment, page));
        const total = folders.reduce((sum, s) => sum + s, 0);
        return (3 * segmentScore(last, page) + total) / (3 + folders.length);
    };
    // API pages are labelled with whole sentences, which match almost anything.
    const isApi = (href: string) => href.startsWith("/api/");
    // The sort is stable, so equal matches keep the sidebar's order.
    const matches = pages
        .filter((page) => isApi(path) || !isApi(page.href))
        .map((page) => ({ page, score: score(page) }))
        .sort((a, b) => b.score - a.score);
    const cutoff = Math.max(MIN_SCORE, MIN_SHARE_OF_BEST * (matches[0]?.score ?? 0));
    return matches
        .filter((match) => match.score >= cutoff)
        .slice(0, limit)
        .map((match) => match.page);
}
