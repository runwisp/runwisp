// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { expect, it } from "vitest";
import { render } from "svelte/server";
import RunFilterPopover from "./RunFilterPopover.svelte";
import { emptyRunFilters } from "./run-filters.js";

it("counts a picked task once in the badge", () => {
    const { body } = render(RunFilterPopover, {
        props: {
            filters: { ...emptyRunFilters(), taskName: "backup" },
            showTask: true,
            tasks: [{ name: "backup" }],
        },
    });
    const text = body.replace(/<!--.*?-->/g, "").replace(/<[^>]*>/g, " ");
    expect(text).toMatch(/\b1\b/);
    expect(text).not.toMatch(/\b2\b/);
});
