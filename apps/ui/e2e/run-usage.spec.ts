// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { test, expect } from "./fixtures/test-base";
import { runVerdict, triggerRunViaUI } from "./fixtures/api";

test("a run's CPU and memory chart opens from its usage, live and after the run", async ({
    authenticatedPage: page,
}) => {
    await page.goto("/tasks/timed-task");
    await triggerRunViaUI(page, "timed-task");

    // The chart fills in while the run is still going.
    await page.getByRole("main").getByTestId("run-live-usage").click();
    const history = page.getByTestId("run-usage-history");
    await expect(history.getByTestId("usage-plot-ram")).toContainText("latest");
    await expect(runVerdict(page, "running")).toBeVisible();

    await expect(runVerdict(page, "succeeded")).toBeVisible({ timeout: 30_000 });
    await expect(history.getByTestId("usage-plot-cpu")).toContainText("at the end");

    // Pointing at the start reads that moment in both plots.
    const plot = history.getByTestId("usage-plot-cpu").locator("svg");
    await plot.hover({ position: { x: 2, y: 20 } });
    await expect(history.getByTestId("usage-plot-ram")).toContainText("(2s)");

    // Open stays open on the next visit, and the same click closes it.
    await page.reload();
    await expect(history.getByTestId("usage-plot-cpu")).toBeVisible();
    await page.getByRole("main").getByTestId("run-usage").click();
    await expect(history).toHaveCount(0);
});
