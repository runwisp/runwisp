// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// The browser demo's stand-in for the daemon: answers the Web UI's /api calls
// from a snapshot of a real demo-seeded daemon, and fakes the live parts
// (triggered runs replay an earlier run's log, cron tasks fire on time, system
// samples tick). State lives in this tab only and resets on reload.

import {
    generateUlid,
    type AppEventData,
    type AppEventName,
    type Run,
    type Task,
} from "@runwisp/common";
import { isRecord } from "#lib/utils/parse.ts";
import { listRuns, runActivity, runSummary, selectRuns } from "./runs-query";
import type { LogLine, MetricsSample, Notification, Snapshot } from "./snapshot";

type Send = (event: string, data: unknown, id?: number) => void;
type Handler = (params: string[], req: Request, url: URL) => Response | Promise<Response>;

const SAMPLE_INTERVAL_MS = 5_000;
const METRICS_HISTORY = 360;
const MOCK_CORES = 4;
const MOCK_MEMORY_TOTAL = 8 * 2 ** 30;
const MIB = 2 ** 20;
// A replayed run plays its whole log within this window, however long the
// original took, so visitors see it finish.
const MAX_REPLAY_MS = 15_000;
// A service prints its replayed log at a calm, steady pace instead.
const SERVICE_LINE_MS = 2_500;

const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
        status,
        headers: { "content-type": "application/json" },
    });
const noContent = () => new Response(null, { status: 204 });
const problem = (status: number, detail: string) =>
    new Response(JSON.stringify({ status, detail }), {
        status,
        headers: { "content-type": "application/problem+json" },
    });

/** An SSE response whose producer runs until the client goes away. */
function sse(req: Request, produce: (send: Send) => () => void): Response {
    const encoder = new TextEncoder();
    let stop = () => {};
    const body = new ReadableStream<Uint8Array>({
        start(controller) {
            const send: Send = (event, data, id) => {
                const idLine = id === undefined ? "" : `id: ${String(id)}\n`;
                try {
                    controller.enqueue(
                        encoder.encode(
                            `event: ${event}\n${idLine}data: ${JSON.stringify(data)}\n\n`,
                        ),
                    );
                } catch {
                    stop();
                }
            };
            stop = produce(send);
            req.signal.addEventListener("abort", () => {
                stop();
            });
        },
        cancel() {
            stop();
        },
    });
    return new Response(body, { headers: { "content-type": "text/event-stream" } });
}

function formatUptime(ms: number): string {
    const minutes = Math.floor(ms / 60_000) % 60;
    const hours = Math.floor(ms / 3_600_000) % 24;
    const days = Math.floor(ms / 86_400_000);
    if (days > 0) return `${String(days)}d ${String(hours)}h ${String(minutes)}m`;
    if (hours > 0) return `${String(hours)}h ${String(minutes)}m`;
    return `${String(minutes)}m`;
}

const intParam = (url: URL, key: string, fallback: number) => {
    const n = Number(url.searchParams.get(key) ?? fallback);
    return Number.isFinite(n) ? n : fallback;
};

const jitter = (base: number, spread: number) => base + (Math.random() - 0.5) * spread;

const smoothstep = (lo: number, hi: number, x: number) => {
    const f = Math.min(1, Math.max(0, (x - lo) / (hi - lo)));
    return f * f * (3 - 2 * f);
};

/** A fixed pseudo-random number in 0..1 for seed and i. */
const hash01 = (seed: number, i: number) => {
    let z = Math.imul(i ^ Math.imul(seed, 0x27d4eb2d), 0x9e3779b1);
    z = Math.imul(z ^ (z >>> 15), 0x85ebca6b);
    return ((z ^ (z >>> 13)) >>> 0) / 2 ** 32;
};

/** Smooth noise in -1..1 for seed at a time, turning about once a period. */
const wobble = (seed: number, at: number, period: number) => {
    const x = at / period;
    const i = Math.floor(x);
    const a = hash01(seed, i);
    return 2 * (a + (hash01(seed, i + 1) - a) * smoothstep(0, 1, x - i)) - 1;
};

