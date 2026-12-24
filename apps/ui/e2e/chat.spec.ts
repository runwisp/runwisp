// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures/test-base";
import { getLatestRun, runVerdict, triggerRunViaAPI, waitForRunEnded } from "./fixtures/api";

const chat = (page: Page) => page.getByTestId("chat");
const turns = (page: Page) => page.getByTestId("chat-turn");

test.describe("agent chat", () => {
    test("a run without an agent loads none of the chat's code", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const scripts = new Set<string>();
        page.on("request", (req) => {
            if (req.resourceType() === "script") scripts.add(new URL(req.url()).pathname);
        });
        const plain = await triggerRunViaAPI(page, "bare-task", daemonState.token);
        await page.goto(`/tasks/bare-task/${plain.id}`);
        await expect(runVerdict(page, "succeeded")).toBeVisible();
        await expect(page.getByRole("button", { name: "Chat", exact: true })).toHaveCount(0);
        const before = scripts.size;

        const run = await triggerRunViaAPI(page, "agent-task", daemonState.token);
        await page.goto(`/tasks/agent-task/${run.id}`);
        await expect(chat(page)).toBeVisible();
        expect(scripts.size).toBeGreaterThan(before);
    });

    test("explains a failed run and takes replies, one after another", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await triggerRunViaAPI(page, "agent-task", daemonState.token);
        await page.goto(`/tasks/agent-task/${run.id}`);
        await expect(runVerdict(page, "failed")).toBeVisible();

        const first = turns(page).first();
        await expect(first.getByRole("button", { name: /echo locked/ })).toContainText("exit 11");
        await expect(first.locator("strong", { hasText: "Locked" })).toBeVisible();
        await expect(first).toContainText("<b>Not bold</b>");
        await expect(first.getByRole("link")).toHaveCount(0);

        // What the agent did is folded under the answer.
        await expect(first.getByTitle("rustic list locks")).toBeHidden();
        await first.getByText(/1 step/).click();
        await expect(first.getByTitle("rustic list locks")).toBeVisible();

        // The second message waits for the turn the first one started.
        const reply = page.getByRole("textbox", { name: "Reply to Claude" });
        await reply.fill("slow please");
        await reply.press("Enter");
        await expect(turns(page)).toHaveCount(2);
        await reply.fill("what now?");
        await reply.press("Enter");
        await expect(page.getByText("Sent when Claude is done:")).toBeVisible();
        // It is sent even when the chat isn't in view at that moment.
        await page.getByRole("button", { name: "Log", exact: true }).click();
        await expect(chat(page)).toHaveCount(0);
        await expect
            .poll(async () => (await getLatestRun(page, "agent-task", daemonState.token))?.message)
            .toBe("what now?");
        await page.getByRole("button", { name: "Chat", exact: true }).click();
        await expect(turns(page).nth(1)).toContainText("Took a while.");
        await expect(turns(page)).toHaveCount(3);
        await expect(turns(page).nth(2)).toContainText("Run it again.");

        // Talking about the failure doesn't make the task healthy.
        await expect(page.getByTestId("task-state")).toHaveText("Last run failed");

        // The log is one click away, also after a reload on another turn.
        await page.goto(`/tasks/agent-task/${run.id}`);
        await expect(turns(page)).toHaveCount(3);
        await page.getByRole("button", { name: "Log", exact: true }).click();
        await expect(chat(page)).toHaveCount(0);
        await expect(page.getByText("● Bash  rustic list locks")).toBeVisible();

        // A link to a line of the log opens the log.
        await page.goto(`/tasks/agent-task/${run.id}?line=1`);
        await expect(page.getByText("● Bash  rustic list locks")).toBeVisible();
        await expect(chat(page)).toHaveCount(0);
    });

    test("a reply the run filters hide stays in the chat it continues", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await triggerRunViaAPI(page, "agent-task", daemonState.token);
        await page.goto(`/tasks/agent-task/${run.id}`);
        await expect(runVerdict(page, "failed")).toBeVisible();
        await page.getByTitle("Filter runs").click();
        await page.getByRole("checkbox", { name: "Failed", exact: true }).check();
        await page.keyboard.press("Escape");

        const reply = page.getByRole("textbox", { name: "Reply to Claude" });
        await reply.fill("and now?");
        await reply.press("Enter");
        await expect(turns(page)).toHaveCount(2);
        await expect(turns(page).nth(1)).toContainText("and now?");
        await expect(page).toHaveURL(new RegExp(run.id));
    });

    test("shows an answer too nested to format as plain text", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await triggerRunViaAPI(page, "agent-task", daemonState.token);
        await page.goto(`/tasks/agent-task/${run.id}`);
        await expect(runVerdict(page, "failed")).toBeVisible();
        const reply = page.getByRole("textbox", { name: "Reply to Claude" });
        await reply.fill("nested please");
        await reply.press("Enter");
        await expect(turns(page).nth(1)).toContainText("deep down");
        await expect(reply).toBeEnabled();
    });

    test("asks for approval where it can be answered", async ({
        authenticatedPage: page,
        daemonState,
    }) => {
        const run = await triggerRunViaAPI(page, "agent-ask-task", daemonState.token);
        await page.goto("/");
        const card = page
            .getByRole("main")
            .getByRole("button")
            .filter({ hasText: "agent-ask-task" })
            .filter({ hasText: "Needs input" })
            .first();
        await card.click();
        await expect(page).toHaveURL(new RegExp(run.id));

        await expect(runVerdict(page, "needs_input")).toBeVisible();
        const question = page.getByRole("group", { name: "Claude asks for approval" });
        await expect(question).toContainText("rustic unlock");
        await expect(page.getByRole("textbox", { name: "Reply to Claude" })).toHaveCount(0);

        await question.getByRole("button", { name: "Deny" }).click();
        await expect(question).toHaveCount(0);
        await expect(turns(page).first()).toContainText("Left it locked.");
        await waitForRunEnded(page, run.id, daemonState.token);
        await expect(runVerdict(page, "succeeded")).toBeVisible();
    });
});
