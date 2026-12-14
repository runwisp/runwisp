// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Serves a static build the way Cloudflare Pages does: a file if one matches,
// else the SPA fallback. Used by the web demo e2e (playwright.config.ts).
// Usage: bun scripts/serve-static.ts <dir> <port>

const [root = "build-demo", port = "4777"] = process.argv.slice(2);

Bun.serve({
    hostname: "127.0.0.1",
    port: Number(port),
    async fetch(req) {
        const path = new URL(req.url).pathname;
        for (const candidate of [path, `${path}.html`, `${path}/index.html`]) {
            const file = Bun.file(root + candidate);
            if (candidate !== "/" && (await file.exists())) return new Response(file);
        }
        return new Response(Bun.file(`${root}/index.html`));
    },
});
