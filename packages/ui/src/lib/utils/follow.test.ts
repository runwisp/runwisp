// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import { followsEnd } from "./follow.js";

// 1000px of content in a 200px view: its end is at 800.
const at = (scrollTop: number) => ({ scrollTop, scrollHeight: 1000, clientHeight: 200 });

describe("followsEnd", () => {
    it("lets go on the smallest scroll up", () => {
        expect(followsEnd(at(790), 800, true, 40)).toBe(false);
    });

    it("keeps following when content arrived before the event", () => {
        expect(followsEnd(at(500), 400, true, 40)).toBe(true);
    });

    it("keeps following when the content shrank", () => {
        expect(followsEnd(at(800), 900, true, 40)).toBe(true);
    });

    it("follows again once scrolled down to near the end", () => {
        expect(followsEnd(at(700), 600, false, 40)).toBe(false);
        expect(followsEnd(at(770), 600, false, 40)).toBe(true);
    });
});
