// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later
// @ts-nocheck -- verbatim copy of runwisp/website brand/ignis/ignis.js; edit it
// there and copy it back. Its hot loop indexes typed arrays, which
// noUncheckedIndexedAccess can't follow.

// Ignis: RunWisp's square-dot smoke field, named for ignis fatuus, the marsh
// gas that the will-o'-wisp is. Slow tendrils curl upward through a grid of
// square dots; the cursor holds a small flame that sheds wisps as it moves,
// and a click or tap throws up a burst. Each wisp rises, sways, spreads and
// thins out, and its edge is torn by the same turbulence that draws the
// tendrils.
//
// No dependencies, no framework. Copy this file wherever it's needed.
//
//   <div style="position: relative">
//     <canvas class="ignis"></canvas>
//   </div>
//   const stop = ignis(document.querySelector("canvas.ignis"));
//
// The canvas fills its parent (style it `position: absolute; inset: 0`), and
// the parent takes the pointer events, so the canvas can stay
// `pointer-events: none`. Dots draw in the canvas's CSS `color`, the brightest
// ones in `--ignis-hot` (falls back to `color`); both are re-read when <html>'s
// class or data-theme changes, so a theme toggle recolours it.

const reduced = window.matchMedia("(prefers-reduced-motion: reduce)");
// game speed: scales every wisp's motion, life and the tendrils' drift
const PACE = 1.8;

// Smoke is cheap domain-warped sine "noise", curling tendrils that drift
// upward:
//   a = sin(x·0.013 + t·0.25 + 1.8·sin(yy·0.017 + t·0.4))
//   b = sin(yy·0.011 + 1.6·sin(x·0.019 − t·0.3)),  yy = y + 26t
//   n = (a·b + 1) / 2
// Each sine's argument is a column term plus a row term, so the angle
// addition formula turns it into per-column and per-row sines and cosines:
// a frame costs a few trig calls per row and column, none per dot.
// Dots are batched into one path per alpha step (NORM normal steps, HOT
// bright ones), so a frame is ~16 fills instead of one per dot.
const NORM = 12;
const HOT = 4;
// phones, tablets and 4-core laptops draw the field at 30fps from the
// start; slow smoke doesn't need 60, and their raster time goes unmeasured
const FLOOR = matchMedia("(pointer: coarse)").matches || navigator.hardwareConcurrency <= 4 ? 2 : 1;

/**
 * Start the smoke field on a canvas.
 * @param {HTMLCanvasElement} canvas
 * @returns {() => void} stops it and detaches every listener
 */
