// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The RunWisp Web UI showcase clip (README hero + social). One continuous,
// light-theme, ~20s tour with a visible synthetic cursor, driven against the
// demo-seeded daemon from screenshots/demo-video-setup.ts. Captures lossless PNG
// frames via a DevTools screencast (screencast.ts); scripts/encode-demo-video.sh
// turns them into an animated WebP + MP4. Regenerated on demand — not part of
// `bun run ci`.
//
// Story beats (optimized for low attention span, front-loaded value):
//   1. Overview — read along the runs-per-hour chart (the headline follows).
//   2. Open a task — click backup-postgres in the sidebar.
//   3. Trigger a run — Run now → Run Now.
//   4. Live streaming console — SQL scrolls in, then the pg_dump and upload
//      progress bars fill in place (money shot).
//   5. Why it failed — All Runs filtered to failures, glide down the month of
//      history and back, open one: red verdict, exit code, captured output.
//   6. Loop back to the overview for a seamless repeat.

import { type Page } from "@playwright/test";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test, expect } from "../fixtures/test-base";
import { runVerdict } from "../fixtures/api";
import { DemoCursor } from "./cursor-overlay";
import { Screencast } from "./screencast";

const __dirname = dirname(fileURLToPath(import.meta.url));
// Lossless PNG frames land here (under the gitignored test-results/ dir);
// scripts/encode-demo-video.sh reads frames.txt from it. Must match that script.
const FRAMES_DIR = resolve(__dirname, "../../test-results/demo-video/frames");

// A scheduled task whose run streams `\r` progress bars (pg_dump, then the s3
// upload) — the live-console "money shot". demo-video-setup.ts speeds it up.
const LIVE_TASK = "backup-postgres";
// The failure to open in beat 5: the API probe fails a few times a day in the
// seeded month (a 502, or a 200 reporting `status: degraded`), so its newest
// failure sits near the top of the filtered list.
const FAILED_TASK = "healthcheck-api";

/** A short human-paced beat. */
function beat(page: Page, ms: number): Promise<void> {
    return page.waitForTimeout(ms);
}

test("web ui showcase tour", async ({ authenticatedPage: page }) => {
    const cursor = await DemoCursor.install(page);
    const main = page.getByRole("main");
    const nav = page.getByRole("navigation");

    // ── Beat 1: Overview ─────────────────────────────────────────────────────
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "System resources" })).toBeVisible();
    const chart = main.getByRole("img", { name: /^Runs per hour/ });
    await expect(chart).toBeVisible({ timeout: 15_000 });
    await cursor.settle();
    // Let the overview fully paint before capture begins, so the first recorded
    // frame is the clean loop anchor (populated dashboard, cursor at home) — the
    // "Connecting…" load flash never enters the clip.
    await beat(page, 350);
    const screencast = await Screencast.start(page, FRAMES_DIR);
    await beat(page, 900);

    // Read back along the last hours of the chart: the headline switches to
    // the hovered hour's runs.
    const plot = await chart.boundingBox();
    if (!plot) throw new Error("activity chart has no bounding box");
    const plotY = plot.y + plot.height * 0.7;
    await cursor.moveTo(plot.x + plot.width * 0.97, plotY);
    await beat(page, 250);
    await cursor.sweepTo(plot.x + plot.width * 0.6, plotY, 1400);
    await beat(page, 450);

    // ── Beat 2: Open a task ──────────────────────────────────────────────────
    await cursor.click(nav.getByRole("link", { name: LIVE_TASK }));
    await expect(page.getByRole("heading", { name: LIVE_TASK, level: 1 })).toBeVisible();
    await cursor.settle();
    await beat(page, 500);

    // ── Beat 3: Trigger a run ────────────────────────────────────────────────
    const runButton = page.getByTestId("task-strip").getByRole("button", { name: /^Run( now|…)$/ });
    await cursor.click(runButton);
    const runNow = page.getByRole("dialog").getByRole("button", { name: "Run Now" });
    await expect(runNow).toBeVisible();
    await cursor.click(runNow);

    // ── Beat 4: Live streaming console (money shot) ──────────────────────────
    // The panel switches to the new live run: colour-highlighted SQL scrolls
    // in, then the pg_dump and s3 upload bars redraw in place. Park the cursor
    // off the console and hold until the upload is verified.
    const box = await main.boundingBox();
    if (box) await cursor.moveTo(box.x + box.width - 60, box.y + box.height - 120);
    await expect(main.getByText("verifying checksum")).toBeVisible({ timeout: 30_000 });
    await beat(page, 1200);

    // ── Beat 5: Why it failed ────────────────────────────────────────────────
    // All Runs, filtered to failures across every task: glide down the month
    // of history, back up, and open the newest API probe failure.
    await cursor.click(nav.getByRole("link", { name: "All Runs" }));
    const filter = main.getByTitle("Filter runs");
    await expect(filter).toBeVisible();
    await cursor.settle();
    await beat(page, 300);
    await cursor.click(filter);
    await cursor.click(page.getByRole("checkbox", { name: "Failed", exact: true }));
    await beat(page, 500);
    await page.keyboard.press("Escape");

    const rows = main.locator("button.btn-scale");
    const target = rows.filter({ hasText: FAILED_TASK }).nth(1);
    await expect(target).toBeVisible({ timeout: 10_000 });
    const rail = await rows.first().boundingBox();
    if (!rail) throw new Error("run rail has no bounding box");
    await cursor.moveTo(rail.x + rail.width * 0.6, rail.y + 260);
    await beat(page, 200);
    await cursor.scroll(560, 1200);
    await beat(page, 450);
    await cursor.scroll(-560, 900);
    await beat(page, 250);
    await cursor.click(target);
    await expect(runVerdict(page)).toBeVisible({ timeout: 15_000 });
    await cursor.settle();
    // Glide across the outcome readout (a degraded probe exits 0, so it has no
    // exit code to point at) toward the captured output, then hold.
    const exitCode = page.getByTestId("run-exit").first();
    if ((await exitCode.count()) > 0) {
        await cursor.moveOver(exitCode);
        await beat(page, 700);
    }
    if (box) await cursor.moveTo(box.x + box.width * 0.62, box.y + box.height * 0.55);
    await beat(page, 1600);

    // ── Beat 6: Loop back ────────────────────────────────────────────────────
    // Return to the overview and glide the cursor back to its exact opening
    // position, so the last frame matches the first and the WebP loops cleanly.
    await cursor.click(nav.getByRole("link", { name: "Overview" }).first());
    await expect(chart).toBeVisible();
    await cursor.settle();
    await beat(page, 300);
    await cursor.home();
    // Let the final resting frame paint, then stop — stop() holds it for the
    // closing beat so the overview lingers before the loop wraps.
    await beat(page, 250);
    await screencast.stop(900);
    console.log(`[demo-video] captured ${screencast.frameCount} frames -> ${FRAMES_DIR}`);
});
