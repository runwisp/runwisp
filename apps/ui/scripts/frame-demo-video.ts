// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later
//
// frame-demo-video.ts — wraps every captured demo-video frame in a browser
// window (packages/ui/static/browser-frame.svg) whose address bar and tab
// title follow the page, for the README's framed variants of the clip.
//
// Reads test-results/demo-video[-dark]/frames/{frames.txt,frames.json} written
// by e2e/screenshots/screencast.ts and writes framed PNGs plus a matching
// concat list to its framed/ sibling. scripts/encode-demo-video.sh encodes
// that list when it exists.
//
// Compositing runs in headless Chromium (already installed for the e2e suite)
// so the chrome text is drawn with a real font stack and no image dependency.
// The frame is Firefox on GNOME at 2x; its UI font is Inter Tight Medium, with
// a sans-serif fallback when it isn't installed. The SVG themes itself through
// prefers-color-scheme, so DEMO_COLOR_SCHEME=dark (a dark recording) just
// renders it in a dark page.

import { chromium } from "@playwright/test";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";

const dark = process.env.DEMO_COLOR_SCHEME === "dark";
const uiDir = resolve(import.meta.dirname, "..");
const recDir = join(uiDir, dark ? "test-results/demo-video-dark" : "test-results/demo-video");
const framesDir = join(recDir, "frames");
const outDir = join(recDir, "framed");
const chromePath = resolve(uiDir, "../../packages/ui/static/browser-frame.svg");

// The address bar shows this origin instead of the harness's random port.
const DISPLAY_ORIGIN = "http://localhost:9477";

// Geometry of browser-frame.svg in its own (2x) pixels. The capture is
// 2560x1600 device pixels (playwright.demo-video.config.ts), the size of the
// transparent hole.
const LAYOUT = {
    content: { x: 48, y: 212, w: 2560, h: 1600, radius: 30 },
    url: { x: 634, baseline: 182, maxX: 2150 },
    title: { x: 191, baseline: 99, maxX: 515 },
    font: "500 29.3px 'Inter Tight', sans-serif",
    // A point on the tab's background, sampled for the title fade.
    tabBg: { x: 480, y: 99 },
};

// Address bar / tab text: [muted, strong], per scheme.
const INK = dark ? ["rgb(165,164,172)", "rgb(251,251,254)"] : ["rgb(130,130,133)", "rgb(52,52,57)"];

interface FrameMeta {
    file: string;
    url: string;
    title: string;
}

function isFrameMeta(v: unknown): v is FrameMeta {
    return (
        typeof v === "object" &&
        v !== null &&
        "file" in v &&
        typeof v.file === "string" &&
        "url" in v &&
        typeof v.url === "string" &&
        "title" in v &&
        typeof v.title === "string"
    );
}

/** Firefox-style address bar parts: grey scheme, dark host, grey rest. */
function urlParts(raw: string): [string, string, string] {
    const u = new URL(raw);
    const shown = new URL(u.pathname + u.search + u.hash, DISPLAY_ORIGIN);
    const rest = shown.href.slice(shown.origin.length);
    return [`${shown.protocol}//`, shown.hostname, `:${shown.port}${rest === "/" ? "" : rest}`];
}

const parsed: unknown = JSON.parse(await readFile(join(framesDir, "frames.json"), "utf8"));
if (!Array.isArray(parsed) || !parsed.every(isFrameMeta)) {
    throw new Error(`malformed ${framesDir}/frames.json; re-record with bun run demo-video`);
}
const frames: FrameMeta[] = parsed;

await rm(outDir, { recursive: true, force: true });
await mkdir(outDir, { recursive: true });

const browser = await chromium.launch();
const page = await browser.newPage({ colorScheme: dark ? "dark" : "light" });
// Serve the PNGs to the page from disk; the page has no file:// access.
await page.route("https://frames.local/**", async (route) => {
    const name = new URL(route.request().url()).pathname.slice(1);
    if (name === "index.html") {
        await route.fulfill({ body: "<!doctype html>", contentType: "text/html" });
    } else if (name === "chrome.svg") {
        await route.fulfill({ body: await readFile(chromePath), contentType: "image/svg+xml" });
    } else {
        await route.fulfill({
            body: await readFile(join(framesDir, name)),
            contentType: "image/png",
        });
    }
});
await page.goto("https://frames.local/index.html");

