// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from "vitest";
import { createRawSnippet } from "svelte";
import { render } from "svelte/server";
import Tabs from "./Tabs.svelte";

describe("Tabs", () => {
    it("labels the panel with the active tab", () => {
        const { body } = render(Tabs, {
            props: {
                tabs: [
                    { id: "logs", label: "Logs" },
                    { id: "env", label: "Env" },
                ],
                activeTab: "env",
                children: createRawSnippet(() => ({ render: () => "<p>panel</p>" })),
            },
        });
        expect(body).toContain('aria-labelledby="tab-env"');
        expect(body).toContain('id="tab-env"');
    });
});
