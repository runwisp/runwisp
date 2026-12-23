// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import type { SSEStream } from "#lib/adapters/browser.ts";

/**
 * An SSE stream that fires nothing on its own: the test decides when it opens,
 * errors or delivers a named event, so a stream that never opens can be tested too.
 */
export class FakeEventSource implements SSEStream {
    readyState = 0;
    onopen: ((ev: Event) => unknown) | null = null;
    onerror: ((ev: Event) => unknown) | null = null;
    onmessage: ((ev: MessageEvent) => unknown) | null = null;
    closed = false;
    readonly #target = new EventTarget();

    constructor(readonly url = "") {}

    close(): void {
        this.closed = true;
        this.readyState = 2;
    }

    addEventListener(type: string, listener: (event: MessageEvent) => void): void {
        this.#target.addEventListener(type, (event: Event) => {
            if (event instanceof MessageEvent) listener(event);
        });
    }

    open(): void {
        this.readyState = 1;
        this.onopen?.(new Event("open"));
    }

    error(details: { message?: string; status?: number } = { message: "boom" }): void {
        this.onerror?.(Object.assign(new Event("error"), details));
    }

    /** Push a named event the way the server does, its payload as JSON. */
    fire(type: string, payload: unknown, lastEventId = ""): void {
        this.fireData(type, JSON.stringify(payload), lastEventId);
    }

    /** Push a named event whose data is passed on as is. */
    fireData(type: string, data: unknown, lastEventId = ""): void {
        this.#target.dispatchEvent(new MessageEvent(type, { data, lastEventId }));
    }
}
