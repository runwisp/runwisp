// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import { ansiLineToHtml, visibleColumns, wrappedRows } from "./ansi.js";

describe("ansiLineToHtml", () => {
    it("passes plain text through unchanged", () => {
        expect(ansiLineToHtml("hello world")).toBe("hello world");
    });

    it("maps standard foreground codes to theme tokens", () => {
        expect(ansiLineToHtml("\x1b[31merror\x1b[0m")).toBe(
            '<span style="color:var(--rw-ansi-red)">error</span>',
        );
        expect(ansiLineToHtml("\x1b[32mok\x1b[0m")).toBe(
            '<span style="color:var(--rw-ansi-green)">ok</span>',
        );
        expect(ansiLineToHtml("\x1b[36minfo\x1b[0m")).toBe(
            '<span style="color:var(--rw-ansi-cyan)">info</span>',
        );
    });

    it("maps bright foreground codes to bright theme tokens", () => {
        expect(ansiLineToHtml("\x1b[91mwarn\x1b[0m")).toBe(
            '<span style="color:var(--rw-ansi-bright-red)">warn</span>',
        );
        expect(ansiLineToHtml("\x1b[97mtext\x1b[0m")).toBe(
            '<span style="color:var(--rw-ansi-bright-white)">text</span>',
        );
    });

    it("maps background codes to theme tokens", () => {
        expect(ansiLineToHtml("\x1b[41mfail\x1b[0m")).toBe(
            '<span style="background-color:var(--rw-ansi-red)">fail</span>',
        );
    });

    it("escapes HTML in log content", () => {
        expect(ansiLineToHtml("<script>alert(1)</script>")).toBe(
            "&lt;script&gt;alert(1)&lt;/script&gt;",
        );
    });

    it("does not leak colour state between calls", () => {
        // An unterminated colour in one line must not affect the next.
        ansiLineToHtml("\x1b[31munclosed red");
        expect(ansiLineToHtml("plain")).toBe("plain");
    });
});

describe("visibleColumns", () => {
    it("counts plain characters", () => {
        expect(visibleColumns("hello")).toBe(5);
        expect(visibleColumns("")).toBe(0);
    });

    it("ignores ANSI escape sequences", () => {
        expect(visibleColumns("\x1b[31merror\x1b[0m")).toBe(5);
        expect(visibleColumns("\x1b[1;36minfo\x1b[0m done")).toBe(9);
    });

    it("charges tabs the full tab width", () => {
        expect(visibleColumns("\t")).toBe(8);
        expect(visibleColumns("ab\tcd")).toBe(12);
    });

    it("counts CJK and emoji as two columns", () => {
        expect(visibleColumns("日本語 ok")).toBe(9);
        expect(visibleColumns("🚀 done")).toBe(7);
        expect(visibleColumns("─│ žluťoučký →")).toBe(14);
    });
});

describe("wrappedRows", () => {
    it("breaks at the last column, wherever that is in a word", () => {
        expect(wrappedRows("", 10)).toBe(1);
        expect(wrappedRows("a".repeat(10), 10)).toBe(1);
        expect(wrappedRows("a".repeat(11), 10)).toBe(2);
        expect(wrappedRows("aaaaaa bbbbbb cccccc", 10)).toBe(2);
        expect(wrappedRows("\x1b[31m" + "a".repeat(10) + "\x1b[0m", 10)).toBe(1);
    });

    it("moves a wide character that doesn't fit to the next row", () => {
        // Two fit in 5 columns, not two and a half.
        expect(wrappedRows("日本語日本", 5)).toBe(3);
    });
});