export function ignis(canvas) {
    const host = /** @type {HTMLElement} */ (canvas.parentElement);
    const ctx = /** @type {CanvasRenderingContext2D} */ (canvas.getContext("2d"));
    /** @type {{x: number, y: number, vx: number, vy: number, age: number, life: number, a: number, r: number, seed: number}[]} */
    const wisps = [];
    let colSinA = new Float32Array(0),
        colCosA = colSinA,
        colSinD = colSinA,
        colCosD = colSinA,
        rowSinB = colSinA,
        rowCosB = colSinA,
        rowSinC = colSinA,
        rowCosC = colSinA;
    // frames to skip between draws: weak devices drop to 30 or 20fps on
    // their own once a frame takes too long
    let every = FLOOR,
        frame = 0,
        cost = 0;
    let w = 0,
        h = 0,
        dpr = 1,
        gap = 22,
        tone = "",
        hotTone = "",
        /** @type {{x: number, y: number} | null} */
        pointer = null,
        /** @type {{x: number, y: number} | null} */
        emitted = null,
        lastEmit = 0,
        last = 0,
        visible = false,
        raf = 0,
        nextAmbient = 0;

    /** @type {(x: number, y: number, vx: number, vy: number, a: number, r: number) => void} */
    const emit = (x, y, vx, vy, a, r) => {
        wisps.push({
            x,
            y,
            vx,
            vy,
            age: 0,
            life: 1.4 + Math.random() * 1.2,
            a,
            r,
            seed: Math.random() * 100,
        });
        if (wisps.length > 90) wisps.shift();
    };

    const readTones = () => {
        const css = getComputedStyle(canvas);
        tone = css.color;
        hotTone = css.getPropertyValue("--ignis-hot").trim() || tone;
    };

    const resize = () => {
        dpr = Math.min(window.devicePixelRatio || 1, 2);
        w = host.clientWidth;
        h = host.clientHeight;
        // tighter grid on phones so the field doesn't read as sparse specks
        gap = w < 640 ? 18 : 22;
        canvas.width = Math.round(w * dpr);
        canvas.height = Math.round(h * dpr);
        readTones();
        draw(performance.now());
    };

    /** @type {(dt: number, t: number) => void} */
    const step = (dt, t) => {
        for (let i = wisps.length - 1; i >= 0; i--) {
            const p = wisps[i];
            p.age += dt;
            if (p.age > p.life) {
                wisps.splice(i, 1);
                continue;
            }
            // buoyant: keeps speeding up as it rises, swaying side to side
            p.vy -= 70 * dt;
            p.vx += Math.sin(p.y * 0.03 + t * 1.7 + p.seed) * 140 * dt;
            const drag = Math.exp(-1.6 * dt);
            p.vx *= drag;
            p.vy *= drag;
            p.x += p.vx * dt;
            p.y += p.vy * dt;
        }
    };

    /** @param {number} now */
    // eslint-disable-next-line sonarjs/cognitive-complexity -- the per-dot hot loop stays inline
    const draw = (now) => {
        const t = reduced.matches ? 0 : (now / 1000) * PACE;
        // per-wisp terms that don't depend on the dot
        const live = wisps.map((p) => {
            const u = p.age / p.life;
            const r = p.r + p.age * 34; // spreads as it rises
            return {
                x: p.x,
                y: p.y,
                vx: p.vx,
                vy: p.vy,
                r2: r * r,
                reach: 9 * r * r,
                amp: p.a * Math.min(1, p.age * 10) * (1 - u) ** 1.6,
            };
        });

        const cols = Math.ceil(w / gap) + 1;
        const rows = Math.ceil(h / gap) + 1;
        const ox = Math.round((w - (cols - 1) * gap) / 2);
        const oy = Math.round((h - (rows - 1) * gap) / 2);
        if (colSinA.length !== cols || rowSinB.length !== rows) {
            [colSinA, colCosA, colSinD, colCosD] = [0, 0, 0, 0].map(() => new Float32Array(cols));
            [rowSinB, rowCosB, rowSinC, rowCosC] = [0, 0, 0, 0].map(() => new Float32Array(rows));
        }
        for (let c = 0; c < cols; c++) {
            const x = ox + c * gap;
            const A = x * 0.013 + t * 0.25;
            const D = Math.sin(x * 0.019 - t * 0.3) * 1.6;
            colSinA[c] = Math.sin(A);
            colCosA[c] = Math.cos(A);
            colSinD[c] = Math.sin(D);
            colCosD[c] = Math.cos(D);
        }
        for (let r = 0; r < rows; r++) {
            const yy = oy + r * gap + t * 26;
            const B = Math.sin(yy * 0.017 + t * 0.4) * 1.8;
            const C = yy * 0.011;
            rowSinB[r] = Math.sin(B);
            rowCosB[r] = Math.cos(B);
            rowSinC[r] = Math.sin(C);
            rowCosC[r] = Math.cos(C);
        }
        const norm = Array.from({ length: NORM }, () => new Path2D());
        const hot = Array.from({ length: HOT }, () => new Path2D());
        // only the wisps that can reach this row
        /** @type {typeof live} */
        const near = [];

        for (let r = 0; r < rows; r++) {
            const gy = oy + r * gap;
            near.length = 0;
            for (const p of live) {
                const dy = gy - p.y;
                if (dy * dy <= p.reach) near.push(p);
            }
            const sB = rowSinB[r],
                cB = rowCosB[r],
                sC = rowSinC[r],
                cC = rowCosC[r];
            for (let c = 0; c < cols; c++) {
                const gx = ox + c * gap;
                const a = colSinA[c] * cB + colCosA[c] * sB;
                const b = sC * colCosD[c] + cC * colSinD[c];
                const n = (a * b + 1) / 2;
                // ambient tendrils: only the peaks of the noise light up
                const tendril = Math.max(0, n - 0.62) / 0.38;
                let k = tendril * tendril * 0.32;
                // and they lift the dots a touch, like heat shimmer
                let px = 0,
                    py = -tendril * 3;
                // wisp edges get torn by the same turbulence
                const tear = 0.15 + 0.85 * n * n;
                for (const p of near) {
                    const dx = gx - p.x,
                        dy = gy - p.y;
                    const d2 = dx * dx + dy * dy;
                    if (d2 > p.reach) continue;
                    const g = Math.exp(-d2 / p.r2) * p.amp * tear;
                    k += g;
                    // the dots get carried along with the smoke
                    px += p.vx * g * 0.05;
                    py += p.vy * g * 0.05;
                }
                k = Math.min(k, 1);
                // fractional size and position: canvas antialiases the
                // edges, so dots glide and swell instead of stepping a
                // whole pixel at a time. At rest they still land on whole
                // pixels, since the grid origin is rounded.
                const s = (2 + k * 3.5) * dpr;
                const x = (gx + px) * dpr - s / 2;
                const y = (gy + py) * dpr - s / 2;
                if (k > 0.55)
                    hot[Math.min(HOT - 1, ((k - 0.55) / 0.45) * HOT) | 0].rect(x, y, s, s);
                else norm[Math.min(NORM - 1, (k / 0.55) * NORM) | 0].rect(x, y, s, s);
            }
        }

        ctx.setTransform(1, 0, 0, 1, 0, 0);
        ctx.clearRect(0, 0, canvas.width, canvas.height);
        // each step is drawn at its lower edge, so resting dots keep their 0.16
        ctx.fillStyle = tone;
        for (let i = 0; i < NORM; i++) {
            ctx.globalAlpha = 0.16 + (i / NORM) * 0.55 * 0.6;
            ctx.fill(norm[i]);
        }
        ctx.fillStyle = hotTone;
        for (let i = 0; i < HOT; i++) {
            ctx.globalAlpha = 0.35 + (0.55 + ((i + 0.5) / HOT) * 0.45) * 0.65;
            ctx.fill(hot[i]);
        }
        ctx.globalAlpha = 1;
    };

    /** @param {number} now */
    const loop = (now) => {
        raf = visible ? requestAnimationFrame(loop) : 0;
        if (++frame % every) return;
        const dt = (Math.min(now - (last || now), 100) / 1000) * PACE;
        last = now;
        // a held cursor flickers like a candle: small wisps, often
        if (pointer && now - lastEmit > 45) {
            lastEmit = now;
            emit(
                pointer.x + (Math.random() - 0.5) * 8,
                pointer.y,
                (Math.random() - 0.5) * 30,
                -40,
                0.5,
                10,
            );
        }
        if (now > nextAmbient) {
            // a stray wisp curls up from the lower half now and then, so
            // phones (no hover) get some life too
            const x = w * (0.1 + Math.random() * 0.8);
            const y = h * (0.6 + Math.random() * 0.3);
            for (let i = 0; i < 3; i++)
                emit(
                    x + (Math.random() - 0.5) * 30,
                    y + i * 14,
                    (Math.random() - 0.5) * 20,
                    -30 - Math.random() * 30,
                    0.45,
                    18,
                );
            nextAmbient = now + 1500 + Math.random() * 1500;
        }
        const t0 = performance.now();
        step(dt, (now / 1000) * PACE);
        draw(now);
        // smoothed cost of a frame. Keep the field under ~6ms of every 16ms
        // so scrolling still gets the rest: a phone that needs 10ms draws
        // every 2nd frame (30fps), one that needs 15ms every 3rd (20fps).
        cost = cost * 0.9 + (performance.now() - t0) * 0.1;
        every = Math.min(3, Math.max(FLOOR, Math.ceil(cost / 6)));
    };

    const start = () => {
        if (!raf && visible && !reduced.matches) {
            last = 0;
            raf = requestAnimationFrame(loop);
        }
    };

    /** @param {PointerEvent} e */
    const local = (e) => {
        const b = host.getBoundingClientRect();
        return { x: e.clientX - b.left, y: e.clientY - b.top };
    };
    const off = new AbortController();
    const { signal } = off;
    host.addEventListener(
        "pointermove",
        (e) => {
            if (e.pointerType !== "mouse" || reduced.matches) return;
            pointer = local(e);
            // moving sheds bigger wisps that inherit some of the motion
            if (!emitted) emitted = pointer;
            const dx = pointer.x - emitted.x,
                dy = pointer.y - emitted.y;
            if (Math.hypot(dx, dy) > 22) {
                emit(pointer.x, pointer.y, dx * 1.5, dy * 1.5 - 30, 0.6, 14);
                emitted = pointer;
            }
        },
        { signal },
    );
    host.addEventListener("pointerleave", () => (pointer = emitted = null), { signal });
    host.addEventListener(
        "pointerdown",
        (e) => {
            if (reduced.matches) return;
            const { x, y } = local(e);
            for (let i = 0; i < 12; i++) {
                const a = -Math.PI / 2 + (Math.random() - 0.5) * 2.2;
                const v = 60 + Math.random() * 140;
                emit(x, y, Math.cos(a) * v, Math.sin(a) * v, 0.6, 12 + Math.random() * 10);
            }
        },
        { signal },
    );
    reduced.addEventListener(
        "change",
        () => {
            wisps.length = 0;
            draw(performance.now());
            start();
        },
        { signal },
    );

    const sized = new ResizeObserver(resize);
    sized.observe(host);
    const seen = new IntersectionObserver(([entry]) => {
        visible = entry.isIntersecting;
        start();
    });
    seen.observe(host);
    // a static frame still has to recolour when the theme flips
    const themed = new MutationObserver(() => {
        readTones();
        draw(performance.now());
    });
    themed.observe(document.documentElement, {
        attributes: true,
        attributeFilter: ["class", "data-theme"],
    });

    return () => {
        off.abort();
        sized.disconnect();
        seen.disconnect();
        themed.disconnect();
        cancelAnimationFrame(raf);
        raf = 0;
        visible = false;
    };
}
