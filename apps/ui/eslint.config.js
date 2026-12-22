// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { createSvelteConfig } from "@runwisp/eslint-config/svelte";
import { fileURLToPath } from "node:url";
import { defineConfig, includeIgnoreFile } from "eslint/config";

const gitignorePath = fileURLToPath(new URL("./.gitignore", import.meta.url));

export default defineConfig(
    includeIgnoreFile(gitignorePath),
    ...createSvelteConfig({
        extraIgnores: [
            "**/*.config.*",
            "**/*.cjs",
            ".svelte-kit/**",
            "build/**",
            "e2e/**",
            "node_modules/**",
            "scripts/**",
            "test-results/**",
        ],
    }),
);
