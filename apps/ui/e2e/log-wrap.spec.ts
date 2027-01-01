// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { type Page, test, expect } from "./fixtures/test-base";
import { runVerdict, triggerRunViaUI } from "./fixtures/api";

// The rendered log lines, top to bottom: number, and where the text is drawn.
async function drawnLines(page: Page) {
    return page.locator("main [data-find-line]").evaluateAll((els) =>
        els.map((el) => {
            const text = document.createRange();
            text.selectNodeContents(el);
            const { top, bottom } = text.getBoundingClientRect();
            return { line: Number(el.getAttribute("data-find-line")), top, bottom };
        }),
    );
}

test.describe("log console scrolling", () => {
    test("wrapped lines don't overlap, and toggling keeps the reader's place", async ({
        authenticatedPage: page,
    }) => {
        await page.goto("/tasks/wide-output-task");
        await triggerRunViaUI(page, "wide-output-task");
        await expect(runVerdict(page, "succeeded")).toBeVisible({ timeout: 30_000 });
        const main = page.getByRole("main");
        await expect(main.getByText("row 300 ")).toBeVisible({ timeout: 10_000 });

        await main.getByText("row 300 ").hover();
        await page.mouse.wheel(0, -2000);
        const viewTop = await main
            .locator("[data-find-line]")
            .first()
            .evaluate((el) => {
                let box = el.parentElement;
                while (box && getComputedStyle(box).overflowY !== "auto") box = box.parentElement;
                // The log scrolls on under the toolbar, which the padding makes room for.
                return box
                    ? box.getBoundingClientRect().top + parseFloat(getComputedStyle(box).paddingTop)
                    : 0;
            });
        const topLine = async () => (await drawnLines(page)).find((l) => l.bottom > viewTop)?.line;
        let reading: number | undefined;
        // The wheel scrolls smoothly: wait until it has come to rest.
        await expect(async () => {
            reading = await topLine();
            expect(reading).toBeLessThan(280);
            await page.waitForTimeout(150);
            expect(await topLine()).toBe(reading);
        }).toPass();

        const toggle = main.getByRole("button", { name: "Toggle line wrapping" });
        await toggle.click();
        await expect
            .poll(async () => (await drawnLines(page)).some((l) => l.bottom - l.top > 30))
            .toBe(true);
        expect(await topLine()).toBe(reading);
        const wrapped = await drawnLines(page);
        for (const [i, line] of wrapped.entries()) {
            const next = wrapped[i + 1];
            if (!next) continue;
            expect(line.bottom, `line ${String(line.line)}`).toBeLessThanOrEqual(next.top);
            expect(next.top - line.bottom, `gap under ${String(line.line)}`).toBeLessThan(8);
        }

        await toggle.click();
        await expect
            .poll(async () => (await drawnLines(page)).every((l) => l.bottom - l.top < 30))
            .toBe(true);
        expect(await topLine()).toBe(reading);
    });

    test("scrolling up a little in a fast log stops following it", async ({
        authenticatedPage: page,
    }) => {
        await page.goto("/tasks/chatty-task");
        await triggerRunViaUI(page, "chatty-task");
        const main = page.getByRole("main");
        const jump = main.getByRole("button", { name: "Scroll to bottom" });
        await expect(main.getByText("chatty 60", { exact: true })).toBeVisible();
        await expect(jump).toBeHidden();

        await main
            .getByText(/^chatty \d+$/)
            .last()
            .hover();
        for (let i = 0; i < 5; i++) await page.mouse.wheel(0, -8);
        await expect(jump).toBeVisible();
        const firstLine = async () => (await drawnLines(page)).at(0)?.line;
        const reading = await firstLine();
        await page.waitForTimeout(500);
        expect(await firstLine()).toBe(reading);

        await jump.click();
        await expect(jump).toBeHidden();
        await expect(main.getByText("chatty 250", { exact: true })).toBeVisible({
            timeout: 30_000,
        });
    });

    test("lines that arrive before a scroll event don't stop following the tail", async ({
        authenticatedPage: page,
    }) => {
        await page.goto("/tasks/wide-output-task");
        await triggerRunViaUI(page, "wide-output-task");
        await expect(runVerdict(page, "succeeded")).toBeVisible({ timeout: 30_000 });
        const main = page.getByRole("main");
        const jump = main.getByRole("button", { name: "Scroll to bottom" });
        await expect(main.getByText("row 300 ")).toBeVisible();
        await expect(jump).toBeHidden();

        // The browser reports a scroll a frame late, and a chatty run has grown by then.
        await main
            .locator("[data-find-line]")
            .first()
            .evaluate((el) => {
                let box = el.parentElement;
                while (box && getComputedStyle(box).overflowY !== "auto") box = box.parentElement;
                if (!box) throw new Error("no scroll container");
                Object.defineProperty(box, "scrollHeight", {
                    value: box.scrollHeight + 2000,
                    configurable: true,
                });
                box.dispatchEvent(new Event("scroll"));
                Reflect.deleteProperty(box, "scrollHeight");
            });
        await page.waitForTimeout(200);
        await expect(jump).toBeHidden();

        await main.getByText("row 300 ").hover();
        await page.mouse.wheel(0, -2000);
        await expect(jump).toBeVisible();
    });
});
