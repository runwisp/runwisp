// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The RunWisp TUI showcase clip (README hero). Replays a single continuous PTY
// stream captured by the Go harness (apps/runwisp tests/e2e
// TestCaptureTUIDemo) into a real xterm.js terminal, framed in the same
// terminal-window chrome as the docs screenshots (tui-harness.ts). The
// captured stream is split at markTime: everything before it (daemon connect,
// initial paint) replays as an instant fast-forward, so the clip opens on the
// clean, populated Dashboard with no "Connecting…" flash. From markTime on, the
// clip is rendered frame by frame at exact 12 fps clip times (renderAt) and
// screenshotted, so the result never depends on how fast the browser paints.
// The key presses and mouse events the harness sent are drawn on top as a
// pointer cursor with click ripples and a key chip, so the clip shows what is
// being pressed or clicked. scripts/encode-demo-video.sh turns the frames into
// the committed animated WebP. Run via `bun run demo-tui`; not part of
// `bun run ci`.

import { expect, test } from "@playwright/test";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { COLS, ROWS, TERMINAL_OPTIONS, setupTerminalPage } from "./tui-harness";

const __dirname = dirname(fileURLToPath(import.meta.url));
const CAST_FILE = process.env.RUNWISP_TUI_CAST_FILE;
// Lossless PNG frames land here (under the gitignored test-results/ dir);
// scripts/encode-demo-video.sh reads frames.txt from it, must match the
// DEMO_REC_SUBDIR the moon `demo-tui` task passes it.
const FRAMES_DIR = resolve(__dirname, "../../test-results/tui-demo/frames");
// The clip is designed for 12 fps (the Go tour paces every step to hold for at
// least two frames); each frame is rendered at an exact clip time, not sampled
// from a real-time replay.
const FPS = 12;
// Hold the final frame this long before the loop wraps.
const END_HOLD_S = 0.9;

interface CastChunk {
    t: number;
    d: string;
}

interface InputEntry {
    t: number;
    k: string;
}

interface CastFile {
    markTime: number;
    entries: CastChunk[];
    keys: InputEntry[];
}

// One harness input, classified for the browser-side overlay: a pointer event
// at a terminal cell (0-based) or a key/scroll chip label.
type OverlayEvent =
    | { at: number; kind: "move" | "down" | "up"; col: number; row: number }
    | { at: number; kind: "chip"; label: string; merge: boolean };

const KEY_LABELS: Record<string, string> = {
    "\r": "enter",
    "\x1b": "esc",
    "\x1b[A": "↑",
    "\x1b[B": "↓",
    "\x1b[C": "→",
    "\x1b[D": "←",
};

const SGR_MOUSE_PREFIX = "\x1b[<";
const MOUSE_WHEEL_UP = 64;
const MOUSE_WHEEL_DOWN = 65;
const MOUSE_LEFT = 0;

// Turns one raw PTY input (an SGR mouse report or a key sequence) into an
// overlay event, or null for input with nothing to show.
export function classifyInput(at: number, k: string): OverlayEvent | null {
    if (k.startsWith(SGR_MOUSE_PREFIX)) {
        const release = k.endsWith("m");
        const [code, x, y] = k.slice(SGR_MOUSE_PREFIX.length, -1).split(";").map(Number);
        const col = x - 1;
        const row = y - 1;
        if (code === MOUSE_WHEEL_UP || code === MOUSE_WHEEL_DOWN) {
            const label = code === MOUSE_WHEEL_UP ? "scroll ↑" : "scroll ↓";
            return { at, kind: "chip", label, merge: false };
        }
        if (code === MOUSE_LEFT) return { at, kind: release ? "up" : "down", col, row };
        return { at, kind: "move", col, row };
    }
    const named = KEY_LABELS[k];
    if (named) return { at, kind: "chip", label: named, merge: false };
    return { at, kind: "chip", label: k, merge: true };
}

