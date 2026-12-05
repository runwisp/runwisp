// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Config for the README/social showcase clip (`bun run demo-video`). Like
// playwright.screenshots.config.ts it boots the rich demo-seeded daemon and
// drives a single continuous scripted tour (web-ui.demo-video.ts). Instead of
// Playwright's lossy .webm, the tour captures lossless PNG frames via a DevTools
// screencast (see screencast.ts); scripts/encode-demo-video.sh builds the
// animated WebP + MP4 from those in a single generation. NOT part of
// `bun run ci` — regenerated on demand, committed as a docs asset.

import { defineConfig, devices } from "@playwright/test";
import { runPort } from "./e2e/fixtures/daemon-boot";

const port = await runPort("SCREENSHOT_PORT");

// 16:10 canvas at a common laptop size, so the redesigned layout has room to
// breathe (1280 truncated task names). Chrome renders it at 2560x1600 device
// pixels: a supersampled frame for crisp text, and the exact hole of the
// browser frame scripts/frame-demo-video.ts draws around it.
const WIDTH = 1440;
const HEIGHT = 900;
const FRAME_WIDTH = 2560;
// DEMO_COLOR_SCHEME=dark records the dark variant into its own directory, so
// both recordings can sit side by side.
const dark = process.env.DEMO_COLOR_SCHEME === "dark";

export default defineConfig({
    testDir: "./e2e/screenshots",
    testMatch: "**/*.demo-video.ts",
    fullyParallel: false,
    workers: 1,
    retries: 0,
    reporter: "list",
    timeout: 120_000,
    // Deterministic home for the captured frames so the encode script finds them.
    outputDir: dark ? "./test-results/demo-video-dark" : "./test-results/demo-video",

    // The screenshot harness's demo-seeded daemon, with backup-postgres sped up.
    globalSetup: "./e2e/screenshots/demo-video-setup.ts",
    globalTeardown: "./e2e/global-teardown.ts",

    use: {
        baseURL: `http://127.0.0.1:${port}`,
        bypassCSP: true,
        ...devices["Desktop Chrome"],
        viewport: { width: WIDTH, height: HEIGHT },
        deviceScaleFactor: FRAME_WIDTH / WIDTH,
        colorScheme: dark ? "dark" : "light",
        // No Playwright video — frames come from the lossless DevTools screencast.
        video: "off",
    },

    projects: [{ name: "demo-video", use: {} }],
});
