// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The static browser demo (`bun run web-demo`, VITE_DEMO=1) has no daemon:
// this routes the Web UI's /api requests to a MockDaemon in the page instead.
// Imported first by hooks.client.ts, so fetch is patched before any module
// captures it (event-source-polyfill reads globalThis.fetch at load). In the
// regular build VITE_DEMO is unset and all of this is tree-shaken away.

import { MockDaemon } from "./mock-daemon";
import { parseSnapshot } from "./snapshot";

export const DEMO = Boolean(import.meta.env.VITE_DEMO);

if (DEMO) {
    const realFetch = globalThis.fetch.bind(globalThis);
    const daemon = realFetch("/demo-snapshot.json")
        .then((res) => res.json())
        .then((raw: unknown) => new MockDaemon(parseSnapshot(raw, Date.now())));

    globalThis.fetch = async (input, init) => {
        const req = new Request(input, init);
        const url = new URL(req.url);
        if (url.origin !== location.origin || !url.pathname.startsWith("/api/")) {
            return realFetch(input, init);
        }
        return (await daemon).handle(req, url);
    };
}
