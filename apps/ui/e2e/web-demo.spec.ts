// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Smoke test of the static browser demo (build-demo, `bun run web-demo`): the
// Web UI must load and work against the in-page mock daemon. A UI call to a
// route the mock lacks logs a console warning, which fails the test.

import { expect, test } from "@playwright/test";

test("the static demo works without a daemon", async ({ page }) => {
    const problems: string[] = [];
    page.on("pageerror", (err) => problems.push(err.message));
    page.on("console", (msg) => {
        if (msg.type() === "error" || msg.type() === "warning") problems.push(msg.text());
    });

    await page.goto("/");
    await expect(page.getByText("tasks healthy", { exact: true })).toBeVisible();

    const notice = page.getByRole("status").filter({ hasText: "kept in memory only" });
    // The page scrolls under the notice, so it needs the frost, not see-through glass.
    await expect(notice).toHaveCSS("backdrop-filter", /blur/);
    await notice.getByRole("button", { name: "Dismiss" }).click();
    await expect(notice).toHaveCount(0);

    await page.goto("/runs");
    await expect(page.getByRole("button", { name: /Started on schedule/ }).first()).toBeVisible();

    await page.goto("/tasks/backup-postgres");
    await page.getByRole("main").getByRole("button", { name: "Run now" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Run Now" }).click();
    await expect(page.getByText("Stream ended")).toBeVisible({ timeout: 30_000 });

    await page.goto("/tasks/explain-errors");
    await expect(page.getByText("Replies are off in the browser demo.")).toBeVisible();
    await expect(page.getByText("Most of these errors are PDF exports").last()).toBeVisible();

    expect(problems).toEqual([]);
});
