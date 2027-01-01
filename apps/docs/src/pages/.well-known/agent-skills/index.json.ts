// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Lets agents and skill installers find the RunWisp skill from the domain
// alone (https://agentskills.io discovery).

import { createHash } from "node:crypto";
import type { APIRoute } from "astro";
import { SKILL, SKILL_PATH, skillField } from "../../../lib/skill";

export const GET: APIRoute = ({ site }) =>
    Response.json({
        $schema: "https://schemas.agentskills.io/discovery/0.2.0/schema.json",
        skills: [
            {
                name: skillField("name"),
                type: "skill-md",
                description: skillField("description"),
                url: new URL(SKILL_PATH, site).href,
                digest: `sha256:${createHash("sha256").update(SKILL).digest("hex")}`,
            },
        ],
    });
