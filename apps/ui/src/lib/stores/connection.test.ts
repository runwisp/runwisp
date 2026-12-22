// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi } from "vitest";
import type { SSEErrorInfo } from "#lib/utils/event-source.ts";

const h = vi.hoisted(() => ({ handleUnauthorized: vi.fn() }));
vi.mock("#lib/utils/auth-required.ts", () => ({
    handleUnauthorized: h.handleUnauthorized,
    authFetch: fetch,
}));

import { connectionStore, trackStreamHealth } from "./connection.svelte";
import { AuthRequiredError } from "#lib/api.ts";

// ─── reportFetchError (exercises isConnectionError + formatError) ─────────────

describe("connectionStore.fetchErrorMessage", () => {
    it("returns null for AuthRequiredError so the login flow owns it", () => {
        expect(connectionStore.fetchErrorMessage(new AuthRequiredError())).toBeNull();
    });

    it("says 'Connection lost' for a network failure", () => {
        expect(connectionStore.fetchErrorMessage(new TypeError("Failed to fetch"))).toBe(
            "Connection lost",
        );
        connectionStore.markConnected();
    });

    it("surfaces the server's message, else the fallback", () => {
        expect(connectionStore.fetchErrorMessage(new Error("boom"), "x")).toBe("boom");
        expect(connectionStore.fetchErrorMessage({}, "Failed to load tasks")).toBe(
            "Failed to load tasks",
        );
    });
});

describe("connectionStore.reportFetchError", () => {
    it("returns false and makes no state change for AuthRequiredError", () => {
        const before = connectionStore.status;
        const result = connectionStore.reportFetchError(new AuthRequiredError());
        expect(result).toBe(false);
        expect(connectionStore.status).toBe(before);
    });

    it("returns false for null (formatError returns null → isConnectionError false)", () => {
        expect(connectionStore.reportFetchError(null)).toBe(false);
    });

    it("returns false for a plain string that does not match the network-error regex", () => {
        expect(connectionStore.reportFetchError("HTTP 404 Not Found")).toBe(false);
    });

    it("returns false for a non-network Error", () => {
        expect(connectionStore.reportFetchError(new Error("Not Found"))).toBe(false);
    });

    it("returns false for a plain object whose JSON does not match the network regex", () => {
        expect(connectionStore.reportFetchError({ code: 503, reason: "overloaded" })).toBe(false);
    });

    it("returns true for a network TypeError and sets lastError", () => {
        // markDisconnected is called internally, which starts timers; markConnected
        // immediately after cancels them so the process can exit cleanly.
        const result = connectionStore.reportFetchError(new TypeError("Failed to fetch"));
        expect(result).toBe(true);
        connectionStore.markConnected(); // cancel retry / tick timers
    });
});

// ─── formatError branches via markDisconnected ────────────────────────────────

describe("connectionStore.markDisconnected formatError paths", () => {
    it("sets lastError to err.message when given an Error instance", () => {
        connectionStore.markDisconnected(new Error("disk full"));
        expect(connectionStore.lastError).toBe("disk full");
        connectionStore.markConnected();
    });

    it("sets lastError to the string itself when given a plain string", () => {
        connectionStore.markDisconnected("timed out");
        expect(connectionStore.lastError).toBe("timed out");
        connectionStore.markConnected();
    });

    it("sets lastError to null when given null", () => {
        connectionStore.markDisconnected(null);
        expect(connectionStore.lastError).toBeNull();
        connectionStore.markConnected();
    });

    it("sets lastError to null when given undefined", () => {
        connectionStore.markDisconnected(undefined);
        expect(connectionStore.lastError).toBeNull();
        connectionStore.markConnected();
    });
});

// ─── markConnected state transitions ─────────────────────────────────────────

describe("connectionStore.markConnected", () => {
    it("sets status to connected after a disconnect", () => {
        connectionStore.markDisconnected(new Error("err"));
        connectionStore.markConnected();
        expect(connectionStore.status).toBe("connected");
    });

    it("resets lastError to null after a disconnect with error", () => {
        connectionStore.markDisconnected(new Error("previous error"));
        connectionStore.markConnected();
        expect(connectionStore.lastError).toBeNull();
    });

    it("resets retryAttempts to 0", () => {
        connectionStore.markDisconnected(new Error("err"));
        connectionStore.markConnected();
        expect(connectionStore.retryAttempts).toBe(0);
    });
});

// ─── reportSourceUp / reportSourceDown multi-source semantics ────────────────

describe("connectionStore.reportSourceUp / reportSourceDown", () => {
    it("stays connected when one source goes down but another is still up", () => {
        connectionStore.reportSourceUp("a");
        connectionStore.reportSourceUp("b");
        connectionStore.reportSourceDown("a");
        expect(connectionStore.status).toBe("connected");
        connectionStore.reportSourceDown("b");
        connectionStore.markConnected();
    });

    it("transitions to disconnected only when all sources are down", () => {
        connectionStore.reportSourceUp("a");
        connectionStore.reportSourceUp("b");
        connectionStore.reportSourceDown("a");
        connectionStore.reportSourceDown("b", "boom");
        expect(connectionStore.status).toBe("disconnected");
        connectionStore.markConnected();
    });

    it("recovers to connected when any source comes back up", () => {
        connectionStore.reportSourceUp("a");
        connectionStore.reportSourceDown("a");
        expect(connectionStore.status).toBe("disconnected");
        connectionStore.reportSourceUp("b");
        expect(connectionStore.status).toBe("connected");
        connectionStore.reportSourceDown("b");
        connectionStore.markConnected();
    });
});