// Rasterise the frame once in the page (window.frameChrome), in its scheme.
await page.evaluate(async () => {
    const img = new Image();
    img.src = "/chrome.svg";
    await img.decode();
    const canvas = document.createElement("canvas");
    canvas.width = img.naturalWidth;
    canvas.height = img.naturalHeight;
    const ctx = canvas.getContext("2d");
    if (!ctx) throw new Error("no 2d context");
    ctx.drawImage(img, 0, 0);
    Object.assign(window, { frameChrome: canvas });
});

for (const [i, f] of frames.entries()) {
    const dataUrl = await page.evaluate(
        async ({ file, parts, title, L, ink }) => {
            const chrome: unknown = Reflect.get(window, "frameChrome");
            if (!(chrome instanceof HTMLCanvasElement)) throw new Error("frame not built");
            const shot = new Image();
            shot.src = `/${file}`;
            await Promise.all([shot.decode(), document.fonts.load(L.font)]);
            const canvas = document.createElement("canvas");
            canvas.width = chrome.width;
            canvas.height = chrome.height;
            const ctx = canvas.getContext("2d");
            if (!ctx) throw new Error("no 2d context");

            const c = L.content;
            ctx.save();
            ctx.beginPath();
            ctx.roundRect(c.x, c.y, c.w, c.h, [0, 0, c.radius, c.radius]);
            ctx.clip();
            ctx.imageSmoothingQuality = "high";
            ctx.drawImage(shot, c.x, c.y, c.w, c.h);
            ctx.restore();
            ctx.drawImage(chrome, 0, 0);

            ctx.font = L.font;
            const text = (
                runs: [string, string][],
                x: number,
                baseline: number,
                maxX: number,
            ): void => {
                ctx.save();
                ctx.beginPath();
                ctx.rect(x, 0, maxX - x, canvas.height);
                ctx.clip();
                for (const [s, color] of runs) {
                    ctx.fillStyle = color;
                    ctx.fillText(s, x, baseline);
                    x += ctx.measureText(s).width;
                }
                ctx.restore();
            };
            text(
                [
                    [parts[0], ink[0]],
                    [parts[1], ink[1]],
                    [parts[2], ink[0]],
                ],
                L.url.x,
                L.url.baseline,
                L.url.maxX,
            );
            text([[title, ink[1]]], L.title.x, L.title.baseline, L.title.maxX);
            // Fade an overflowing tab title into the tab, like Firefox does.
            if (L.title.x + ctx.measureText(title).width > L.title.maxX) {
                const tab = chrome.getContext("2d")?.getImageData(L.tabBg.x, L.tabBg.y, 1, 1);
                if (!tab) throw new Error("no 2d context");
                const [r, g, b] = tab.data;
                const fade = ctx.createLinearGradient(L.title.maxX - 48, 0, L.title.maxX, 0);
                fade.addColorStop(0, `rgba(${r},${g},${b},0)`);
                fade.addColorStop(1, `rgb(${r},${g},${b})`);
                ctx.fillStyle = fade;
                ctx.fillRect(L.title.maxX - 48, L.title.baseline - 30, 48, 42);
            }
            return canvas.toDataURL("image/png");
        },
        { file: f.file, parts: urlParts(f.url), title: f.title || "RunWisp", L: LAYOUT, ink: INK },
    );
    await writeFile(join(outDir, f.file), Buffer.from(dataUrl.split(",")[1], "base64"));
    if (i % 100 === 0) console.log(`[frame] ${i}/${frames.length}`);
}
await browser.close();

// Same timing as the plain clip: point the concat list at the framed PNGs.
const list = await readFile(join(framesDir, "frames.txt"), "utf8");
await writeFile(join(outDir, "frames.txt"), list.replaceAll(`'${framesDir}/`, `'${outDir}/`));
console.log(`[frame] ${frames.length} framed frames -> ${outDir}`);
