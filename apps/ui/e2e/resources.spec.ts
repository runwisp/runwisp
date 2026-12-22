// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { test, expect } from "./fixtures/test-base";

test("the machine's CPU and memory history opens from the dashboard", async ({
    authenticatedPage: page,
}) => {
    await page.goto("/");
    await expect(page.getByText("Now", { exact: true }).first()).toBeVisible();
    await expect(page.getByText("Last 5 minutes", { exact: true })).toBeVisible();
    await expect(page.getByTestId("resources-link")).toHaveText(/24-hour history/);
    await page.getByTestId("resources-link").click();
    await expect(page).toHaveURL(/\/resources$/);

    // The daemon reads the machine every 5 seconds: the first bucket closes
    // within about ten.
    await page.getByRole("button", { name: "1h" }).click();
    const cpu = page.getByTestId("stacked-usage-cpu");
    await expect(cpu).toContainText("latest", { timeout: 30_000 });
    const table = page.getByTestId("resources-table");
    await expect(table).toContainText("RunWisp");
    await expect(table).toContainText("Rest of the system");

    // Pointing at a moment reads it in both charts and the table.
    await cpu.locator(".touch-pan-y").hover({ position: { x: 5, y: 60 } });
    await expect(page.getByTestId("stacked-usage-memory")).toContainText("(5s)");
    await expect(table).toContainText("At ");

    const tasksOnly = page.getByRole("button", { name: "Scale to tasks" });
    await tasksOnly.click();
    await expect(tasksOnly).toHaveAttribute("aria-pressed", "true");
});
