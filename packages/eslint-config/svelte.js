// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import prettier from "eslint-config-prettier";
import svelte from "eslint-plugin-svelte";
import globals from "globals";
import ts from "typescript-eslint";

import { config as baseConfig } from "./base.js";

/**
 * Creates a shared ESLint config for Svelte packages.
 *
 * @param {{ svelteConfig?: unknown, extraIgnores?: string[] }} options
 * @returns {import("eslint").Linter.Config[]}
 */
export function createSvelteConfig({ svelteConfig, extraIgnores = [] }) {
    return [
        ...baseConfig,
        ...svelte.configs.recommended,
        prettier,
        ...svelte.configs.prettier,
        { ignores: extraIgnores },
        {
            languageOptions: {
                globals: { ...globals.browser, ...globals.node },
            },
            rules: {
                "no-undef": "off",
                // One import style for the shared library: the barrel.
                "no-restricted-imports": [
                    "error",
                    {
                        patterns: [
                            {
                                group: ["@runwisp/ui/components/*"],
                                message: 'Import from "@runwisp/ui" instead.',
                            },
                        ],
                    },
                ],
            },
        },
        {
            files: ["**/*.ts"],
            languageOptions: {
                // extraFileExtensions must match the .svelte block below: the
                // project service reloads every TS program whenever it changes
                // between consecutive files, which made lint ~10x slower.
                parserOptions: { projectService: true, extraFileExtensions: [".svelte"] },
            },
        },
        {
            files: ["**/*.svelte", "**/*.svelte.ts", "**/*.svelte.js"],
            plugins: { "@typescript-eslint": ts.plugin },
            languageOptions: {
                parserOptions: {
                    projectService: true,
                    extraFileExtensions: [".svelte"],
                    parser: ts.parser,
                    svelteConfig,
                },
            },
            rules: {
                "@typescript-eslint/no-deprecated": "error",
                "@typescript-eslint/no-floating-promises": "error",
                "@typescript-eslint/no-misused-promises": "error",
                "no-unused-vars": "off",
                // `let { value = $bindable("") } = $props()` reads as a dead store to
                // core ESLint — the component only ever writes `value`, so the
                // initializer looks unused. It isn't: it is the prop's fallback when
                // the parent doesn't bind. Runes make this pattern legitimate.
                "no-useless-assignment": "off",
            },
        },
    ];
}
