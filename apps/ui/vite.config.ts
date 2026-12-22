// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { fileURLToPath } from "node:url";

import tailwindcss from "@tailwindcss/vite";
import { sveltekit } from "@sveltejs/kit/vite";
import { defineConfig } from "vite";

// Resolve @runwisp/ui to this repo's packages/ui source directly. In a git
// worktree (e.g. Cline's), node_modules is borrowed from the main checkout —
// possibly on a different branch — so the bare specifier would compile stale
// components while Tailwind scans the worktree's sources. The make dependency
// graph already assumes packages/ui (UI_LIB_SOURCES); this alias matches it.
const uiLib = fileURLToPath(new URL("../../packages/ui/src/lib", import.meta.url));

export default defineConfig({
    plugins: [tailwindcss(), sveltekit()],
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
