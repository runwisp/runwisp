// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import skill from "../../../../skills/runwisp/SKILL.md?raw";

export const SKILL_PATH = "/.well-known/agent-skills/runwisp/SKILL.md";

// Served without the BOM the other Markdown routes add: the index carries a
// digest of these exact bytes.
export const SKILL = skill;

export function skillField(name: string): string {
    const value = new RegExp(`^${name}: (.+)$`, "m").exec(SKILL)?.[1];
    if (!value) throw new Error(`skills/runwisp/SKILL.md has no ${name}`);
    return value;
}
