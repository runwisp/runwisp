// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

/**
 * Loads now, and again after as many ms as `land` (on a result) or `fail` (on
 * an error) returns; undefined ends it. Neither is called once the returned
 * function has stopped it, so an answer that comes too late is dropped.
 */
export function poll<T>(
    load: () => Promise<T>,
    land: (result: T) => number | undefined,
    fail: () => number | undefined,
): () => void {
    let timer: ReturnType<typeof setTimeout> | undefined;
    let stopped = false;
    const next = async () => {
        let wait: number | undefined;
        try {
            const result = await load();
            if (stopped) return;
            wait = land(result);
        } catch {
            if (stopped) return;
            wait = fail();
        }
        if (wait !== undefined) timer = setTimeout(() => void next(), wait);
    };
    void next();
    return () => {
        stopped = true;
        clearTimeout(timer);
    };
}
