// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// "404" as a halftone of square dots (the brand's smoke field, ignis.js), with
// the RunWisp flame burning in place of the zero. The shapes are drawn once at
// one pixel per dot, and each pixel's coverage becomes the size of its dot.

const ROWS = 46;
const DIGIT_ROWS = 31;
const MARGIN = 3;
const FLAME = { width: 24, height: 38, gap: 3 };
const SWAY_ROOM = 6;
const EMBERS = 22;

interface Shape {
    cols: number;
    coverage: (col: number, row: number) => number;
}

function shape(cols: number, paint: (ctx: CanvasRenderingContext2D) => void): Shape {
    const canvas = document.createElement("canvas");
    canvas.width = cols;
    canvas.height = ROWS;
    const ctx = canvas.getContext("2d");
    if (!ctx) return { cols, coverage: () => 0 };
    paint(ctx);
    const { data } = ctx.getImageData(0, 0, cols, ROWS);
    return {
        cols,
        coverage: (col, row) =>
            col < 0 || col >= cols || row < 0 || row >= ROWS
                ? 0
                : (data[(row * cols + col) * 4 + 3] ?? 0) / 255,
    };
}

interface Dot {
    col: number;
    row: number;
    size: number;
}

/** Every dot of a block of `cols` columns that is big enough to see. */
function cells(cols: number, at: (col: number, row: number) => Dot): Dot[] {
    return Array.from({ length: cols * ROWS }, (_, i) => at(i % cols, Math.floor(i / cols))).filter(
        ({ size }) => size >= 0.08,
    );
}

/** Coverage between dots, so the flame bends smoothly. */
function sample({ coverage }: Shape, x: number, y: number): number {
    const col = Math.floor(x);
    const row = Math.floor(y);
    const fx = x - col;
    const fy = y - row;
    return (
        (coverage(col, row) * (1 - fx) + coverage(col + 1, row) * fx) * (1 - fy) +
        (coverage(col, row + 1) * (1 - fx) + coverage(col + 1, row + 1) * fx) * fy
    );
}

/** Draws in the canvas's CSS `color`, the flame in `--flame` and `--flame-hot`. */
export async function burning404(canvas: HTMLCanvasElement, flameSvg: string): Promise<void> {
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const mark = new Image();
    mark.src = `data:image/svg+xml,${encodeURIComponent(flameSvg)}`;
    const css = getComputedStyle(canvas);
    const font = `800 100px ${css.fontFamily}`;
    await Promise.all([mark.decode(), document.fonts.load(font, "4")]);

    const base = ROWS - MARGIN;
    ctx.font = font;
    const four = ctx.measureText("4");
    const scale = DIGIT_ROWS / four.actualBoundingBoxAscent;
    const digit = shape(
        Math.ceil((four.actualBoundingBoxRight + four.actualBoundingBoxLeft) * scale),
        (c) => {
            c.font = font;
            c.scale(scale, scale);
            c.fillText("4", four.actualBoundingBoxLeft, base / scale);
        },
    );
    // The mark's square artwork has empty sides, so it is drawn wider than its slot.
    const flame = shape(FLAME.width, (c) => {
        const size = FLAME.height * 1.02;
        c.drawImage(mark, (FLAME.width - size) / 2, base - FLAME.height, size, size);
    });

    const flameLeft = MARGIN + digit.cols + FLAME.gap;
    const secondLeft = flameLeft + FLAME.width + FLAME.gap;
    const cols = secondLeft + digit.cols + MARGIN;
    const reduced = matchMedia("(prefers-reduced-motion: reduce)");
    const digits = [MARGIN, secondLeft].flatMap((left) =>
        cells(digit.cols, (col, row) => ({
            col: left + col,
            row,
            size: digit.coverage(col, row),
        })),
    );
    const embers = Array.from({ length: EMBERS }, (_, i) => ({
        offset: i / EMBERS,
        x: Math.sin(i * 12.9) * 5,
        sway: i * 2.4,
    }));
    let lean = 0;
    let aim = 0;

    const draw = () => {
        const t = reduced.matches ? 1.2 : performance.now() / 1000;
        const ratio = Math.min(devicePixelRatio, 2);
        const width = Math.round(canvas.clientWidth * ratio);
        const pitch = width / cols;
        const height = Math.round(pitch * ROWS);
        // Setting either size also clears the canvas.
        canvas.width = width;
        canvas.height = height;
        const dot = (col: number, row: number, size: number) => {
            const side = size * pitch * 0.84;
            ctx.fillRect(
                (col + 0.5) * pitch - side / 2,
                (row + 0.5) * pitch - side / 2,
                side,
                side,
            );
        };

        // The flame is the only light: the digits' dots shrink away from it.
        const glow = 1 + 0.05 * Math.sin(t * 3.1) + 0.04 * Math.sin(t * 7.3);
        ctx.fillStyle = css.color;
        for (const { col, row, size } of digits) {
            const away = Math.hypot(
                col + 0.5 - cols / 2 - lean * 5,
                (row - base + FLAME.height / 2) * 0.8,
            );
            dot(col, row, size * Math.min(1, Math.max(0.2, (glow * 1.32 - away / 44) ** 1.3)));
        }

        lean += ((reduced.matches ? 0 : aim) - lean) * 0.06;
        const hot = css.getPropertyValue("--flame-hot");
        const cool = css.getPropertyValue("--flame");
        const burning = cells(FLAME.width + 2 * SWAY_ROOM, (cell, row) => {
            const col = cell - SWAY_ROOM;
            const rise = Math.max(0, (base - row) / FLAME.height);
            const bend = rise ** 1.6 * (Math.sin(t * 2.3 + row * 0.16) * 1.5 + lean * 6);
            return { col, row, size: sample(flame, col - bend, base - (base - row) / glow) };
        });
        for (const { col, row, size } of burning) {
            // Heat climbs through the flame and swells the dots it passes.
            const wave = Math.sin(row * 0.32 + t * 4 + 1.6 * Math.sin(col * 0.35 + t * 1.3));
            ctx.fillStyle = wave > 0.24 ? hot : cool;
            dot(flameLeft + col, row, size * (0.86 + 0.14 * wave));
        }

        ctx.fillStyle = hot;
        for (const { offset, x, sway } of embers) {
            const age = (t * 0.28 + offset) % 1;
            const row = base - FLAME.height * (0.8 + age * 0.34);
            const drift = Math.sin(age * 6 + sway) * 2.5 * age + lean * 7 * age;
            dot(
                flameLeft + FLAME.width / 2 + x * (0.4 + age * 0.6) + drift,
                row,
                0.95 * (1 - age) * Math.min(1, age * 6),
            );
        }
        // The still version is repainted now and then to follow the theme and width.
        if (reduced.matches) setTimeout(draw, 250);
        else requestAnimationFrame(draw);
    };

    // The flame leans towards the cursor.
    addEventListener("pointermove", ({ clientX }) => {
        const box = canvas.getBoundingClientRect();
        aim = Math.max(-1, Math.min(1, (clientX - box.left - box.width / 2) / box.width));
    });
    draw();
}