// Validates the JSON written by the Go harness (writeCast in
// apps/runwisp/tests/e2e/tui_demo_test.go) without an `as` cast.
function parseCastFile(raw: string): CastFile {
    const data: unknown = JSON.parse(raw);
    if (typeof data !== "object" || data === null) {
        throw new Error("invalid TUI cast file: not an object");
    }
    if (!("markTime" in data) || typeof data.markTime !== "number") {
        throw new Error("invalid TUI cast file: missing markTime");
    }
    if (!("entries" in data) || !Array.isArray(data.entries)) {
        throw new Error("invalid TUI cast file: missing entries");
    }

    const entries = data.entries.map((entry, index) => {
        if (
            typeof entry !== "object" ||
            entry === null ||
            !("t" in entry) ||
            !("d" in entry) ||
            typeof entry.t !== "number" ||
            typeof entry.d !== "string"
        ) {
            throw new Error(`invalid TUI cast file: bad entry at index ${index}`);
        }
        return { t: entry.t, d: entry.d };
    });

    const rawKeys: unknown[] = "keys" in data && Array.isArray(data.keys) ? data.keys : [];
    const keys = rawKeys.map((entry, index) => {
        if (
            typeof entry !== "object" ||
            entry === null ||
            !("t" in entry) ||
            !("k" in entry) ||
            typeof entry.t !== "number" ||
            typeof entry.k !== "string"
        ) {
            throw new Error(`invalid TUI cast file: bad key entry at index ${index}`);
        }
        return { t: entry.t, k: entry.k };
    });

    return { markTime: data.markTime, entries, keys };
}

interface OverlayState {
    cursor: HTMLElement;
    chip: HTMLElement;
    layer: HTMLElement;
    originX: number;
    originY: number;
    cellW: number;
    cellH: number;
}

interface ReplayState {
    term: import("@xterm/xterm").Terminal;
    cast: CastFile;
    events: OverlayEvent[];
    // Index of the next cast chunk to write.
    next: number;
}

declare global {
    interface Window {
        __overlay?: OverlayState;
        __replay?: ReplayState;
    }
}

// Runs in the browser, before capture: builds the terminal and fast-forwards
// every chunk before markTime with no delay, so the first frame is the clean,
// populated Dashboard instead of the daemon connect and initial paint.
async function createTerminal(args: {
    options: typeof TERMINAL_OPTIONS;
    cast: CastFile;
    events: OverlayEvent[];
}): Promise<void> {
    await document.fonts.load("16px 'Geist Mono Variable'");
    await document.fonts.load("bold 16px 'Geist Mono Variable'");
    await document.fonts.ready;

    const term = await window.openTerminal(args.options);
    window.__replay = { term, cast: args.cast, events: args.events, next: 0 };
}

// Runs in the browser, after the terminal is open: adds the pointer cursor and
// key chip, absolutely positioned over the xterm grid. Cell size comes from the
// rendered grid, so the pointer lands on the same cell the TUI saw.
async function createOverlay(grid: { cols: number; rows: number }): Promise<void> {
    const mount = document.getElementById("term");
    const screen = mount?.querySelector<HTMLElement>(".xterm-screen");
    if (!mount || !screen) throw new Error("missing terminal screen");
    mount.style.position = "relative";

    const layer = document.createElement("div");
    layer.id = "overlay";
    layer.style.cssText =
        "position:absolute;left:0;top:0;width:100%;height:100%;pointer-events:none;overflow:hidden;";
    mount.appendChild(layer);

    const cursor = document.createElement("div");
    cursor.id = "pointer";
    cursor.style.cssText = "position:absolute;left:0;top:0;width:20px;height:20px;opacity:0;";
    cursor.innerHTML =
        '<svg width="20" height="20" viewBox="0 0 20 20"><path d="M2 1 L2 15 L6 11.5 L9 18 L11.5 17 L8.7 10.6 L14 10.6 Z" fill="#ffffff" stroke="#0c1719" stroke-width="1.2" stroke-linejoin="round"/></svg>';
    layer.appendChild(cursor);

    const chip = document.createElement("div");
    chip.id = "chip";
    chip.style.cssText =
        "position:absolute;right:18px;bottom:18px;opacity:0;" +
        "padding:6px 12px;background:#0c1719;color:#2fd4dd;border:1px solid #2fd4dd;" +
        "border-radius:4px;font:600 15px 'Geist Mono Variable',monospace;";
    layer.appendChild(chip);

    const rect = screen.getBoundingClientRect();
    const mountRect = mount.getBoundingClientRect();
    window.__overlay = {
        cursor,
        chip,
        layer,
        originX: rect.left - mountRect.left,
        originY: rect.top - mountRect.top,
        cellW: rect.width / grid.cols,
        cellH: rect.height / grid.rows,
    };
}

