// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { browser } from "$app/env";
import { authApi } from "#lib/api.ts";
import { createLogger } from "@runwisp/common";
import type { AuthState } from "#lib/types/index.ts";

const logger = createLogger("AuthStore");

function createAuthStore() {
    let state = $state<AuthState>({
        required: true,
        loaded: false,
        authenticated: false,
        readOnly: false,
    });

    async function load(): Promise<void> {
        if (!browser) return;
        try {
            const data = await authApi.status();
            logger.info("Auth status loaded", data);
            // The server is the sole authority: it reports whether the HttpOnly
            // session cookie is a valid session. There is no client-held token.
            state = {
                required: data.authRequired,
                loaded: true,
                authenticated: !data.authRequired || data.authenticated,
                readOnly: data.readOnly,
            };
        } catch (error) {
            logger.error("Failed to load auth status", error);
            state = {
                required: true,
                loaded: true,
                authenticated: false,
                readOnly: false,
            };
        }
    }

    return {
        get current() {
            return state;
        },
        load,
        markAuthenticated(readOnly: boolean) {
            state = { ...state, authenticated: true, readOnly };
        },
        markUnauthenticated() {
            state = { ...state, authenticated: false, readOnly: false };
        },
    };
}

export const authStore = createAuthStore();
