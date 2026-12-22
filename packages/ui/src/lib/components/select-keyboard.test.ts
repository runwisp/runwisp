// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import { moveFocusIndex } from "./select-keyboard.js";

describe("moveFocusIndex", () => {
    it("moves and wraps through the options", () => {
        expect(moveFocusIndex(-1, 1, 3)).toBe(0);
        expect(moveFocusIndex(0, 1, 3)).toBe(1);
        expect(moveFocusIndex(2, 1, 3)).toBe(0);
        expect(moveFocusIndex(0, -1, 3)).toBe(2);
    });

    it("stays -1 when there are no options instead of producing NaN", () => {
        expect(moveFocusIndex(0, 1, 0)).toBe(-1);
        expect(moveFocusIndex(-1, -1, 0)).toBe(-1);
    });

    it("recovers when the focused index is past the filtered list", () => {
        expect(moveFocusIndex(5, 1, 2)).toBe(0);
        expect(moveFocusIndex(5, -1, 2)).toBe(1);
        expect(moveFocusIndex(Number.NaN, 1, 2)).toBe(0);
    });
});