// ─── reportSourceStalled (browser connection-cap awareness) ──────────────────

describe("connectionStore.reportSourceStalled", () => {
    // The store is a singleton; drain every source touched (reportSourceDown
    // clears both up + stalled membership) then markConnected to cancel timers,
    // so each case starts from a clean slate.
    function drain(...ids: string[]) {
        for (const id of ids) connectionStore.reportSourceDown(id);
        connectionStore.markConnected();
    }

    it("enters 'stalled', distinct from 'disconnected', when a source stalls", () => {
        connectionStore.reportSourceStalled("a");
        expect(connectionStore.status).toBe("stalled");
        // A stall is not a network outage: no error text, no retry scheduled.
        expect(connectionStore.lastError).toBeNull();
        expect(connectionStore.nextRetryAt).toBeNull();
        drain("a");
    });

    it("stays connected while another source is still up", () => {
        connectionStore.reportSourceUp("a");
        connectionStore.reportSourceUp("b");
        connectionStore.reportSourceStalled("a");
        expect(connectionStore.status).toBe("connected");
        drain("a", "b");
    });

    it("recovers to connected when the stalled source opens", () => {
        connectionStore.reportSourceStalled("a");
        expect(connectionStore.status).toBe("stalled");
        connectionStore.reportSourceUp("a");
        expect(connectionStore.status).toBe("connected");
        drain("a");
    });

    it("a hard down on a stalled source still drops to disconnected", () => {
        connectionStore.reportSourceStalled("a");
        connectionStore.reportSourceDown("a", "boom");
        expect(connectionStore.status).toBe("disconnected");
        drain("a");
    });

    // Regression: when the last live source goes down but a sibling is
    // still stalled (waiting for a connection slot), the store must reflect
    // "stalled", not strand the UI on its prior "connected" status. Before the
    // fix reportSourceDown only handled the all-empty case, so this transition
    // was silently dropped.
    it("shows 'stalled' when the last live source goes down while another is stalled", () => {
        connectionStore.reportSourceUp("a");
        connectionStore.reportSourceStalled("b");
        // "a" is still up, so the stall of "b" doesn't change the connected status.
        expect(connectionStore.status).toBe("connected");
        connectionStore.reportSourceDown("a");
        expect(connectionStore.status).toBe("stalled");
        drain("a", "b");
    });
});

describe("trackStreamHealth", () => {
    it("treats a 401 as an expired session, not a lost connection", () => {
        let onError: ((info: SSEErrorInfo) => void) | undefined;
        const off = trackStreamHealth(
            {
                subscribe: () => () => undefined,
                onOpen: () => () => undefined,
                onError: (fn) => {
                    onError = fn;
                    return () => undefined;
                },
                onStall: () => () => undefined,
            },
            "health-test",
        );
        connectionStore.markConnected();

        onError?.({ status: 401, message: "unauthorized" });
        expect(h.handleUnauthorized).toHaveBeenCalledOnce();
        expect(connectionStore.status).toBe("connected");

        onError?.({ status: 502, message: "bad gateway" });
        expect(h.handleUnauthorized).toHaveBeenCalledOnce();
        expect(connectionStore.status).toBe("disconnected");

        off();
        connectionStore.markConnected();
    });
});

describe("resync", () => {
    // A stream whose "resync" subscription the test can fire. Tracked twice
    // below, as run-updates and notifications both do.
    function resyncStream() {
        const handlers = new Set<(data: string) => void>();
        const stream = {
            subscribe: (type: string, fn: (data: string) => void) => {
                if (type === "resync") handlers.add(fn);
                return () => {
                    handlers.delete(fn);
                };
            },
            onOpen: () => () => undefined,
            onError: () => () => undefined,
            onStall: () => () => undefined,
        };
        return {
            stream,
            fire: () => {
                for (const fn of handlers) fn("{}");
            },
        };
    }

    it("requestResync fires reconnect listeners even though the connection never dropped", async () => {
        connectionStore.markConnected();
        const listener = vi.fn();
        const off = connectionStore.onReconnect(listener);

        connectionStore.requestResync();
        await Promise.resolve();

        expect(listener).toHaveBeenCalledOnce();
        expect(connectionStore.status).toBe("connected");
        off();
    });

    it("a resync event from the stream refreshes state once, however many stores track it", async () => {
        connectionStore.markConnected();
        const listener = vi.fn();
        const off = connectionStore.onReconnect(listener);
        const { stream, fire } = resyncStream();
        const offA = trackStreamHealth(stream, "resync-a");
        const offB = trackStreamHealth(stream, "resync-b");

        fire();
        await Promise.resolve();

        expect(listener).toHaveBeenCalledOnce();
        offA();
        offB();
        off();
    });

    it("a throwing reconnect listener does not stop the others", async () => {
        const bad = connectionStore.onReconnect(() => {
            throw new Error("boom");
        });
        const good = vi.fn();
        const off = connectionStore.onReconnect(good);

        connectionStore.requestResync();
        await Promise.resolve();

        expect(good).toHaveBeenCalledOnce();
        bad();
        off();
    });
});

describe("connectionStore.releaseSource", () => {
    it("does not report a disconnect or schedule a ping when the last source is released", () => {
        connectionStore.markConnected();
        connectionStore.reportSourceUp("release-test");
        connectionStore.releaseSource("release-test");
        expect(connectionStore.status).toBe("connected");
        expect(connectionStore.nextRetryAt).toBeNull();
    });
});
