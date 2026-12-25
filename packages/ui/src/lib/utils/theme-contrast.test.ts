// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(`../${file}`, import.meta.url), "utf8");
const css = read("theme-tokens.css") + read("theme-palettes.css");

function token(selector: string, name: string): string {
    const start = css.indexOf(`${selector} {`);
    const block = css.slice(start, css.indexOf("\n}", start));
    const hex = new RegExp(`--rw-${name}: (#[0-9a-f]{6});`).exec(block)?.[1];
    if (start < 0 || !hex) throw new Error(`no hex --rw-${name} in ${selector}`);
    return hex;
}

function luminance(hex: string): number {
    const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
        const c = parseInt(hex.slice(i, i + 2), 16) / 255;
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
    const [x, y] = [luminance(a), luminance(b)];
    return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

describe.each([
    ["light", ":root", 6.5, 4.5],
    ["dark", ':root[data-theme="dark"]', 6.5, 4.5],
    ["solarized light", ':root[data-palette="solarized"]', 6, 4.5],
    ["solarized dark", ':root.dark[data-palette="solarized"]', 6.5, 4.5],
    ["high contrast light", ':root[data-palette="contrast"]', 7, 7],
    ["high contrast dark", ':root.dark[data-palette="contrast"]', 7, 7],
])("%s text", (_name, selector, muted, faint) => {
    it.each(["surface", "surface-raised", "surface-sunken"])("is readable on %s", (surface) => {
        const ground = token(selector, surface);
        expect(contrast(token(selector, "on-surface-muted"), ground)).toBeGreaterThanOrEqual(muted);
        expect(contrast(token(selector, "on-surface-faint"), ground)).toBeGreaterThanOrEqual(faint);
    });
});
