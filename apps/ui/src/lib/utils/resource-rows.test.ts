// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { sortResourceRows, type ResourceSort } from "./resource-rows.js";

function row(name: string, cpu: number[], memory: number[]) {
    return { name, cpu, memory };
}

function names(rows: ReturnType<typeof row>[], sort: ResourceSort): string[] {
    return sortResourceRows(rows, sort).map((r) => r.name);
}

const rows = [
    row("spiky", [1, 1], [10, 0]),
    row("steady", [2, 2], [4, 4]),
    row("RunWisp", [3, 1], [3, 5]),
];

describe("sortResourceRows", () => {
    it("sorts by average RAM when no moment is selected", () => {
        expect(names(rows, "average-memory")).toEqual(["spiky", "RunWisp", "steady"]);
    });

    it("sorts by RAM at the selected moment", () => {
        expect(names(rows, { metric: "memory", index: 0 })).toEqual(["spiky", "steady", "RunWisp"]);
        expect(names(rows, { metric: "memory", index: 1 })).toEqual(["RunWisp", "steady", "spiky"]);
    });

    it("sorts by CPU at the selected moment", () => {
        expect(names(rows, { metric: "cpu", index: 0 })).toEqual(["RunWisp", "steady", "spiky"]);
        expect(names(rows, { metric: "cpu", index: 1 })).toEqual(["steady", "RunWisp", "spiky"]);
    });

    it("sorts ties by name and leaves the input alone", () => {
        const original = [row("worker", [], []), row("deploy-app", [], []), row("backup", [], [])];
        expect(names(original, "average-memory")).toEqual(["backup", "deploy-app", "worker"]);
        expect(names(original, { metric: "cpu", index: 0 })).toEqual([
            "backup",
            "deploy-app",
            "worker",
        ]);
        expect(original.map((r) => r.name)).toEqual(["worker", "deploy-app", "backup"]);
    });
});
