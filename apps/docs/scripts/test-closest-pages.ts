// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later
//
// test-closest-pages.ts: checks which pages the 404 page suggests for a wrong
// address. Run with `bun scripts/test-closest-pages.ts`.

import assert from "node:assert/strict";
import { closestPages } from "../src/lib/closest-pages";

const pages = [
    { href: "/", label: "Welcome" },
    { href: "/getting-started/quick-start/", label: "Installation" },
    { href: "/concepts/scheduling/", label: "Scheduling" },
    { href: "/concepts/retries/", label: "Failures, retries & timeouts" },
    { href: "/configuration/tasks/", label: "[tasks.*]" },
    { href: "/configuration/services/", label: "[services.*]" },
    { href: "/coming-from/cron/", label: "From cron" },
    { href: "/operations/logging/", label: "Daemon log" },
    { href: "/api/operations/runtask/", label: "Trigger a new run" },
];

const expected: Record<string, string | undefined> = {
    "/configuration/task/": "/configuration/tasks/",
    "/Configuration/Tasks.html": "/configuration/tasks/",
    "/scheduling": "/concepts/scheduling/",
    "/concepts/shceduling/": "/concepts/scheduling/",
    "/docs/cron/": "/coming-from/cron/",
    "/install": "/getting-started/quick-start/",
    "/tasks/retry": "/concepts/retries/",
    "/api/run-task": "/api/operations/runtask/",
    "/wp-admin/": undefined,
    "/zzz": undefined,
    "/%F0%9F%98%80/": undefined,
    "/404.html": undefined,
};

for (const [path, href] of Object.entries(expected)) {
    assert.equal(closestPages(path, pages, 4)[0]?.href, href, path);
}
assert.equal(closestPages("/configuration/", pages, 1).length, 1);
// API pages are suggested only for API addresses.
assert.ok(closestPages("/run", pages, 4).every((page) => !page.href.startsWith("/api/")));

console.log(`closest-pages: ${String(Object.keys(expected).length)} addresses OK`);
