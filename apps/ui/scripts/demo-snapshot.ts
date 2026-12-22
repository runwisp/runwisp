// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Captures the data behind the static browser demo (`bun run web-demo`): boots
// the demo-seeded daemon the screenshot harness uses, reads its tasks, runs,
// logs and notifications over the REST API, and writes them next to the demo
// build as demo-snapshot.json. src/lib/demo/ serves that file as a mock daemon
// inside the browser, so the demo always shows the real "Acme Notes" config and
// the daemon's real response shapes.

import { readFile, writeFile } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import type { DaemonState } from "../e2e/fixtures/daemon-state.js";
import { sleep } from "../e2e/fixtures/daemon-boot.js";
import globalTeardown from "../e2e/global-teardown.js";
import { bootDemoDaemon } from "../e2e/screenshots/global-setup.js";

const __dirname = dirname(fileURLToPath(import.meta.url));
const OUT = resolve(__dirname, "../build-demo/demo-snapshot.json");
// Long logs only bloat the download, so the demo keeps the start of each.
const MAX_LOG_LINES = 400;

await bootDemoDaemon();
try {
    const state: DaemonState = JSON.parse(
        await readFile(resolve(__dirname, "../e2e/.state.json"), "utf-8"),
    );
    const get = async (path: string) => {
        const res = await fetch(`http://127.0.0.1:${state.port}${path}`, {
            headers: { Authorization: `Bearer ${state.token}` },
        });
        if (!res.ok) throw new Error(`${path}: ${res.status}`);
        return res.json();
    };

    // Let services boot and print a little, so the demo opens on a live daemon.
    await sleep(8000);

    const runs = [];
    for (let offset = 0; ; offset += 1000) {
        const page = await get(`/api/runs?limit=1000&offset=${offset}`);
        runs.push(...page.items);
        if (runs.length >= page.total || page.items.length === 0) break;
    }

    const logs: Record<string, { n: number; frameCount?: number }[]> = {};
    // Redraw history of in-place lines (progress bars), keyed runId/line.
    const frames: Record<string, unknown> = {};
    const chats: Record<string, unknown> = {};
    for (const run of runs) {
        if (run.chatId) chats[run.chatId] ??= await get(`/api/runs/${run.id}/chat`);
        if (run.endReason === "skipped") continue;
        const page = await get(`/api/runs/${run.id}/log?from=0&limit=${MAX_LOG_LINES}`);
        logs[run.id] = page.lines ?? [];
        for (const line of logs[run.id]) {
            if (!line.frameCount) continue;
            const history = await get(`/api/runs/${run.id}/log/line/${line.n}/history`);
            frames[`${run.id}/${line.n}`] = history.frames ?? [];
        }
    }

    const snapshot = {
        capturedAt: Date.now(),
        // The demo is public: keep this machine's name, paths and port out of it.
        daemon: { ...(await get("/api/daemon")), fingerprint: "acme-notes", port: 9477 },
        system: { ...(await get("/api/system")), host: "acme-prod-1", workDir: "/srv/acme-notes" },
        tasks: (await get("/api/tasks")).items ?? [],
        notifications: (await get("/api/notifications?limit=500")).items ?? [],
        runs,
        logs,
        frames,
        chats,
    };
    await writeFile(OUT, JSON.stringify(snapshot).replaceAll(state.dataDir, "/srv/acme-notes"));
    console.log(`[demo-snapshot] ${runs.length} runs → ${OUT}`);
} finally {
    await globalTeardown();
}
