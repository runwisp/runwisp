// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Must stay first: the browser demo patches fetch before anything captures it.
import "#lib/demo/index.ts";
import type { HandleClientError } from "@sveltejs/kit/hooks";
import { connectionStore } from "#lib/stores/connection.svelte.ts";

const CONNECTION_ERROR = /failed to fetch|dynamically imported module|load.*chunk|networkerror/i;

export const handleError: HandleClientError = ({ kind, error }) => {
    // A failed dynamic import on navigation means the file server is down.
    // Flag the connection store so the polished offline UX + auto-retry take over.
    const text = kind === "unknown" ? String(error) : error.message;
    if (CONNECTION_ERROR.test(text)) {
        connectionStore.markDisconnected(error);
    }
};
