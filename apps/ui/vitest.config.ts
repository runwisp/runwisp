// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { defineConfig } from "vitest/config";
import { svelte, vitePreprocess } from "@sveltejs/vite-plugin-svelte";
import path from "node:path";

export default defineConfig({
    plugins: [
        {
            // packages/js tests mock Nuxt's virtual modules ("#imports", "#runwisp/nuxt").
            // Vite would look any "#" id up in this package's `imports` and fail
            // before the mock applies.
            name: "nuxt-virtual-modules",
            enforce: "pre",
            resolveId: (id, importer) =>
                id.startsWith("#") && importer?.includes("/packages/js/src/")
                    ? `\0${id}`
                    : undefined,
        },
        svelte({
            preprocess: vitePreprocess(),
            compilerOptions: { runes: true },
        }),
    ],
    test: {
        include: [
            "src/**/*.test.ts",
            "../../packages/ui/src/**/*.test.ts",
            "../../packages/common/src/**/*.test.ts",
            "../../packages/js/src/**/*.test.ts",
        ],
        environment: "node",
        server: {
            deps: {
                inline: [/\.svelte\.ts$/, /\.svelte$/],
            },
        },
        coverage: {
            provider: "v8",
            reporter: ["text", "lcov"],
            reportsDirectory: "./coverage",
            allowExternal: true,
            include: [
                "src/**/*.{ts,svelte,svelte.ts}",
                "**/packages/ui/src/lib/utils/format.ts",
                "**/packages/ui/src/lib/utils/error.ts",
                "**/packages/ui/src/lib/utils/usage-series.ts",
                "**/packages/ui/src/lib/utils/usage-stack.ts",
                "**/packages/ui/src/lib/utils/resource-rows.ts",
                "**/packages/ui/src/lib/utils/timed-series.ts",
                "**/packages/ui/src/lib/utils/poll.ts",
                "**/packages/ui/src/lib/utils/id.ts",
                "**/packages/ui/src/lib/components/dashboard/run-helpers.ts",
                "**/packages/ui/src/lib/components/dashboard/run-filters.ts",
                "**/packages/ui/src/lib/components/dashboard/status-config.ts",
                "**/packages/ui/src/lib/components/button-styles.ts",
                "**/packages/ui/src/lib/utils/ticking-now.svelte.ts",
                "**/packages/ui/src/lib/utils/clipboard.svelte.ts",
                "**/packages/ui/src/lib/utils/theme.svelte.ts",
                "**/packages/ui/src/lib/log-console/ansi.ts",
                "**/packages/ui/src/lib/log-console/log-find.svelte.ts",
                "**/packages/ui/src/lib/log-console/highlight-scroll.ts",
                "**/packages/ui/src/lib/log-console/types.ts",
                "**/packages/ui/src/lib/log-console/LogCache.svelte.ts",
                "**/packages/ui/src/lib/log-console/LogFetcher.svelte.ts",
                "**/packages/ui/src/lib/utils/toast.svelte.ts",
                "**/packages/ui/src/lib/utils/debounce.ts",
                "**/packages/ui/src/lib/utils/run-motion.ts",
                "**/packages/ui/src/lib/actions/row-motion.ts",
                "**/packages/common/src/utils/ulid.ts",
                "**/packages/common/src/utils/logger.ts",
                "**/packages/common/src/types.ts",
                "**/packages/js/src/**/*.ts",
            ],
            exclude: [
                "src/**/*.test.ts",
                "src/**/*.spec.ts",
                "test/**",
                "**/packages/ui/src/**/*.test.ts",
                "**/packages/common/src/**/*.test.ts",
                "**/packages/js/src/**/*.test.ts",
            ],
        },
    },
    resolve: {
        alias: {
            "$app/env": path.resolve(import.meta.dirname, "./test/stubs/app-env.ts"),
            "$app/paths": path.resolve(import.meta.dirname, "./test/stubs/app-paths.ts"),
            "$app/navigation": path.resolve(import.meta.dirname, "./test/stubs/app-navigation.ts"),
        },
    },
});