// Runs in the browser, once per captured frame: brings the terminal and the
// overlay to clip time `at` (seconds since markTime). Everything is a function
// of `at` alone, with no timers or CSS transitions, so each frame lands exactly
// on the 12 fps grid no matter how long rendering or the screenshot takes.
async function renderAt(at: number): Promise<void> {
    const replay = window.__replay;
    const overlay = window.__overlay;
    if (!replay || !overlay) throw new Error("replay not initialized");
    const { term, cast, events } = replay;
    const now = cast.markTime + at;

    while (replay.next < cast.entries.length && cast.entries[replay.next].t <= now) {
        const binary = atob(cast.entries[replay.next].d);
        const bytes = new Uint8Array(binary.length);
        for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
        await new Promise<void>((res) => term.write(bytes, res));
        replay.next++;
    }

    const { cursor, chip, layer, originX, originY, cellW, cellH } = overlay;
    // Point at the cell's left third, near its top: a real pointer tip.
    const cellX = (col: number) => originX + col * cellW + cellW * 0.3;
    const cellY = (row: number) => originY + row * cellH + cellH * 0.2;

    const RIPPLE_S = 0.45;
    const CHIP_S = 0.9;
    let pointer: { col: number; row: number } | null = null;
    let label = "";
    let merging = false;
    let lastChipAt = -Infinity;
    for (const ring of layer.querySelectorAll(".ripple")) ring.remove();
    for (const ev of events) {
        if (ev.at > now) break;
        if (ev.kind === "chip") {
            const extend = ev.merge && merging && ev.at - lastChipAt < 0.45;
            label = extend ? `${label}${ev.label}` : ev.label;
            merging = ev.merge;
            lastChipAt = ev.at;
            continue;
        }
        pointer = { col: ev.col, row: ev.row };
        const age = now - ev.at;
        if (ev.kind === "down" && age < RIPPLE_S) {
            const p = age / RIPPLE_S;
            const ring = document.createElement("div");
            ring.className = "ripple";
            ring.style.cssText =
                "position:absolute;width:36px;height:36px;border-radius:50%;border:2px solid #2fd4dd;" +
                `left:${cellX(ev.col) + 4 - 18}px;top:${cellY(ev.row) + 4 - 18}px;` +
                `transform:scale(${0.3 + 1.2 * p});opacity:${0.95 * (1 - p)};`;
            layer.appendChild(ring);
        }
    }

    if (pointer) {
        cursor.style.transform = `translate(${cellX(pointer.col)}px, ${cellY(pointer.row)}px)`;
        cursor.style.opacity = "1";
    }
    chip.textContent = label;
    chip.style.opacity = now - lastChipAt < CHIP_S ? "1" : "0";

    // xterm paints on the next animation frame; wait for it before the capture.
    await new Promise((res) => requestAnimationFrame(() => requestAnimationFrame(res)));
}

test.describe("tui demo", () => {
    test.skip(
        !CAST_FILE,
        "set RUNWISP_TUI_CAST_FILE (via the demo-tui moon task) to record the TUI demo",
    );

    test("tui demo tour", async ({ page }) => {
        if (!CAST_FILE) throw new Error("RUNWISP_TUI_CAST_FILE unset");
        const cast = parseCastFile(await readFile(CAST_FILE, "utf-8"));

        await setupTerminalPage(page);
        const events = cast.keys.flatMap((key) => {
            const event = classifyInput(key.t, key.k);
            return event && key.t >= cast.markTime ? [event] : [];
        });
        // The fast-forward prefix is everything before markTime.
        await page.evaluate(createTerminal, { options: TERMINAL_OPTIONS, cast, events });

        // Shrink the viewport to the window chrome's own footprint, so the
        // captured frames carry no blank margin out to the config's fallback size.
        const frameBox = await page.locator("#frame").boundingBox();
        if (!frameBox) throw new Error("missing #frame element");
        await page.setViewportSize({
            width: Math.ceil(frameBox.width),
            height: Math.ceil(frameBox.height),
        });
        await page.evaluate(createOverlay, { cols: COLS, rows: ROWS });

        // The clip runs to the last recorded output or input, then holds.
        const lastT = Math.max(...cast.entries.map((e) => e.t), ...cast.keys.map((k) => k.t));
        const frameCount = Math.ceil((lastT - cast.markTime + END_HOLD_S) * FPS);

        await rm(FRAMES_DIR, { recursive: true, force: true });
        await mkdir(FRAMES_DIR, { recursive: true });
        const lines: string[] = [];
        for (let i = 0; i < frameCount; i++) {
            await page.evaluate(renderAt, i / FPS);
            const file = join(FRAMES_DIR, `f_${String(i).padStart(5, "0")}.png`);
            await page.screenshot({ path: file, omitBackground: true });
            lines.push(`file '${file}'`, `duration ${(1 / FPS).toFixed(6)}`);
        }
        // The concat demuxer ignores the last `duration` unless a trailing
        // `file` follows it, so repeat the final frame.
        lines.push(lines[lines.length - 2]);
        await writeFile(join(FRAMES_DIR, "frames.txt"), lines.join("\n") + "\n");

        expect(frameCount).toBeGreaterThan(0);
        console.log(`[tui-demo] captured ${frameCount} frames -> ${FRAMES_DIR}`);
    });
});
