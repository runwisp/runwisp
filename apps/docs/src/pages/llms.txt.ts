// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Curated llms.txt index (https://llmstxt.org). Section order is hand-defined
// here; per-page titles/descriptions are pulled from frontmatter so the index
// never drifts as pages change. Every link points at the page's `.md` twin
// (served by `[...slug].md.ts`), so an agent following a link gets Markdown
// without relying on content negotiation.

import type { APIRoute } from "astro";
import { getCollection } from "astro:content";
import { SKILL_PATH } from "../lib/skill";

const SITE = "https://docs.runwisp.com";

const SUMMARY =
    "One small Go binary that replaces crond + supervisord: it schedules tasks and " +
    "supervises long-running services, and persists every run's exit code, duration, " +
    "timestamps, and captured stdout/stderr. Runs are browsable from an embedded " +
    "Web UI, a TUI, and a REST API. Works offline, with no database or other services to install. " +
    "Every task is defined in a single runwisp.toml; the API and UI are read-only + trigger.";

// Ordered sections of human docs. Mirrors the site sidebar in astro.config.mjs.
// Every page in the collection must appear in exactly one section — the build
// throws otherwise (see the coverage check in GET), so this index cannot drift
// as pages are added or moved.
const SECTIONS: ReadonlyArray<{ label: string; slugs: ReadonlyArray<string> }> = [
    { label: "Overview", slugs: ["index"] },
    {
        label: "Getting started",
        slugs: [
            "getting-started/quick-start",
            "getting-started/first-task",
            "getting-started/first-service",
            "getting-started/failures",
            "getting-started/server",
            "reference/agents",
        ],
    },
    {
        label: "Guides",
        slugs: [
            "concepts/tasks-vs-services",
            "concepts/scheduling",
            "concepts/concurrency",
            "concepts/retries",
            "concepts/parameters",
            "concepts/logs",
            "getting-started/web-ui-tour",
            "getting-started/tui-tour",
            "notifications",
            "notifications/providers/slack",
            "notifications/providers/discord",
            "notifications/providers/telegram",
            "notifications/providers/ntfy",
            "notifications/providers/gotify",
            "notifications/providers/pushover",
            "notifications/providers/smtp",
            "notifications/providers/sendmail",
            "notifications/providers/webhook",
            "recipes/docker",
            "recipes/remote-trigger",
            "recipes/ai-agents",
        ],
    },
    { label: "Examples", slugs: ["recipes/backup", "recipes/healthcheck"] },
    {
        label: "SDKs",
        slugs: [
            "sdk",
            "sdk/javascript",
            "sdk/javascript/bun",
            "sdk/javascript/nextjs",
            "sdk/javascript/nuxt",
            "sdk/javascript/sveltekit",
            "sdk/javascript/astro",
            "sdk/javascript/nestjs",
            "sdk/php",
            "sdk/php/laravel",
            "sdk/php/symfony",
            "sdk/php/codeigniter",
        ],
    },
    {
        label: "Migrating from cron, supervisord, PM2, systemd, docker-compose, or Ofelia",
        slugs: [
            "coming-from",
            "coming-from/cron",
            "coming-from/supervisord",
            "coming-from/pm2",
            "coming-from/systemd",
            "coming-from/docker-compose",
            "coming-from/node-cron",
            "coming-from/ofelia",
        ],
    },
    {
        label: "Production",
        slugs: [
            "operations/best-practices",
            "getting-started/docker",
            "operations/station",
            "operations/autostart",
            "operations/reload",
            "operations/auth",
            "operations/logging",
            "operations/metrics",
            "operations/troubleshooting",
        ],
    },
    {
        label: "Configuration reference",
        slugs: [
            "configuration/overview",
            "configuration/tasks",
            "configuration/services",
            "configuration/compose",
            "configuration/defaults",
            "configuration/daemon",
            "configuration/storage",
            "configuration/notify",
            "configuration/routes",
            "configuration/substitution",
        ],
    },
    { label: "Reference", slugs: ["reference/cli"] },
];

export const GET: APIRoute = async () => {
    const docs = await getCollection("docs");
    const byId = new Map(docs.map((entry) => [entry.id, entry]));

    // Fail the build on a page this index forgot. Without this the omission is
    // silent: the page simply never reaches an agent reading /llms.txt, which
    // is how the whole cron-migration section and the CLI reference went
    // missing from it once already.
    const listed = new Set(SECTIONS.flatMap((section) => section.slugs));
    const unlisted = docs.map((entry) => entry.id).filter((id) => !listed.has(id));
    if (unlisted.length > 0) {
        throw new Error(
            `llms.txt is missing ${String(unlisted.length)} docs page(s): ${unlisted.sort().join(", ")}. ` +
                "Add them to SECTIONS in src/pages/llms.txt.ts.",
        );
    }

    const lines: string[] = ["# RunWisp", "", `> ${SUMMARY}`, ""];

    lines.push(
        "## Agent reference",
        "",
        `- [RunWisp agent reference](${SITE}/agents/reference.md): Dense, ` +
            "token-optimized full reference — complete runwisp.toml schema, CLI, and REST " +
            "surface, written for agents. Start here.",
        `- [RunWisp skill](${SITE}${SKILL_PATH}): How to install, configure and operate ` +
            "RunWisp, as an installable agent skill (`npx skills add runwisp/runwisp`).",
        "- `runwisp mcp`: MCP server over stdio, built into the binary.",
        "",
    );

    for (const section of SECTIONS) {
        lines.push(`## ${section.label}`, "");
        for (const slug of section.slugs) {
            const entry = byId.get(slug);
            if (!entry) {
                throw new Error(`llms.txt references unknown docs page: ${slug}`);
            }
            const description = entry.data.description ?? "";
            lines.push(`- [${entry.data.title}](${SITE}/${slug}.md): ${description}`);
        }
        lines.push("");
    }

    lines.push(
        "## Optional",
        "",
        `- [runwisp.toml JSON Schema](${SITE}/config.schema.json): Machine-readable schema (draft 2020-12) for the config file; also \`runwisp schema\`. Editors read it via a \`#:schema\` directive.`,
        `- [OpenAPI schema](${SITE}/openapi.json): Full REST API specification (OpenAPI 3.1, JSON).`,
        "",
    );

    // Lead with a UTF-8 BOM so browsers decode as UTF-8 even when the static
    // host serves text/plain without a charset (+ `nosniff`). See [...slug].md.ts.
    return new Response("\uFEFF" + lines.join("\n"), {
        headers: { "Content-Type": "text/plain; charset=utf-8" },
    });
};
