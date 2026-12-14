// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { call, daemonPaths, field, healthy, stopDaemon } from "../src/daemon.ts";
import { binary, freePort, trigger } from "./helpers.ts";

const APP = fileURLToPath(new URL("./fixtures/app.ts", import.meta.url));

describe("copies of the app, crashes and stops", () => {
    let data: string;
    let socket: string;
    let port: number;
    const copies: ChildProcess[] = [];

    /** Starts a copy of the app (in runtime: node, else bun) and resolves once it is ready. */
    function startCopy(
        env: NodeJS.ProcessEnv = {},
        runtime = process.execPath,
    ): Promise<ChildProcess> {
        const child = spawn(runtime, [APP, data, String(port), binary], {
            stdio: ["pipe", "pipe", "pipe"],
            env: { ...process.env, ...env },
        });
        copies.push(child);
        // Some tests crash a copy on purpose: show its stderr only when it never got ready.
        const stderr: string[] = [];
        child.stderr.on("data", (chunk: Buffer) => stderr.push(chunk.toString()));
        return new Promise((resolve, reject) => {
            createInterface({ input: child.stdout }).on("line", (line) => {
                if (line === "ready") resolve(child);
            });
            child.once("exit", (code) => {
                reject(
                    new Error(
                        `copy exited with ${String(code)} before it was ready\n${stderr.join("")}`,
                    ),
                );
            });
        });
    }

    function exited(child: ChildProcess): Promise<void> {
        return new Promise((resolve) => {
            if (child.exitCode !== null || child.signalCode !== null) resolve();
            else
                child.once("exit", () => {
                    resolve();
                });
        });
    }

    async function closeCopy(child: ChildProcess): Promise<void> {
        child.stdin?.write("close\n");
        await exited(child);
    }

    beforeEach(async () => {
        data = mkdtempSync(join(tmpdir(), "rwn-e2e-"));
        socket = daemonPaths(data).socket;
        port = await freePort();
    });

    afterEach(async () => {
        for (const child of copies.splice(0)) child.kill("SIGKILL");
        await stopDaemon(socket);
        rmSync(data, { recursive: true, force: true });
    });

    it("runs each job once, in one copy, and hands over when that copy dies", async () => {
        const first = await startCopy();
        const second = await startCopy();
        expect((await trigger(socket, "who")).log).toContain(`pid ${String(first.pid)}`);

        first.kill("SIGKILL");
        await exited(first);
        // The daemon may still see the dead copy for a moment (a run sent to it ends -1).
        await expect
            .poll(async () => (await trigger(socket, "who")).log, { timeout: 10_000 })
            .toContain(`pid ${String(second.pid)}`);
    });

    it("keeps RunWisp running while any copy is left, and stops it with the last", async () => {
        const first = await startCopy();
        const second = await startCopy();
        await closeCopy(first);
        expect(await healthy(socket)).toBe(true);
        expect((await trigger(socket, "who")).log).toContain(`pid ${String(second.pid)}`);

        await closeCopy(second);
        await expect.poll(() => healthy(socket), { timeout: 5_000 }).toBe(false);
    });

    // A deploy closes copies on purpose: their services stop, they don't fail.
    it("records a closed copy's service as stopped and runs it in the next copy", async () => {
        const beat = async (): Promise<unknown[]> => {
            const runs = await call(socket, "GET", "/api/runs?taskName=beat&limit=10");
            const items: unknown = field(runs.body, "items");
            if (!Array.isArray(items)) return [];
            const list: unknown[] = items;
            return list;
        };
        const first = await startCopy();
        await startCopy();
        await expect.poll(async () => (await beat()).length, { timeout: 5_000 }).toBe(1);

        await closeCopy(first);
        await expect.poll(async () => (await beat()).length, { timeout: 5_000 }).toBe(2);
        const [running, closed] = await beat();
        expect(field(closed, "endReason")).toBe("stopped");
        expect(field(running, "status")).toBe("running");
    });

    it("lets a script exit once it destroyed its last task, as node-cron does", async () => {
        const script = fileURLToPath(new URL("./fixtures/destroyed.ts", import.meta.url));
        const child = spawn(process.execPath, [script, data, String(port), binary], {
            stdio: "inherit",
        });
        copies.push(child);
        await exited(child);
        expect(child.exitCode).toBe(0);
    }, 20_000);

    it("keeps RunWisp for a restarting app, and stops it once the app is gone for good", async () => {
        const only = await startCopy();
        only.kill("SIGKILL");
        await exited(only);
        // Still up for a restarting app, which finds it.
        expect(await healthy(socket)).toBe(true);
        const again = await startCopy();
        expect((await trigger(socket, "who")).log).toContain(`pid ${String(again.pid)}`);

        again.kill("SIGKILL");
        await exited(again);
        await expect.poll(() => healthy(socket), { timeout: 20_000, interval: 500 }).toBe(false);
    }, 40_000);

    it("keeps RunWisp when a watcher kills the app's process tree", async () => {
        const only = await startCopy();
        // What nest start --watch does on each change: kill every descendant by ppid.
        const ps = execFileSync("ps", ["-A", "-o", "pid=,ppid="], { encoding: "utf8" });
        for (const line of ps.trim().split("\n")) {
            const [pid, ppid] = line.trim().split(/\s+/).map(Number);
            if (ppid === only.pid && pid !== undefined) process.kill(pid, "SIGKILL");
        }
        only.kill("SIGKILL");
        await exited(only);

        expect(await healthy(socket)).toBe(true);
        const again = await startCopy();
        expect((await trigger(socket, "who")).log).toContain(`pid ${String(again.pid)}`);
    });

    // A redeploy with a rotated secret: the daemon outlived the old copy, and
    // shell tasks must not keep running with the old env.
    it("restarts a RunWisp started with another env once the new copy is alone", async () => {
        const old = await startCopy({ FOO: "old" });
        expect((await trigger(socket, "shell-env")).log).toContain("foo=old");
        old.kill("SIGKILL");
        await exited(old);

        await startCopy({ FOO: "new" });
        expect((await trigger(socket, "shell-env")).log).toContain("foo=new");
    });

    it("keeps a RunWisp with another env while a copy started with it is connected", async () => {
        await startCopy({ FOO: "old" });
        await startCopy({ FOO: "new" });
        expect((await trigger(socket, "shell-env")).log).toContain("foo=old");
    });

    it("refuses a different app on the same data directory", async () => {
        await startCopy();
        await expect(startCopy({ RUNWISP_TEST_APP: "another-app" })).rejects.toThrow(
            'another app ("@runwisp/js"',
        );
    });

    it("skips a run while the previous one ignores its stop signal", async () => {
        await startCopy();
        const stopped = await trigger(socket, "stubborn");
        expect(stopped.log).toContain("did not stop within graceful_stop");

        const skipped = await trigger(socket, "stubborn");
        expect(skipped.endReason).toBe("skipped");
        expect(skipped.exitCode).toBe(-1);
        expect(skipped.log).toContain("skipped: the previous run is still running");
    });

    it("kills a task file's process, and what it started, once graceful_stop runs out", async () => {
        await startCopy();
        const run = await trigger(socket, "stubborn-file");
        expect(run.endReason).toBe("timeout");
        expect(run.log).toContain("ignoring SIGTERM");
        expect(run.log).toContain("did not stop within graceful_stop");
        const sleeper = Number(/sleeper (\d+)/.exec(String(run.log))?.[1]);
        expect(sleeper).toBeGreaterThan(0);
        await expect
            .poll(
                () => {
                    try {
                        process.kill(sleeper, 0);
                        return "running";
                    } catch {
                        return "gone";
                    }
                },
                { timeout: 5000 },
            )
            .toBe("gone");
    });

    it("writes an app crash into the run that was in progress", async () => {
        await startCopy();
        const run = await trigger(socket, "crash");
        expect(run.exitCode).not.toBe(0);
        expect(run.log).toContain("the app crashed while this run was in progress:");
        expect(run.log).toContain("Error: kaboom");
    });

    it("keeps what a task printed right before it called process.exit()", async () => {
        await startCopy();
        const run = await trigger(socket, "exits");
        expect(run.exitCode).not.toBe(0);
        expect(run.log).toContain("last words");
    });

    it.each([
        ["Node", process.execPath],
        ["Bun", "bun"],
    ])("writes a crash from an unhandled rejection into the run on %s", async (_, runtime) => {
        await startCopy({}, runtime);
        const run = await trigger(socket, "rejects");
        expect(run.exitCode).not.toBe(0);
        expect(run.log).toContain("the app crashed while this run was in progress:");
        expect(run.log).toContain("rejected kaboom");
    });
});
