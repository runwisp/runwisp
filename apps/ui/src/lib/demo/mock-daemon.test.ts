// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import spec from "../../../../runwisp/openapi.json";
import { MockDaemon, NOT_IN_DEMO } from "./mock-daemon";
import { parseSnapshot } from "./snapshot";

// Daemon routes the Web UI never calls, so the demo needn't answer them. A new
// endpoint fails the test below until it is mocked or listed here.
const NOT_MOCKED = new Set([
    // The demo is always signed in.
    "GET /api/auth/challenge",
    "POST /api/auth/login",
    "GET /api/auth/launch-ticket",
    "POST /api/auth/launch-ticket",
    // CLI, TUI, webhook and local-socket callers only.
    "GET /api/daemon/identity",
    "GET /api/daemon/log/stream",
    "POST /api/hooks/tasks/{taskName}/run",
    "POST /api/hooks/tasks/{taskName}/start",
    "POST /api/hooks/tasks/{taskName}/stop",
    "POST /api/hooks/tasks/{taskName}/restart",
    "GET /api/local/credentials",
    "POST /api/local/viewer-password",
    // Replies are off in the demo, and no agent is ever at work.
    "POST /api/runs/{runId}/reply",
    "POST /api/runs/{runId}/answer",
    "GET /api/runs/{runId}/chat/stream",
]);

const routes = Object.entries(spec.paths).flatMap(([path, ops]) =>
    Object.keys(ops).map((method) => `${method.toUpperCase()} ${path}`),
);

describe("demo mock daemon", () => {
    let daemon: MockDaemon;
    beforeAll(() => {
        vi.useFakeTimers();
        vi.spyOn(console, "warn").mockImplementation(() => {});
        const empty = {
            capturedAt: 0,
            daemon: {},
            system: {},
            tasks: [],
            notifications: [],
            runs: [],
            logs: {},
            frames: {},
            chats: {},
        };
        daemon = new MockDaemon(parseSnapshot(empty, 0));
    });
    afterAll(() => {
        vi.useRealTimers();
        vi.restoreAllMocks();
    });

    it.each(routes.filter((r) => !NOT_MOCKED.has(r)))("answers %s", async (route) => {
        const [method = "", path = ""] = route.split(" ");
        const url = new URL(path.replaceAll(/\{\w+\}/g, "1"), "http://demo");
        const controller = new AbortController();
        const res = await daemon.handle(
            new Request(url, { method, signal: controller.signal, body: bodyFor(method) }),
            url,
        );
        controller.abort();
        // SSE bodies never end; only the fallback's JSON matters.
        const sse = res.headers.get("content-type") === "text/event-stream";
        const text = sse ? "" : await res.text();
        expect(text).not.toContain(NOT_IN_DEMO);
    });

    it("charts the last hour in 5-second buckets though the request took a moment", async () => {
        const since = new Date(Date.now() - 3_600_000).toISOString();
        const url = new URL(`/api/system/usage?since=${since}`, "http://demo");
        vi.advanceTimersByTime(50);
        const res = await daemon.handle(new Request(url), url);
        expect(await res.json()).toMatchObject({ step: 5_000 });
    });

    it("lists only routes the daemon still has", () => {
        expect([...NOT_MOCKED].filter((r) => !routes.includes(r))).toEqual([]);
    });
});

const bodyFor = (method: string) => (method === "GET" ? null : "{}");