/** How busy users keep the demo, 0.3 to 1: quiet at night, busy in office hours, calmer at weekends. */
const traffic = (at: number) => {
    const d = new Date(at);
    const h = d.getHours() + d.getMinutes() / 60;
    const day = smoothstep(6.5, 9.5, h) * (1 - smoothstep(17, 23, h));
    return 0.3 + 0.7 * day * (d.getDay() % 6 === 0 ? 0.45 : 1);
};

/** The detail of the 404 for an /api route the mock doesn't implement. */
export const NOT_IN_DEMO = "Not available in the browser demo";

export class MockDaemon {
    readonly #snapshot: Snapshot;
    readonly #runs: Run[];
    readonly #deleted = new Set<string>();
    readonly #logs: Map<string, LogLine[]>;
    readonly #logSubs = new Map<string, Set<Send>>();
    readonly #appSubs = new Set<Send>();
    readonly #metrics: MetricsSample[] = [];
    // Next fire time and period of each cron task, inferred from the snapshot.
    readonly #schedule = new Map<string, { next: number; every: number }>();
    readonly #startedAt = Date.now();
    readonly #routes: [string, RegExp, Handler][];
    #eventId = 0;

    constructor(snapshot: Snapshot) {
        this.#snapshot = snapshot;
        this.#runs = [...snapshot.runs].sort((a, b) => (a.id < b.id ? 1 : -1));
        this.#logs = new Map(Object.entries(snapshot.logs));
        for (const task of snapshot.tasks) this.#planSchedule(task);
        for (let i = METRICS_HISTORY; i > 0; i--) {
            this.#metrics.push(this.#sample(Date.now() - i * SAMPLE_INTERVAL_MS));
        }
        this.#routes = this.#buildRoutes();
        // Services were captured seconds after boot: keep them printing.
        for (const run of this.#runs.filter((r) => r.status === "running")) {
            const task = snapshot.tasks.find((t) => t.name === run.taskName);
            if (task) this.#replay(run, task, this.#pickTemplate(task.name));
        }
        setInterval(() => {
            this.#tick();
        }, SAMPLE_INTERVAL_MS);
    }

    handle(req: Request, url: URL): Response | Promise<Response> {
        for (const [method, pattern, handler] of this.#routes) {
            const match = pattern.exec(url.pathname);
            if (req.method !== method || !match) continue;
            return handler(match.slice(1).map(decodeURIComponent), req, url);
        }
        // The demo e2e fails on console warnings, so a UI call to a route the
        // mock lacks shows up there instead of as a silently broken page.
        console.warn(`[demo] no mock for ${req.method} ${url.pathname}`);
        return problem(404, NOT_IN_DEMO);
    }

