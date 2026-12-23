// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test, expect } from "./fixtures/test-base";
import { authHeaders, seedEndedRun, triggerRunViaAPI } from "./fixtures/api";

test.describe("dashboard", () => {
    test("displays the dashboard with configured tasks", async ({ authenticatedPage: page }) => {
        await page.goto("/");

        await expect(page.getByRole("heading", { name: "Tasks" })).toBeVisible();
        await expect(page.getByRole("img", { name: /^Runs per hour/ })).toBeVisible();
        await expect(page.getByText("tasks healthy", { exact: true })).toBeVisible();
    });

    test("updates the dashboard timezone after a timezone-only reload", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const config = join(daemonState.dataDir, "runwisp.e2e.toml");
        const original = await readFile(config, "utf8");
        const reload = () =>
            page.request.post("/api/daemon/reload", {
                headers: authHeaders(daemonState.token),
            });

        await page.goto("/");
        const zone = page.locator('[title*="under [daemon] timezone"]');
        await expect(zone).toHaveText("UTC");
        try {
            await writeFile(
                config,
                original.replace('timezone = "UTC"', 'timezone = "Asia/Tokyo"'),
            );
            await expect(await reload()).toBeOK();
            await expect(zone).toHaveText("Asia/Tokyo");
        } finally {
            await writeFile(config, original);
            await expect(await reload()).toBeOK();
        }
    });

    test("shows a card for every task in the config", async ({ authenticatedPage: page }) => {
        await page.goto("/");

        // The fixture defines exactly these tasks — the grid must mirror the
        // TOML, not just render "some" cards.
        await expect(page.getByRole("button", { name: /echo-task/ })).toBeVisible();
        await expect(page.getByRole("button", { name: /fail-task/ })).toBeVisible();
        await expect(page.getByRole("button", { name: /slow-task/ })).toBeVisible();
        await expect(page.getByRole("button", { name: /timed-task/ })).toBeVisible();
    });

    test("badges the task that lives in the staging file", async ({ authenticatedPage: page }) => {
        await page.goto("/");

        // staged-task is defined in fixtures/runwisp.d/imported.toml, so its
        // provenance is derived by the daemon rather than declared — this asserts
        // the whole path: two-tier TOML → Task.Source → /api/tasks → the badge.
        const card = page.getByRole("button", { name: /staged-task/ });
        await expect(card).toBeVisible();
        await expect(card.getByText("staged", { exact: true })).toBeVisible();

        // The badge is a nudge toward the CLI, and only the CLI: the UI never
        // writes TOML, so there is no promote control here.
        await card.getByText("staged", { exact: true }).hover();
        await expect(card.getByRole("tooltip")).toContainText(/runwisp promote staged-task/);

        // Tasks from the root config are not badged.
        await expect(
            page.getByRole("button", { name: /echo-task/ }).getByText("staged", { exact: true }),
        ).toHaveCount(0);
    });

    test("keeps tasks whose names differ only in punctuation apart", async ({
        authenticatedPage: page,
    }) => {
        await page.goto("/");
        await expect(page.getByRole("button", { name: /twin-task/ })).toBeVisible();
        await expect(page.getByRole("button", { name: /twin\.task/ })).toBeVisible();

        await page.goto("/tasks/twin.task");
        await expect(page.getByRole("heading", { name: "twin.task", level: 1 })).toBeVisible();
        const sidebar = page.locator("#app-sidebar");
        await expect(sidebar.locator('[aria-current="page"]')).toHaveCount(1);
        await expect(sidebar.getByRole("link", { name: "twin.task", exact: true })).toHaveAttribute(
            "aria-current",
            "page",
        );
    });

    test("header casts its own shadow once the page scrolls under it", async ({
        authenticatedPage: page,
    }) => {
        await page.goto("/");
        await expect(page.getByRole("heading", { name: "Tasks" })).toBeVisible();

        // At rest the header's lift comes from a backing under the page
        // scroller; content scrolled under the header covers that, so the
        // header itself must cast a shadow then.
        const header = page.locator("main header");
        const shadow = () => header.evaluate((el) => getComputedStyle(el).boxShadow);
        const atRest = await shadow();
        await page.locator("main > div.overflow-y-auto").evaluate((el) => {
            el.scrollTop = 200;
        });
        await expect.poll(shadow).not.toBe(atRest);
    });

    test("needs attention lists unread notifications when nothing is failing", async ({
        authenticatedPage: page,
    }) => {
        // No failed runs, but the bell holds five unread: failures whose tasks
        // have since recovered.
        await page.route(/\/api\/runs(\?|$)/, async (route) => {
            await route.fulfill({ json: { items: [], total: 0 } });
        });
        await page.route(/\/api\/tasks(\?|$)/, async (route) => {
            const res = await route.fetch();
            // Drop each task's last ended run, so none reads as failing.
            const body: { items: Record<string, unknown>[] } = await res.json();
            const items = body.items.map(({ lastEndedRun: _, ...task }) => task);
            await route.fulfill({ json: { ...body, items } });
        });
        const at = new Date().toISOString();
        const longName = "nightly-database-backup-verification-eu-west";
        const names = ["job-1", longName, "job-3", "job-4", "job-5"];
        const items = names.map((name, i) => ({
            id: `n${(i + 1).toString()}`,
            fingerprint: `f${(i + 1).toString()}`,
            kind: "run.failed",
            severity: "error",
            taskName: name,
            title: `${name} failed`,
            count: 1,
            createdAt: at,
            lastOccurredAt: at,
        }));
        await page.route(/\/api\/notifications\?/, async (route) => {
            await route.fulfill({ json: { items } });
        });
        await page.route("**/api/notifications/unread-count", async (route) => {
            await route.fulfill({ json: { count: 5 } });
        });
        await page.goto("/");

        const main = page.getByRole("main");
        await expect(main.getByText("Nothing failing now")).toBeVisible();
        const list = main.getByRole("list", { name: "Unread notifications" });
        await expect(main.getByText("Unread notifications", { exact: true })).toBeVisible();
        await expect(list.getByTestId("notification-item")).toHaveCount(4);
        await expect(list.getByRole("link", { name: "job-1 failed" })).toContainText(/failed · /);
        // A long name wraps in the narrow card instead of being cut off.
        const longTitle = list.getByText(longName, { exact: true });
        expect(await longTitle.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
        await main.getByRole("link", { name: "+1 more · View all" }).click();
        await expect(page).toHaveURL(/\/notifications$/);

        // Opening one from the card marks it read.
        await page.route("**/api/notifications/n1/read", async (route) => {
            await route.fulfill({ status: 204 });
        });
        await page.goto("/");
        const markRead = page.waitForRequest(
            (req) => req.method() === "POST" && req.url().endsWith("/api/notifications/n1/read"),
        );
        await main.getByRole("link", { name: "job-1 failed" }).click();
        await markRead;
        // A refetch may still be inside the /api/tasks handler as the page closes.
        await page.unrouteAll({ behavior: "ignoreErrors" });
    });

    test("a task whose run ends outside the recent-runs window stops showing as running", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await triggerRunViaAPI(page, "slow-task", daemonState.token);

        // The recent-runs window is full of newer runs of another task, so only
        // the task's own lastRun knows about the run in progress.
        const newer = new Date(Date.now() + 3_600_000).toISOString();
        const items = Array.from({ length: 16 }, (_, i) => ({
            ...run,
            id: `newer-${i.toString()}`,
            taskName: "echo-task",
            status: "ended",
            endReason: "succeeded",
            createdAt: newer,
            startedAt: newer,
        }));
        await page.route(/\/api\/runs(\?|$)/, async (route) => {
            await route.fulfill({ json: { items, total: items.length } });
        });

        const streaming = page.waitForResponse((res) => res.url().includes("/api/events/stream"));
        await page.goto("/");
        await streaming;
        const row = page.getByRole("main").getByRole("button", { name: /^slow-task / });
        await expect(row.getByText("Running", { exact: true }).first()).toBeVisible();

        const stopped = await page.request.post(`/api/runs/${run.id}/stop`, {
            headers: authHeaders(daemonState.token),
        });
        expect(stopped.status()).toBeLessThan(400);
        await expect(row.getByText("Running", { exact: true })).toHaveCount(0);
    });

    test("displays system stats section", async ({ authenticatedPage: page }) => {
        await page.goto("/");

        await expect(page.getByText("Connected")).toBeVisible();
        await expect(page.getByRole("heading", { name: "Resources", exact: true })).toBeVisible();
    });

    test("recent activity reflects a completed run", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        test.setTimeout(30_000);

        // Seed a real, finished run via the API, then load the dashboard and
        // assert the activity feed surfaces *that* run with its real outcome —
        // not merely that the "Recent activity" heading rendered.
        await seedEndedRun(page, "echo-task", daemonState.token);

        await page.goto("/");
        await expect(page.getByRole("heading", { name: "Tasks" })).toBeVisible();
        await expect(
            page.getByRole("heading", { name: "Recent activity", exact: true }),
        ).toBeVisible();
        await expect(page.getByRole("heading", { name: "Running now", exact: true })).toBeVisible();

        // An activity row for echo-task carrying a succeeded status badge.
        await expect(
            page.getByRole("button", { name: /echo-task[\s\S]*succeeded/i }).first(),
        ).toBeVisible();
    });

    test("clicking task card navigates to task detail", async ({ authenticatedPage: page }) => {
        await page.goto("/");

        // The dashboard can show echo-task in several places (recent activity,
        // side panels). Scope to the "Tasks" grid so we click the task *card*.
        const tasksGrid = page
            .getByRole("heading", { name: "Tasks", exact: true })
            .locator(
                "xpath=ancestor::div[contains(concat(' ', normalize-space(@class), ' '), ' space-y-4 ')][1]",
            );
        await tasksGrid.getByRole("button", { name: /echo-task/ }).click();
        await expect(page.getByRole("heading", { name: "echo-task", level: 1 })).toBeVisible();
    });

    test("browser title follows client-side navigation", async ({ authenticatedPage: page }) => {
        await page.goto("/notifications");
        await expect(page).toHaveTitle(/^Notifications · /);

        const sidebar = page.locator("#app-sidebar");
        await sidebar.getByRole("link", { name: "echo-task", exact: true }).click();
        await expect(page).toHaveTitle(/^echo-task · /);

        await sidebar.getByRole("link", { name: "All Runs", exact: true }).click();
        await expect(page).not.toHaveTitle(/echo-task/);
    });
});
