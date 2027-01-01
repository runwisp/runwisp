// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { APIRoute } from "astro";
import { SKILL } from "../../../../lib/skill";

export const GET: APIRoute = () =>
    new Response(SKILL, { headers: { "Content-Type": "text/markdown; charset=utf-8" } });
