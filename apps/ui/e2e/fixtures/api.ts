// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { expect, type Locator, type Page } from "@playwright/test";
import { displayStatus, type Run, type RunStatus } from "@runwisp/common";

/**
 * Helpers that talk to the daemon's REST API directly (Playwright's
 * `page.request`, carrying the session token from the `daemonState` fixture).
 *
 * The daemon API is the source of truth — the UI is "read-only + trigger", so
 * these helpers let a spec establish *what actually happened* and then assert
 * the UI reflects it. Use them to seed runs deterministically and to
 * cross-check rendered values against the authoritative run record.
 */

export function authHeaders(token: string): Record<string, string> {
    return { Authorization: `Bearer ${token}` };
}

/**
 * The run-detail verdict line, optionally narrowed to one outcome. The panel
 * states its outcome as a phrase ("succeeded in 933ms"), so specs match on the
 * status the element carries rather than on the rendered wording — the phrasing
 * is presentation and free to change, the status is the contract.
 */
export function runVerdict(page: Page, status?: RunStatus): Locator {
    const selector = status
        ? `[data-testid="run-verdict"][data-status="${status}"]`
        : `[data-testid="run-verdict"]`;
    return page.locator(selector);
}

/** Trigger a run via `POST /api/tasks/{name}/run`; returns the created run. */
export async function triggerRunViaAPI(page: Page, taskName: string, token: string): Promise<Run> {
    const response = await page.request.post(`/api/tasks/${taskName}/run`, {
        headers: authHeaders(token),
    });
    expect(response.status(), `trigger ${taskName}`).toBeLessThan(400);
    return (await response.json()) as Run;
}

/**
 * Trigger a run through the UI — the "Run" button then the "Run Now" confirm —
 * and return the run the daemon created, captured from the trigger POST.
 *
 * Anchoring later assertions to this run id is what makes them reliable. The
 * run-detail panel defaults to the newest *existing* run on load, and the
 * single shared daemon carries runs across specs, so "wait for a SUCCESS/FAILED
 * badge" on its own can latch onto a prior run's badge while the run we just
 * triggered is still in flight — the API's newest run would then still be
 * mid-run (`endReason` unset). Reading the created run's id here removes that
 * race: we poll for *this* run's terminal state, not "the latest".
 */
export async function triggerRunViaUI(page: Page, taskName: string): Promise<Run> {
    // Attach the response listener before the click that fires the POST. Match
    // the exact path so the runs *list* (`…/runs`) can't be mistaken for the
    // trigger (`…/run`).
    const triggered = page.waitForResponse(
        (response) =>
            response.request().method() === "POST" &&
            new URL(response.url()).pathname === `/api/tasks/${taskName}/run`,
    );
    await runFromStrip(page);
    const response = await triggered;
    expect(response.status(), `trigger ${taskName} via UI`).toBeLessThan(400);
    return (await response.json()) as Run;
}

/** Open the Run dialog from the task strip and confirm it. */
export async function runFromStrip(page: Page): Promise<void> {
    await page
        .getByTestId("task-strip")
        .getByRole("button", { name: /^Run( now|…)$/ })
        .click();
    await page.getByRole("dialog").getByRole("button", { name: "Run Now" }).click();
}

/** Newest run for a task, or undefined if it has none. */
export async function getLatestRun(
    page: Page,
    taskName: string,
    token: string,
): Promise<Run | undefined> {
    const response = await page.request.get(`/api/runs?taskName=${taskName}&limit=1`, {
        headers: authHeaders(token),
    });
    expect(response.status(), `list runs for ${taskName}`).toBe(200);
    const body = (await response.json()) as { items: Run[] };
    return body.items[0];
}

/** Poll the API until the run reaches the terminal `ended` phase. A 404 right
 * after a trigger only means persistence hasn't caught up yet (it is async), so
 * it keeps polling instead of failing. */
export async function waitForRunEnded(
    page: Page,
    runId: string,
    token: string,
    timeout = 20_000,
): Promise<Run> {
    let latest: Run | undefined;
    await expect
        .poll(
            async () => {
                const response = await page.request.get(`/api/runs/${runId}`, {
                    headers: authHeaders(token),
                });
                if (response.status() === 404) return "not persisted yet";
                expect(response.status(), `get run ${runId}`).toBe(200);
                latest = (await response.json()) as Run;
                return latest.status;
            },
            { timeout, message: `run ${runId} should reach ended` },
        )
        .toBe("ended");
    if (!latest) throw new Error(`run ${runId} never observed`);
    return latest;
}

