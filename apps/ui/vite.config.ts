// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { fileURLToPath } from "node:url";

import tailwindcss from "@tailwindcss/vite";
import adapter from "@sveltejs/adapter-static";
import { sveltekit } from "@sveltejs/kit/vite";
import { vitePreprocess } from "@sveltejs/vite-plugin-svelte";
import { defineConfig } from "vite";

// Resolve @runwisp/ui to this repo's packages/ui source directly. In a git
// worktree (e.g. Cline's), node_modules is borrowed from the main checkout —
// possibly on a different branch — so the bare specifier would compile stale
// components while Tailwind scans the worktree's sources. The make dependency
// graph already assumes packages/ui (UI_LIB_SOURCES); this alias matches it.
const uiLib = fileURLToPath(new URL("../../packages/ui/src/lib", import.meta.url));

export default defineConfig({
    plugins: [
        tailwindcss(),
        sveltekit({
            preprocess: vitePreprocess(),
            adapter: adapter({
                // VITE_DEMO builds the static browser demo (src/lib/demo) instead.
                pages: process.env.VITE_DEMO ? "build-demo" : "build",
                assets: process.env.VITE_DEMO ? "build-demo" : "build",
                fallback: "index.html",
                precompress: false,
                strict: false,
            }),
            // CSP for scripts/styles is delivered as a <meta> in each page's <head>
            // (hash mode): SvelteKit computes the hash of its own inline bootstrap
            // and lists it in script-src, so we can drop 'unsafe-inline' for scripts
            // entirely. The daemon's HTTP header (internal/server/routes.go) sets the
            // remaining directives (img/connect/font/frame-ancestors/...) and
            // deliberately does NOT set script-src/style-src, leaving those to this
            // meta so the two policies don't intersect into a broken result.
            csp: {
                mode: "hash",
                directives: {
                    "script-src": ["self"],
                    "style-src": ["self", "unsafe-inline"],
                },
            },
            paths: {
                base: "",
            },
            prerender: {
                handleMissingId: "ignore",
                handleUnseenRoutes: "ignore",
                handleHttpError: ({ status, path }) => {
                    // Ignore 404s for favicon and other missing assets
                    if (
                        status === 404 &&
                        (path.includes("favicon") || path.includes(".png") || path.includes(".ico"))
                    ) {
                        return;
                    }
                    throw new Error(`${status} ${path}`);
                },
            },
        }),
    ],
    resolve: {
        alias: [
            { find: /^@runwisp\/ui$/, replacement: `${uiLib}/index.ts` },
            { find: /^@runwisp\/ui\/(.*)$/, replacement: `${uiLib}/$1` },
        ],
    },
    // The browser demo's fetch patch must run before any module that captures
    // fetch, so it can't share a chunk with one (src/lib/demo/index.ts).
    ...(process.env.VITE_DEMO && {
        build: {
            rolldownOptions: {
                output: {
                    codeSplitting: { groups: [{ name: "demo", test: /\/src\/lib\/demo\// }] },
                },
            },
        },
    }),
    server: {
        port: 3000,
        strictPort: false,
    },
});
