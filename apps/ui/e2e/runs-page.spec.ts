// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { test, expect } from "./fixtures/test-base";
import {
    authHeaders,
    holdRoute,
    runIsDeleted,
    runVerdict,
    seedEndedRun,
    triggerRunViaAPI,
} from "./fixtures/api";

// The /runs history page had zero e2e coverage. These drive the real filter,
// search, and bulk-delete paths and verify the *backend* effect (via the API),
// not just the DOM. The list is virtualized (only visible rows are in the DOM)
// and the row variant shows no status word, so assertions key off task identity
// and the authoritative run record.
test.describe("runs page", () => {
    test.setTimeout(30_000);

    test("consecutive skips show as one entry", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const headers = authHeaders(daemonState.token);
        await triggerRunViaAPI(page, "skip-task", daemonState.token);
        for (let i = 0; i < 3; i++) {
            const res = await page.request.post("/api/tasks/skip-task/run", { headers });
            expect(res.status(), "an overlapping run is skipped").toBe(409);
        }
        try {
            await page.goto("/tasks/skip-task");
            // One entry for the three skips. The task page's narrow list hides
            // the status word (the row shows the cadence instead), so count it.
            await expect(page.getByRole("main").getByText("skipped 3×")).toHaveCount(1);
            await expect(page.getByRole("main").getByText(/^skipped$/i)).toHaveCount(0);
        } finally {
            await page.request.post("/api/tasks/skip-task/stop", { headers });
        }
    });

    for (const width of [320, 1280]) {
        test(`run rows never cut their text at ${String(width)}px`, async ({
            authenticatedPage: page,
            daemonState,
        }) => {
            await seedEndedRun(page, "fail-task", daemonState.token);
            // A day on, rows carry a date as well as the clock and age.
            await page.clock.setFixedTime(Date.now() + 26 * 3_600_000);
            await page.setViewportSize({ width, height: 640 });
            for (const path of ["/tasks/fail-task", "/runs"]) {
                await page.goto(path);
                const rows = page.getByRole("main").locator("button.btn-scale");
                await expect(rows.first()).toContainText("1d ago");
                const cut = await rows.evaluateAll((all) =>
                    all.flatMap((row) => {
                        const edge =
                            row.getBoundingClientRect().right -
                            parseFloat(getComputedStyle(row).paddingRight) +
                            0.5;
                        return [...row.querySelectorAll<HTMLElement>("*")]
                            .filter((el) => {
                                const box = el.getBoundingClientRect();
                                if (box.width === 0) return false;
                                const clips = getComputedStyle(el).overflowX !== "visible";
                                return clips
                                    ? el.scrollWidth > el.clientWidth + 1
                                    : el.children.length === 0 && box.right > edge;
                            })
                            .map((el) => el.textContent.trim());
                    }),
                );
                expect(cut, path).toEqual([]);
            }
        });
    }

    test("status filter narrows the list to matching runs", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        await seedEndedRun(page, "echo-task", daemonState.token);
        await seedEndedRun(page, "fail-task", daemonState.token);

        await page.goto("/runs");
        // The page is chrome-less (matching a task's detail page): its title
        // lives in the topbar breadcrumb and the run rail heads with its count.
        await expect(page.getByRole("main").getByText(/^\d+ runs?$/)).toBeVisible();

        // Scope to <main>: the sidebar <aside> always lists every task by name,
        // so only the run rows in the main content reflect the active filter.
        // Use toHaveCount(0) (not toBeHidden) so the assertion retries cleanly
        // through the server-side refetch instead of tripping strict mode while
        // several rows are still present.
        const rows = page.getByRole("main");
        await expect(rows.getByText("echo-task").first()).toBeVisible();

        // Status now lives behind the Filter popover as outcome buckets.
        // Open it once; native controls keep it open as we toggle buckets.
        await page.getByTitle("Filter runs").click();

        // Failed only: fail-task remains, the (always-successful) echo-task drops.
        // The Failed bucket maps to the failure end-reasons; the individual
        // statuses live (collapsed) behind "Advanced", so this is unambiguous.
        await page.getByRole("checkbox", { name: "Failed", exact: true }).check();
        await expect(rows.getByText("fail-task").first()).toBeVisible();
        await expect(rows.getByText("echo-task")).toHaveCount(0, { timeout: 10_000 });

        // Succeeded only: clear Failed, select Succeeded — the inverse.
        await page.getByRole("checkbox", { name: "Failed", exact: true }).uncheck();
        await page.getByRole("checkbox", { name: "Succeeded", exact: true }).check();
        await expect(rows.getByText("echo-task").first()).toBeVisible();
        await expect(rows.getByText("fail-task")).toHaveCount(0, { timeout: 10_000 });
    });

    test("date range filter narrows the list to the chosen bound", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        await seedEndedRun(page, "echo-task", daemonState.token);

        await page.goto("/runs");
        const rows = page.getByRole("main");
        await expect(rows.getByText("echo-task").first()).toBeVisible();

        await page.getByTitle("Filter runs").click();

        // A "To" bound in the distant past (everything up to end of that day)
        // excludes every run created today. The "From" end stays open.
        // exact:true: getByLabel does substring matching, and "Stopped" /
        // "Daemon stopped" / "Toggle line wrapping" all contain "to".
        await page.getByLabel("To", { exact: true }).fill("2016-07-10");
        await expect(rows.getByText("echo-task")).toHaveCount(0, { timeout: 10_000 });

        // Clearing the time chip brings the run back.
        await page.getByRole("button", { name: /Remove .* filter/ }).click();
        await expect(rows.getByText("echo-task").first()).toBeVisible();
    });

    test("search narrows the list to the typed task", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        await seedEndedRun(page, "echo-task", daemonState.token);
        await seedEndedRun(page, "fail-task", daemonState.token);

        await page.goto("/runs");
        const rows = page.getByRole("main");
        await expect(rows.getByText("echo-task").first()).toBeVisible();
        await expect(rows.getByText("fail-task").first()).toBeVisible();

        // The search moved to the app header; 250ms debounce, then a
        // server-side refetch filtered by task name.
        await page.getByPlaceholder("Search runs by task or ID…").fill("fail-task");
        await expect(rows.getByText("fail-task").first()).toBeVisible();
        await expect(rows.getByText("echo-task")).toHaveCount(0, { timeout: 10_000 });
    });

    test("bulk delete removes the run from the backend, not just the DOM", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        // Seed last so this run is newest → the first (top) row under the
        // default startedAt-desc sort.
        const target = await seedEndedRun(page, "echo-task", daemonState.token);

        await page.goto("/runs");
        await expect(page.getByRole("main").getByText("echo-task").first()).toBeVisible();

        // Select the top row and delete it.
        await page
            .getByRole("checkbox", { name: /Select run from/ })
            .first()
            .check();
        await page.getByTitle(/^Delete runs?$/).click();

        await expect(page.getByText("Run deleted")).toBeVisible({ timeout: 10_000 });

        // The authoritative check: the daemon no longer has the run.
        await expect
            .poll(() => runIsDeleted(page, target.id, daemonState.token), {
                timeout: 10_000,
                message: "run should be deleted in the backend",
            })
            .toBe(true);
    });

    test("shift+click selects the range of runs in between", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        for (let i = 0; i < 3; i++) await seedEndedRun(page, "echo-task", daemonState.token);

        await page.goto("/runs");
        const boxes = page.getByRole("checkbox", { name: /Select run from/ });
        await boxes.first().check();
        await boxes.nth(2).click({ modifiers: ["Shift"] });

        await expect(page.getByText("3 selected")).toBeVisible();
        await expect(boxes.nth(1)).toBeChecked();
    });

    test("a deep-linked run below the fold scrolls into view", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        // Trigger the target first, then a stack of newer runs so the target sits
        // well below the fold on the newest-first list. The rail only renders its
        // visible window (virtualized), so the target's row is absent from the DOM
        // until the list scrolls to it — which is exactly the behaviour under test.
        const target = await triggerRunViaAPI(page, "echo-task", daemonState.token);
        for (let i = 0; i < 20; i++) {
            await triggerRunViaAPI(page, "echo-task", daemonState.token);
        }

        // Deep link straight to the (old) target run.
        await page.goto(`/runs/${target.id}`);

        // The detail panel confirms the target is the selected run.
        await expect(page.getByText(target.id)).toBeVisible({ timeout: 10_000 });

        // The active row is the one run-row button marked aria-current;
        // `btn-scale` is unique to run rows, so this can't collide with buttons
        // in the detail panel or with runs seeded by other specs. It must have
        // been scrolled into the viewport.
        const activeRow = page.getByRole("main").locator('button.btn-scale[aria-current="true"]');
        await expect(activeRow).toBeInViewport({ timeout: 10_000 });

        await page.goto(`/tasks/echo-task/${target.id}`);
        await expect(activeRow).toBeInViewport({ timeout: 10_000 });
    });

    test("a deep-linked run past the loaded pages opens", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const target = await seedEndedRun(page, "fail-task", daemonState.token);
        await page.route(/\/api\/runs\?/, async (route) => {
            const query = new URL(route.request().url()).searchParams;
            const offset = Number(query.get("offset") ?? 0);
            const items = Array.from({ length: Number(query.get("limit")) }, (_, i) => ({
                ...target,
                id: `01ZZZZZZZZZZZZZZZZZZ${String(999_999 - offset - i)}`,
            }));
            await route.fulfill({ json: { items, total: 1000 } });
        });

        await page.goto(`/tasks/fail-task/${target.id}`);

        await expect(runVerdict(page, "failed")).toBeVisible();
        await expect(page.getByText("fail-line-1")).toBeVisible();
        expect(page.url()).toContain(target.id);

        // A filter that hides it moves on to a run that matches.
        await page.getByTitle("Filter runs").click();
        await page.getByRole("checkbox", { name: "Succeeded", exact: true }).check();
        await expect(page.getByText("fail-line-1")).toHaveCount(0);
        await expect(runVerdict(page, "failed")).toBeVisible();
    });

    test("selecting an already-visible run does not scroll the list", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        // A handful of runs so several rows sit above the fold together.
        for (let i = 0; i < 5; i++) {
            await triggerRunViaAPI(page, "echo-task", daemonState.token);
        }

        await page.goto("/runs");
        const rows = page.getByRole("main").locator("button.btn-scale");
        await expect(rows.first()).toBeInViewport();

        // The top row is visible; clicking a lower — but still visible — row uses
        // "auto" alignment, which only scrolls when a row is off-screen. So the
        // top row must stay in view: a calm, non-jerky selection.
        const topRow = rows.first();
        await expect(topRow).toBeInViewport();
        await rows.nth(2).click();
        await expect(topRow).toBeInViewport();
    });

    // Regression (Bug 4): navigating from a dead deep-link to a valid one must
    // not flash the "Run not found" panel for the incoming (valid) run. The stale
    // not-found latched by the dead link has to be cleared before the restore
    // fetch resolves. We force the restore path by hiding the target from the
    // list response, and hold the getById fetch open so the post-navigation gap
    // is a wide, deterministic window: with the bug, "Run not found" stays
    // visible through it; with the fix it is gone immediately.
    test("no 'Run not found' flash when switching from a dead deep-link to a valid one", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        // Two real runs so the list has a row and isn't empty (an empty list
        // short-circuits the restore effect before it can flash).
        await seedEndedRun(page, "echo-task", daemonState.token);
        const target = await seedEndedRun(page, "echo-task", daemonState.token);

        // Keep the target out of the cross-task list so restoring it takes the
        // getById fetch path (the only path that can flash a stale not-found).
        await page.route(/\/api\/runs(\?|$)/, async (route) => {
            const resp = await route.fetch();
            const body = (await resp.json()) as { items: { id: string }[]; total?: number };
            if (Array.isArray(body.items)) {
                const before = body.items.length;
                body.items = body.items.filter((r) => r.id !== target.id);
                if (typeof body.total === "number") body.total -= before - body.items.length;
            }
            await route.fulfill({ response: resp, json: body });
        });

        // Hold the target's restore fetch open until we release it.
        const releaseGetById = await holdRoute(page, `**/api/runs/${target.id}`);

        // 1. Dead link latches the not-found panel.
        const deadId = "01BX5ZZKBKACTAV9WEVGEMMVRZ"; // valid ULID shape, never created
        await page.goto(`/runs/${deadId}`);
        await expect(page.getByText("Run not found")).toBeVisible({ timeout: 10_000 });

        // 2. Navigate to the valid (list-hidden) run; its restore fetch is gated.
        await page.goto(`/runs/${target.id}`);

        // 3. While the restore fetch is still in flight, the stale not-found must
        //    already be cleared — no flash.
        await expect(page.getByText("Run not found")).toBeHidden({ timeout: 4_000 });
        //    The detail panel holds a loading state instead of showing another run.
        await expect(page.getByRole("main").getByRole("status").first()).toBeVisible();

        // 4. Let the fetch complete; the valid run resolves.
        releaseGetById();
        await expect(page.getByText(target.id)).toBeVisible({ timeout: 10_000 });
    });

    test("an execution is linkable on the cross-task view", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        // Older run on a different task, then a newer one so the default
        // (newest) selection differs from the deep-linked target.
        const target = await seedEndedRun(page, "fail-task", daemonState.token);
        const newer = await seedEndedRun(page, "echo-task", daemonState.token);

        // The task-name-agnostic endpoint that lets the runs view restore a
        // deep-linked run that isn't on the loaded page.
        const byId = await page.request.get(`/api/runs/${target.id}`, {
            headers: authHeaders(daemonState.token),
        });
        expect(byId.status(), "GET /api/runs/{runId}").toBe(200);
        expect(((await byId.json()) as { id: string }).id).toBe(target.id);

        // Deep link to the OLDER run via its path segment; the runs view restores
        // it (the run-id chip shows its full ULID) instead of defaulting to newest.
        await page.goto(`/runs/${target.id}`);
        await expect(page.getByText(target.id)).toBeVisible({ timeout: 10_000 });

        // Selecting the newest run from its row pushes it into the URL path.
        await page
            .getByRole("main")
            .getByRole("button")
            .filter({ hasText: "echo-task" })
            .first()
            .click();
        await expect(page).toHaveURL(new RegExp(`/runs/${newer.id}`));
        await expect(page.getByText(newer.id)).toBeVisible();

        // Reloading the synced URL restores that run.
        await page.reload();
        await expect(page).toHaveURL(new RegExp(`/runs/${newer.id}`));
        await expect(page.getByText(newer.id)).toBeVisible({ timeout: 10_000 });
    });

    test("a 960px window folds the sidebar so the runs and log get the full width", async ({
        authenticatedPage: page,
    }) => {
        // Below 1024px a fixed sidebar beside the run list squeezed the log
        // pane to a strip; the sidebar must collapse into the menu button.
        await page.setViewportSize({ width: 960, height: 800 });
        await page.goto("/runs");

        await expect(page.getByRole("button", { name: "Open navigation" })).toBeVisible();
        await expect(page.getByRole("complementary", { name: "Primary" })).not.toBeInViewport();
        const main = await page.getByRole("main").boundingBox();
        expect(main?.width).toBe(960);
    });

    test("on a phone, picking a run swaps the list for its detail and back", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        await seedEndedRun(page, "echo-task", daemonState.token);

        await page.setViewportSize({ width: 390, height: 844 });
        await page.goto("/runs");

        const main = page.getByRole("main");
        const row = main.getByRole("button").filter({ hasText: "echo-task" }).first();
        await expect(row).toBeVisible();
        await expect(main.getByTestId("run-verdict")).toHaveCount(0);

        await row.click();
        await expect(main.getByTestId("run-verdict")).toBeVisible();
        await expect(row).toHaveCount(0);

        await main.getByRole("button", { name: "Back to runs" }).click();
        await expect(row).toBeVisible();
        await expect(main.getByTestId("run-verdict")).toHaveCount(0);
    });

    test("on a phone, the search button opens the header search over the bar", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        await seedEndedRun(page, "echo-task", daemonState.token);
        await seedEndedRun(page, "fail-task", daemonState.token);

        await page.setViewportSize({ width: 390, height: 844 });
        await page.goto("/runs");

        const main = page.getByRole("main");
        const field = page.getByRole("textbox", { name: "Search runs by task or ID…" });
        await expect(field).toBeHidden();

        // Search from a run's detail: the results replace it, or typing would
        // seem to do nothing.
        await main.getByRole("button").filter({ hasText: "echo-task" }).first().click();
        await expect(main.getByTestId("run-verdict")).toBeVisible();

        await page.getByRole("button", { name: "Search", exact: true }).click();
        await expect(field).toBeFocused();
        await field.fill("fail-task");
        await expect(main.getByTestId("run-verdict")).toHaveCount(0);
        await expect(
            main.getByRole("button").filter({ hasText: "fail-task" }).first(),
        ).toBeVisible();
        await expect(main.getByRole("button").filter({ hasText: "echo-task" })).toHaveCount(0);

        // Leaving search mode drops the query, so the list is whole again.
        await page.getByRole("button", { name: "Close search" }).click();
        await expect(field).toBeHidden();
        await expect(
            main.getByRole("button").filter({ hasText: "echo-task" }).first(),
        ).toBeVisible();
    });

    test("a 1280px window can fold away the sidebar and the run list", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await seedEndedRun(page, "echo-task", daemonState.token);

        await page.setViewportSize({ width: 1280, height: 720 });
        await page.goto(`/runs/${run.id}`);

        const sidebar = page.getByRole("complementary", { name: "Primary" });
        const main = page.getByRole("main");
        const row = main.getByRole("button").filter({ hasText: "echo-task" }).first();
        await expect(sidebar).toBeVisible();
        await expect(row).toBeVisible();

        await page.getByRole("button", { name: "Hide sidebar" }).click();
        await main.getByRole("button", { name: "Hide run list" }).click();
        await expect(sidebar).toBeHidden();
        await expect(row).toHaveCount(0);
        await expect(main.getByTestId("run-verdict")).toBeVisible();

        // Remembered across a reload, then undone from the same buttons.
        await page.reload();
        await expect(sidebar).toBeHidden();
        await page.getByRole("button", { name: "Show sidebar" }).click();
        await main.getByRole("button", { name: "Show run list" }).click();
        await expect(sidebar).toBeVisible();
        await expect(row).toBeVisible();
    });

    test("a 1600px window keeps the sidebar and run list with no fold buttons", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await seedEndedRun(page, "echo-task", daemonState.token);

        await page.setViewportSize({ width: 1600, height: 900 });
        await page.goto(`/runs/${run.id}`);

        await expect(page.getByRole("main").getByTestId("run-verdict")).toBeVisible();
        await expect(page.getByRole("complementary", { name: "Primary" })).toBeVisible();
        await expect(page.getByRole("button", { name: "Hide sidebar" })).toBeHidden();
        await expect(page.getByRole("button", { name: "Hide run list" })).toHaveCount(0);
    });
});