/** Trigger a run and wait for it to end; returns the ended run. */
export async function seedEndedRun(page: Page, taskName: string, token: string): Promise<Run> {
    const run = await triggerRunViaAPI(page, taskName, token);
    return waitForRunEnded(page, run.id, token);
}

/** Returns true once the run is gone (deleted) — `GET` answers 404. */
export async function runIsDeleted(page: Page, runId: string, token: string): Promise<boolean> {
    const response = await page.request.get(`/api/runs/${runId}`, {
        headers: authHeaders(token),
    });
    return response.status() === 404;
}

/** Hold matching requests open (a slow connection) until the returned function runs. */
export async function holdRoute(page: Page, url: string | RegExp): Promise<() => void> {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => (release = resolve));
    await page.route(url, async (route) => {
        await gate;
        await route.continue();
    });
    return release;
}

/**
 * Mark all notifications read via the API. Clears the unread badge before a
 * spec runs, since the shared single-worker daemon carries state across specs.
 */
export async function markAllReadViaAPI(page: Page, token: string): Promise<void> {
    const response = await page.request.post("/api/notifications/read", {
        headers: authHeaders(token),
    });
    expect(response.status(), "mark all read").toBeLessThan(400);
}

/**
 * Poll `GET /api/notifications/unread-count` until at least one notification is
 * unread (backend truth that the in-app notification has been persisted).
 *
 * The bell badge only updates via a forward-only SSE stream with no replay, so
 * a notification raised in the window around the page's stream subscription can
 * be lost to that client forever. Specs that assert the badge should confirm
 * the backend state here and then `page.reload()` so the badge renders from the
 * deterministic initial fetch instead of racing the live push.
 */
export async function waitForUnreadNotification(
    page: Page,
    token: string,
    timeout = 20_000,
): Promise<void> {
    await expect
        .poll(
            async () => {
                const response = await page.request.get("/api/notifications/unread-count", {
                    headers: authHeaders(token),
                });
                if (!response.ok()) return 0;
                const body = (await response.json()) as { count: number };
                return body.count;
            },
            { timeout, message: "an unread notification should be persisted" },
        )
        .toBeGreaterThan(0);
}

/**
 * Poll `GET /api/notifications` until `taskName`'s coalesced row reaches
 * `minCount` occurrences — the deterministic signal that repeated failures have
 * merged, used before asserting the coalesced "N×" row in the UI.
 */
export async function waitForCoalescedCount(
    page: Page,
    taskName: string,
    minCount: number,
    token: string,
    timeout = 20_000,
): Promise<void> {
    await expect
        .poll(
            async () => {
                const response = await page.request.get("/api/notifications?limit=50", {
                    headers: authHeaders(token),
                });
                if (!response.ok()) return 0;
                const body = (await response.json()) as {
                    items: { taskName: string; count: number }[];
                };
                const row = body.items.find((item) => item.taskName === taskName);
                return row ? row.count : 0;
            },
            { timeout, message: `${taskName} should coalesce to >= ${minCount} occurrences` },
        )
        .toBeGreaterThanOrEqual(minCount);
}

/**
 * Assert the open run-detail panel shows the same outcome the API recorded.
 * This catches the UI silently rendering a wrong/stale status, exit code, or
 * missing timing — the "nothing silently fails" guarantee, verified end-to-end.
 */
export async function expectRunDetailMatchesApi(page: Page, apiRun: Run): Promise<void> {
    const status = displayStatus(apiRun.status, apiRun.endReason);
    await expect(runVerdict(page), `verdict should report ${status}`).toHaveAttribute(
        "data-status",
        status,
    );

    // The verdict shows a code only when it is news. A failure's code is the
    // first thing to triage on and must match the record exactly; a success is
    // always exit 0 (the phrase already says so), and stopped/timed-out/crashed
    // runs end on a synthetic sentinel that would render a misleading "-1" — so
    // both must show no code at all rather than a wrong or redundant one.
    if (apiRun.endReason === "failed") {
        await expect(
            page.getByTestId("run-exit"),
            `exit code should be ${apiRun.exitCode}`,
        ).toContainText(String(apiRun.exitCode));
    } else {
        await expect(page.getByTestId("run-exit"), "no code unless it is news").toHaveCount(0);
    }

    if (apiRun.startedAt) {
        const startedValue = page.getByTestId("run-started");
        await expect(startedValue, "started timestamp populated").not.toHaveText("—");
        await expect(startedValue).toContainText(":"); // wall-clock time (HH:MM:SS)
    }
    if (apiRun.startedAt && apiRun.endedAt) {
        await expect(page.getByTestId("run-duration"), "duration populated").toBeVisible();
    }
}