    #buildRoutes(): [string, RegExp, Handler][] {
        const id = "([^/]+)";
        return [
            [
                "GET",
                /^\/api\/auth\/status$/,
                () => json({ authRequired: true, authenticated: true, readOnly: false }),
            ],
            ["GET", /^\/api\/daemon$/, () => json(this.#daemonInfo())],
            [
                "POST",
                /^\/api\/daemon\/reload$/,
                () => json({ added: [], changed: [], removed: [] }),
            ],
            ["GET", /^\/api\/system$/, () => json(this.#systemStats())],
            ["GET", /^\/api\/system\/metrics$/, () => json({ items: this.#metrics })],
            ["GET", /^\/api\/events\/stream$/, (_, req) => this.#appStream(req)],
            ["GET", /^\/api\/tasks$/, () => json({ items: this.#snapshot.tasks })],
            ["GET", re`/api/tasks/${id}`, ([name]) => this.#withTask(name, json)],
            ["POST", re`/api/tasks/${id}/run`, ([n], req) => this.#triggerRun(n, req)],
            ["POST", re`/api/tasks/${id}/start`, ([n]) => this.#serviceAction(n, "start")],
            ["POST", re`/api/tasks/${id}/stop`, ([n]) => this.#serviceAction(n, "stop")],
            ["POST", re`/api/tasks/${id}/restart`, ([n]) => this.#serviceAction(n, "restart")],
            ["POST", re`/api/tasks/${id}/pause`, ([n]) => this.#setPaused(n, true)],
            ["POST", re`/api/tasks/${id}/resume`, ([n]) => this.#setPaused(n, false)],
            ["GET", re`/api/tasks/${id}/log/search`, ([n], _, url) => this.#searchLogs(n, url)],
            [
                "GET",
                /^\/api\/runs$/,
                (_, __, url) => json(listRuns(this.#live(), url.searchParams)),
            ],
            ["GET", /^\/api\/runs\/summary$/, () => json(runSummary(this.#live()))],
            ["GET", /^\/api\/runs\/activity$/, (_, __, url) => this.#activity(url)],
            [
                "POST",
                /^\/api\/runs\/bulk\/(delete|stop|restore|rerun)$/,
                ([action], req) => this.#bulk(action, req),
            ],
            ["GET", re`/api/runs/${id}`, ([runId]) => this.#withRun(runId, json)],
            [
                "DELETE",
                re`/api/runs/${id}`,
                ([runId]) => this.#deleteRuns(runId ? [runId] : [], noContent),
            ],
            ["POST", re`/api/runs/${id}/stop`, ([runId]) => this.#stopRun(runId)],
            ["GET", re`/api/runs/${id}/chat`, ([runId]) => this.#chat(runId)],
            ["GET", re`/api/runs/${id}/usage`, ([runId], _, url) => this.#usage(runId, url)],
            ["GET", /^\/api\/system\/usage$/, (_, __, url) => this.#usageHistory(url)],
            ["GET", re`/api/runs/${id}/log`, ([runId], _, url) => this.#logPage(runId, url)],
            ["GET", re`/api/runs/${id}/log/raw`, ([runId]) => this.#rawLog(runId)],
            [
                "GET",
                re`/api/runs/${id}/log/stream`,
                ([r], req, url) => this.#logStream(r, req, url),
            ],
            [
                "GET",
                re`/api/runs/${id}/log/line/${"(\\d+)"}/history`,
                ([runId, n]) =>
                    json({ frames: this.#snapshot.frames[`${String(runId)}/${String(n)}`] ?? [] }),
            ],
            ["GET", /^\/api\/notifications$/, (_, __, url) => this.#notifications(url)],
            ["GET", /^\/api\/notifications\/unread-count$/, () => json({ count: this.#unread() })],
            ["POST", /^\/api\/notifications\/read$/, () => this.#markRead(undefined, true)],
            ["POST", re`/api/notifications/${id}/read`, ([nid]) => this.#markRead(nid, true)],
            ["POST", re`/api/notifications/${id}/unread`, ([nid]) => this.#markRead(nid, false)],
        ];
    }

    // --- live feed -------------------------------------------------------

    #emit<N extends AppEventName>(event: N, data: AppEventData<N>): void {
        this.#eventId++;
        for (const send of this.#appSubs) send(event, data, this.#eventId);
    }

    #appStream(req: Request): Response {
        return sse(req, (send) => {
            send("ping", {});
            this.#appSubs.add(send);
            return () => this.#appSubs.delete(send);
        });
    }

    #tick(): void {
        const now = Date.now();
        const sample = this.#sample(now);
        this.#metrics.push(sample);
        this.#metrics.splice(0, this.#metrics.length - METRICS_HISTORY);
        const running = this.#runs.filter((r) => r.status === "running");
        const usage = () => ({
            cpuPercent: jitter(6 / MOCK_CORES, 8 / MOCK_CORES),
            memoryBytes: Math.round(jitter(90e6, 60e6)),
        });
        this.#emit("system", {
            sample,
            uptime: this.#systemStats().uptime,
            tasks: Object.fromEntries(running.map((r) => [r.taskName, usage()])),
            runs: Object.fromEntries(running.map((r) => [r.id, usage()])),
            outputLines: Object.fromEntries(
                running.map((r) => [r.id, this.#logs.get(r.id)?.length ?? 0]),
            ),
        });
        for (const task of this.#snapshot.tasks) this.#fireIfDue(task, now);
    }

    // The same machine the Resources page charts, with a little noise on CPU.
    #sample(at: number): MetricsSample {
        const machine = this.#machineAt(at);
        return {
            timestamp: Math.floor(at / 1000),
            cpuUsage: Math.max(0.5, machine.cpu + jitter(0, 4)),
            memUsage: (100 * machine.memory) / MOCK_MEMORY_TOTAL,
            memUsed: machine.memory,
            memTotal: MOCK_MEMORY_TOTAL,
        };
    }

    #daemonInfo() {
        return { ...this.#snapshot.daemon, tasks: this.#snapshot.tasks };
    }

    #systemStats() {
        const last = this.#metrics.at(-1);
        return {
            ...this.#snapshot.system,
            ...(last ? { cpuUsage: last.cpuUsage, memUsage: last.memUsage } : {}),
            uptime: formatUptime(Date.now() - this.#startedAt),
        };
    }

    // --- tasks -----------------------------------------------------------

    #withTask(name: string | undefined, then: (task: Task) => Response): Response {
        const task = this.#snapshot.tasks.find((t) => t.name === name);
        return task ? then(task) : problem(404, `task ${String(name)} not found`);
    }

    #planSchedule(task: Task): void {
        if (!task.cron || !task.nextRunAt) return;
        const next = Date.parse(task.nextRunAt);
        const last = task.lastRun ? Date.parse(task.lastRun.createdAt) : next - 3_600_000;
        this.#schedule.set(task.name, { next, every: Math.max(60_000, next - last) });
    }

    #fireIfDue(task: Task, now: number): void {
        const plan = this.#schedule.get(task.name);
        if (!plan || task.pausedAt || plan.next > now) return;
        while (plan.next <= now) plan.next += plan.every;
        task.nextRunAt = new Date(plan.next).toISOString();
        this.#startRun(task, "cron");
    }

    async #triggerRun(name: string | undefined, req: Request): Promise<Response> {
        const body: unknown = await req.json().catch(() => ({}));
        const params = isRecord(body) && isRecord(body.params) ? body.params : undefined;
        return this.#withTask(name, (task) => {
            const run = this.#startRun(task, "ui");
            if (params) {
                run.params = Object.fromEntries(
                    Object.entries(params).map(([k, v]) => [k, String(v)]),
                );
            }
            return json(run, 201);
        });
    }

    #serviceAction(name: string | undefined, action: "start" | "stop" | "restart"): Response {
        return this.#withTask(name, (task) => {
            if (action !== "start") {
                for (const run of this.#runningRuns(task.name)) this.#finish(run, "stopped", -1);
            }
            if (action !== "stop" && this.#runningRuns(task.name).length === 0) {
                const instances = Math.max(1, task.instances ?? 1);
                for (let i = 0; i < instances; i++) this.#startRun(task, "service", i);
            }
            this.#syncService(task);
            this.#emit("tasks.changed", {});
            return noContent();
        });
    }

    #syncService(task: Task): void {
        if (!task.service) return;
        const running = this.#runningRuns(task.name);
        const state = running.length > 0 ? "running" : "stopped";
        if (state === "stopped") task.serviceStopped = true;
        else delete task.serviceStopped;
        task.service = {
            ...task.service,
            state,
            runningInstances: running.length,
            instances: running.map((r) => ({
                index: r.instanceIndex,
                state,
                ...(r.startedAt ? { startedAt: r.startedAt } : {}),
                restartCount: 0,
                startFails: 0,
            })),
        };
    }

    #setPaused(name: string | undefined, paused: boolean): Response {
        return this.#withTask(name, (task) => {
            const plan = this.#schedule.get(task.name);
            if (paused) {
                task.pausedAt = new Date().toISOString();
                delete task.nextRunAt;
            } else {
                delete task.pausedAt;
                if (plan) {
                    while (plan.next <= Date.now()) plan.next += plan.every;
                    task.nextRunAt = new Date(plan.next).toISOString();
                }
            }
            this.#emit("tasks.changed", {});
            return noContent();
        });
    }

    // --- runs ------------------------------------------------------------

    #live(): Run[] {
        return this.#runs.filter((r) => !this.#deleted.has(r.id));
    }

    #runningRuns(taskName: string): Run[] {
        return this.#live().filter((r) => r.taskName === taskName && r.status === "running");
    }

    #withRun(runId: string | undefined, then: (run: Run) => Response): Response {
        const run = this.#live().find((r) => r.id === runId);
        return run ? then(run) : problem(404, `run ${String(runId)} not found`);
    }

    // A recent finished run of the task, whose log and outcome a new run replays.
    #pickTemplate(taskName: string): Run | undefined {
        const recent = this.#runs
            .filter(
                (r) =>
                    r.taskName === taskName &&
                    r.endReason !== undefined &&
                    r.endReason !== "skipped" &&
                    !r.message,
            )
            .slice(0, 10);
        return recent[Math.floor(Math.random() * recent.length)];
    }

    #startRun(task: Task, triggeredBy: Run["triggeredBy"], instanceIndex = 0): Run {
        const template = this.#pickTemplate(task.name);
        const now = new Date().toISOString();
        const run: Run = {
            id: generateUlid(),
            taskName: task.name,
            status: "running",
            isFailure: false,
            triggeredBy,
            createdAt: now,
            startedAt: now,
            retryAttempt: 0,
            instanceIndex,
        };
        this.#runs.unshift(run);
        this.#logs.set(run.id, []);
        task.lastRun = run;
        this.#emit("run.created", { run: { ...run, status: "pending" } });
        this.#emit("run.started", { run });
        this.#replay(run, task, template);
        return run;
    }

    #replay(run: Run, task: Task, template: Run | undefined): void {
        const lines = template ? (this.#logs.get(template.id) ?? []) : [];
        const took =
            template?.startedAt && template.endedAt
                ? Date.parse(template.endedAt) - Date.parse(template.startedAt)
                : 2_000;
        const delay =
            task.kind === "service"
                ? SERVICE_LINE_MS
                : Math.min(
                      600,
                      Math.max(40, Math.min(took, MAX_REPLAY_MS) / Math.max(1, lines.length)),
                  );
        // Picks up after any lines the run already has (a service from the snapshot).
        let next = this.#logs.get(run.id)?.length ?? 0;
        const step = () => {
            if (run.status !== "running") return;
            const line = lines[next++];
            if (line) {
                const n = this.#appendLine(run, line);
                const frames =
                    template && this.#snapshot.frames[`${template.id}/${String(line.n)}`];
                if (frames) this.#snapshot.frames[`${run.id}/${String(n)}`] = frames;
                setTimeout(step, jitter(delay, delay));
            } else if (task.kind !== "service") {
                this.#copyChat(run, template);
                this.#finish(
                    run,
                    template?.endReason ?? "succeeded",
                    template?.exitCode ?? 0,
                    template?.isFailure,
                );
            }
        };
        setTimeout(step, delay);
    }

    #copyChat(run: Run, template: Run | undefined): void {
        const chat = this.#snapshot.chats[template?.chatId ?? ""];
        if (!chat) return;
        run.chatId = run.id;
        const blocks = chat.turns?.[0]?.blocks ?? [];
        this.#snapshot.chats[run.id] = { ...chat, turns: [{ run, blocks }] };
    }

    #appendLine(run: Run, line: LogLine): number {
        const log = this.#logs.get(run.id) ?? [];
        const entry = { ...line, n: log.length, ts: Date.now() };
        log.push(entry);
        this.#logs.set(run.id, log);
        for (const send of this.#logSubs.get(run.id) ?? []) send("line", entry, entry.n);
        return entry.n;
    }

    #finish(
        run: Run,
        endReason: NonNullable<Run["endReason"]>,
        exitCode: number,
        isFailure = false,
    ): void {
        const log = this.#logs.get(run.id) ?? [];
        Object.assign(run, {
            status: "ended",
            endReason,
            exitCode,
            isFailure,
            endedAt: new Date().toISOString(),
            stdoutLines: log.filter((l) => l.stream === "stdout").length,
            stderrLines: log.filter((l) => l.stream === "stderr").length,
        });
        this.#emit(isFailure ? "run.failed" : "run.completed", { run });
        for (const send of this.#logSubs.get(run.id) ?? []) {
            send("done", { finalLine: log.length - 1, status: endReason });
        }
    }

    #stopRun(runId: string | undefined): Response {
        return this.#withRun(runId, (run) => {
            if (run.status === "running") this.#finish(run, "stopped", -1);
            const task = this.#snapshot.tasks.find((t) => t.name === run.taskName);
            if (task) this.#syncService(task);
            return noContent();
        });
    }

    #deleteRuns(ids: string[], respond: () => Response): Response {
        for (const runId of ids) {
            const run = this.#runs.find((r) => r.id === runId);
            if (!run) continue;
            this.#deleted.add(runId);
            this.#emit("run.deleted", { runId, taskName: run.taskName });
        }
        return respond();
    }

    async #bulk(action: string | undefined, req: Request): Promise<Response> {
        const body: unknown = await req.json().catch(() => ({}));
        if (action === "restore") {
            const restored = selectRuns(this.#runs, body).filter((r) => this.#deleted.delete(r.id));
            for (const run of restored) this.#emit("run.updated", { run });
            return json({ affected: restored.length });
        }
        const picked = selectRuns(this.#live(), body);
        if (action === "delete") {
            const ids = picked.map((r) => r.id);
            return this.#deleteRuns(ids, () => json({ affected: ids.length, deleted: ids }));
        }
        if (action === "stop") {
            const running = picked.filter((r) => r.status === "running");
            for (const run of running) this.#finish(run, "stopped", -1);
            return json({ affected: running.length });
        }
        if (action === "rerun") {
            const triggered = picked.flatMap((r) => {
                const task = this.#snapshot.tasks.find((t) => t.name === r.taskName);
                return task ? [{ taskName: task.name, runId: this.#startRun(task, "ui").id }] : [];
            });
            return json({ triggered });
        }
        return problem(404, NOT_IN_DEMO);
    }

    // Memory climbs to the run's peak, CPU moves around its average.
    #usage(runId: string | undefined, url: URL): Response {
        return this.#withRun(runId, (run) => {
            if (!run.startedAt) return json({ points: [] });
            const start = Date.parse(run.startedAt);
            const end = run.endedAt ? Date.parse(run.endedAt) : Date.now();
            const since = Date.parse(url.searchParams.get("since") ?? run.startedAt);
            const step = Math.max(2_000, Math.ceil((end - start) / 500));
            const peak = run.peakMemoryBytes ?? 110e6;
            const average =
                run.cpuTimeMs === undefined
                    ? 6 / MOCK_CORES
                    : (100 * run.cpuTimeMs) / (Math.max(1, end - start) * MOCK_CORES);
            const points = [];
            for (let at = start, i = 0; at < end; at += step, i++) {
                const climb = Math.min(1, (at - start + step) / Math.max(step, (end - start) / 5));
                points.push({
                    startAt: at,
                    endAt: Math.min(end, at + step),
                    cpuPercent: average * (1 + 0.6 * Math.sin(i * 1.7) * Math.cos(i / 3)),
                    memoryBytes: Math.round(peak * climb * (0.96 + 0.04 * Math.cos(i / 4))),
                });
            }
            return json({ points: points.filter((p) => p.endAt > since) });
        });
    }

    // The demo machine's tasks like the seeded demo's: services busier in office
    // hours, a few scheduled tasks now and then. CPU is a share of the machine.
    #taskLoads(): { name: string; cpu: (at: number) => number; memory: (at: number) => number }[] {
        const tenth = (v: number) => Math.round(v * 10) / 10;
        const services = this.#snapshot.tasks.filter((t) => t.kind === "service");
        const jobs = this.#snapshot.tasks.filter((t) => t.kind !== "service").slice(0, 4);
        return [
            ...services.map((task, i) => ({
                name: task.name,
                cpu: (at: number) =>
                    tenth(
                        ((8 + 7 * i) / MOCK_CORES) * traffic(at) * (1 + 0.25 * wobble(i, at, 6e5)),
                    ),
                memory: (at: number) =>
                    Math.round((90 + 60 * i) * MIB * (0.9 + 0.05 * wobble(i, at, 1.08e7))),
            })),
            // A scheduled task shows up as a short burst whenever it runs.
            ...jobs.map((task, i) => {
                const running = (at: number) =>
                    Math.max(0, wobble(100 + i, at, 18e5) - 0.75) / 0.25;
                return {
                    name: task.name,
                    cpu: (at: number) => tenth(((40 + 25 * i) / MOCK_CORES) * running(at)),
                    memory: (at: number) =>
                        running(at) > 0 ? Math.round((120 + 40 * i) * MIB) : 0,
                };
            }),
        ];
    }

    #runwispAt(at: number): { cpu: number; memory: number } {
        return {
            cpu: Math.round((6 / MOCK_CORES) * (1 + 0.4 * wobble(50, at, 3e5)) * 10) / 10,
            memory: 46 * MIB,
        };
    }

    // The whole machine: the tasks, RunWisp and everything else on it.
    #machineAt(at: number): { cpu: number; memory: number } {
        const tasks = this.#taskLoads();
        const cpu = tasks.reduce(
            (sum, t) => sum + t.cpu(at),
            (30 / MOCK_CORES) * (0.6 + 0.4 * traffic(at)) * (1 + 0.3 * wobble(60, at, 12e5)) +
                0.8 / MOCK_CORES,
        );
        const memory = tasks.reduce(
            (sum, t) => sum + t.memory(at),
            (1800 + 80 * wobble(61, at, 2.16e7)) * MIB + this.#runwispAt(at).memory,
        );
        return { cpu: Math.min(100, cpu), memory };
    }

    // The machine history, bucketed like the daemon's. Tasks that used nothing
    // in the range are left out, as the daemon does.
    #usageHistory(url: URL): Response {
        const now = Date.now();
        const askedUntil = Date.parse(url.searchParams.get("until") ?? "");
        const until = Number.isNaN(askedUntil) ? now : askedUntil;
        const asked = Date.parse(url.searchParams.get("since") ?? "");
        const since = Number.isNaN(asked) ? until - 3_600_000 : asked;
        const lengths = [5e3, 15e3, 30e3, 9e5, 18e5];
        const keeps = [36e5, 864e5, 2592e5, 6048e5, 2592e6];
        // A minute of slack like the daemon's: "the last hour" arrives a moment longer.
        const span = until - since - 6e4;
        const tier = keeps.findIndex((keep) => span <= keep);
        const interval = lengths[tier < 0 ? 4 : tier] ?? 5e3;
        const step = interval * Math.max(1, Math.ceil(span / interval / 720));
        const times: number[] = [];
        const end = Math.min(until, now) - step;
        for (let at = since - (since % step); at < end; at += step) times.push(at);
        const tasks = this.#taskLoads()
            .map((t) => ({ name: t.name, cpu: times.map(t.cpu), memory: times.map(t.memory) }))
            .filter((t) => t.cpu.some((v) => v > 0) || t.memory.some((v) => v > 0));
        const runwisp = times.map((at) => this.#runwispAt(at));
        const machine = times.map((at) => this.#machineAt(at));
        return json({
            step,
            memoryTotal: MOCK_MEMORY_TOTAL,
            times,
            host: { cpu: machine.map((m) => m.cpu), memory: machine.map((m) => m.memory) },
            runwisp: { cpu: runwisp.map((r) => r.cpu), memory: runwisp.map((r) => r.memory) },
            tasks,
        });
    }

    #activity(url: URL): Response {
        const hours = intParam(url, "hours", 24);
        const since = url.searchParams.get("since");
        const start = since ? new Date(since) : new Date(Date.now() - (hours - 1) * 3_600_000);
        return json(runActivity(this.#live(), start, hours));
    }

    #chat(runId: string | undefined): Response {
        return this.#withRun(runId, (run) => {
            const chat = this.#snapshot.chats[run.chatId ?? ""];
            if (!chat) return problem(404, `run ${run.id} has no chat`);
            return json({ ...chat, replyBlocked: "Replies are off in the browser demo." });
        });
    }

    // --- logs ------------------------------------------------------------

    #logPage(runId: string | undefined, url: URL): Response {
        return this.#withRun(runId, (run) => {
            const lines = this.#logs.get(run.id) ?? [];
            const from = intParam(url, "from", -1000);
            const start = from < 0 ? Math.max(0, lines.length + from) : from;
            return json({
                lines: lines.slice(start, start + intParam(url, "limit", 1000)),
                firstAvailable: 0,
                totalLines: lines.length,
                truncated: false,
                finalized: run.status === "ended",
            });
        });
    }

    #rawLog(runId: string | undefined): Response {
        return this.#withRun(runId, (run) => {
            const text = (this.#logs.get(run.id) ?? []).map((l) => l.text).join("\n");
            return new Response(text, { headers: { "content-type": "text/plain" } });
        });
    }

    #logStream(runId: string | undefined, req: Request, url: URL): Response {
        return this.#withRun(runId, (run) =>
            sse(req, (send) => {
                const lines = this.#logs.get(run.id) ?? [];
                const from = intParam(url, "from", -1000);
                const start = from < 0 ? Math.max(0, lines.length + from) : from;
                for (const line of lines.slice(start)) send("line", line, line.n);
                if (run.status === "ended") {
                    send("done", { finalLine: lines.length - 1, status: run.endReason ?? "ended" });
                    return () => {};
                }
                const subs = this.#logSubs.get(run.id) ?? new Set<Send>();
                this.#logSubs.set(run.id, subs.add(send));
                return () => subs.delete(send);
            }),
        );
    }

    #searchLogs(taskName: string | undefined, url: URL): Response {
        const q = url.searchParams.get("q") ?? "";
        const caseSensitive = url.searchParams.get("case") === "true";
        let test: (text: string) => boolean;
        if (url.searchParams.get("regex") === "true") {
            try {
                const pattern = new RegExp(q, caseSensitive ? "" : "i");
                test = (text) => pattern.test(text);
            } catch {
                return problem(422, "Invalid regular expression");
            }
        } else {
            const needle = caseSensitive ? q : q.toLowerCase();
            test = (text) => (caseSensitive ? text : text.toLowerCase()).includes(needle);
        }
        const only = url.searchParams.get("runId");
        const runs = this.#live().filter(
            (r) => r.taskName === taskName && (!only || r.id === only),
        );
        const limit = intParam(url, "limit", 200);
        const perRun = url.searchParams.get("firstPerRun") === "true" ? 1 : undefined;
        const items = runs
            .flatMap((r) =>
                (this.#logs.get(r.id) ?? [])
                    .filter((l) => test(l.text))
                    .slice(0, perRun)
                    .map((l) => ({
                        runId: r.id,
                        n: l.n,
                        stream: l.stream,
                        text: l.text,
                        ts: l.ts,
                    })),
            )
            .slice(0, limit);
        return json({ items, exhausted: true, scannedRuns: runs.length });
    }

    // --- notifications ---------------------------------------------------

    #unread(): number {
        return this.#snapshot.notifications.filter((n) => !n.readAt).length;
    }

    #notifications(url: URL): Response {
        const before = url.searchParams.get("before");
        const limit = intParam(url, "limit", 50);
        const items = this.#snapshot.notifications
            .filter((n) => !before || n.id < before)
            .sort((a, b) => (a.id < b.id ? 1 : -1));
        const page = items.slice(0, limit);
        const last = page.at(-1);
        return json({
            items: page,
            ...(items.length > limit && last ? { nextCursor: last.id } : {}),
        });
    }

    #markRead(id: string | undefined, read: boolean): Response {
        const now = new Date().toISOString();
        const touched: Notification[] = this.#snapshot.notifications.filter(
            (n) => id === undefined || n.id === id,
        );
        for (const n of touched) {
            if (read) n.readAt ??= now;
            else delete n.readAt;
        }
        this.#emit("notification.unreadCountChanged", { unreadCount: this.#unread() });
        return noContent();
    }
}

/** A route pattern from a template whose ${} slots are capture groups. */
function re(strings: TemplateStringsArray, ...groups: string[]): RegExp {
    const escape = (s: string) => s.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
    return new RegExp(`^${strings.map((s, i) => escape(s) + (groups[i] ?? "")).join("")}$`);
}
