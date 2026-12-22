// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { poll } from "./poll.js";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

it("loads again after the wait it is told, also after a failure, until told none", async () => {
    const load = vi
        .fn<() => Promise<number>>()
        .mockResolvedValueOnce(1)
        .mockRejectedValueOnce(new Error("offline"))
        .mockResolvedValueOnce(2);
    const landed: number[] = [];
    const fail = vi.fn(() => 50);
    poll(
        load,
        (n) => {
            landed.push(n);
            return n === 1 ? 10 : undefined;
        },
        fail,
    );
    await vi.advanceTimersByTimeAsync(10);
    expect(fail).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(49);
    expect(load).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1000);
    expect(load).toHaveBeenCalledTimes(3);
    expect(landed).toEqual([1, 2]);
});

it("drops an answer that comes after it was stopped", async () => {
    const land = vi.fn(() => 10);
    const load = vi.fn(() => Promise.resolve(1));
    const stop = poll(load, land, () => 10);
    stop();
    await vi.advanceTimersByTimeAsync(100);
    expect(land).not.toHaveBeenCalled();
    expect(load).toHaveBeenCalledOnce();
});
