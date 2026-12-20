// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { systemApi, systemEventSchema, configStaleEventSchema, type MetricsSample } from "$lib/api";
import { connectionStore } from "$lib/stores/connection.svelte";
import { appEventStream } from "$lib/stores/app-stream";
import { createLogger } from "@runwisp/common";
import { safeParseJSON } from "$lib/utils/parse";
import { retainRecent } from "$lib/utils/metrics-window";
import type { ResourceUsage, Task } from "@runwisp/common";

// History kept for the dashboard: seeded from /api/system/metrics, then grown
// by pushed samples (one every ~5s), pruned by timestamp to well past the
// five-minute chart so gaps or a slower cadence don't shorten it.
const METRICS_RETENTION_MS = 10 * 60_000;

class SystemStore {
    version = $state("—");
    uptime = $state("—");
    cpuUsage = $state(0);
    memUsage = $state(0);
    metricsHistory = $state<MetricsSample[]>([]);
    fingerprint = $state("—");
    // [daemon] name; shown in place of the fingerprint when set.
    name = $state("");
    timezone = $state("");
    timezoneSource = $state("");
    configStale = $state(false);
    // The daemon runs as root, so host commands that reach it need sudo.
    runsAsRoot = $state(false);
    // Standalone assumptions until the first /api/daemon lands: a standalone
    // daemon must never flash a station chip or hide its scheduling UI during
    // hydration. Components read these reactively and self-correct.
    stationEnabled = $state(false);
    // This runner's page on the station (its runner list until the station has
    // named it); empty when no station is configured.
    stationUrl = $state("");
    schedulingActive = $state(true);
    // Update availability lands from /api/daemon once the background checker has
    // heard back from concierge; false/empty until then and when the check is off.
    updateAvailable = $state(false);
    latestVersion = $state("");
    // Gate the feedback card: check_updates off keeps the dashboard from talking
    // to concierge at all; startedAt (epoch ms) drives its one-hour uptime wait.
    checkUpdates = $state(false);
    startedAt = $state(0);
    // Live CPU/memory per task from the system event. null until the first one
    // lands, so usageFor falls back to the usage the task was fetched with.
    #taskUsage = $state<Record<string, ResourceUsage> | null>(null);
    // Live CPU/memory per running run, by run ID, from the same event.
    #runUsage = $state<Record<string, ResourceUsage>>({});
    // Lines each running run has printed so far, by run ID, from the same event.

    #subscribed = false;
    #generation = 0;
    #infoRequest = 0;
    #unsubscribes: (() => void)[] = [];
    readonly #logger = createLogger("SystemStore");

    // Subscribe before seeding so a reload during the initial fetch is observed.
    // Idempotent: the stream subscription is bound once and survives
    // re-entrant init() calls on auth.
    async init(): Promise<void> {
        this.#subscribe();
        await this.#seed();
    }

    usageFor(task: Task): ResourceUsage | undefined {
        return this.#taskUsage ? this.#taskUsage[task.name] : task.usage;
    }

    // Browser tab title, prefixed with [daemon] name so tabs of several
    // daemons stay apart.
    title(page?: string): string {
        return [page, this.name, "RunWisp"].filter(Boolean).join(" · ");
    }

    runUsage(runId: string): ResourceUsage | undefined {
        return this.#runUsage[runId];
    }

    disconnect(): void {
        this.#generation++;
        this.#infoRequest++;
        for (const off of this.#unsubscribes) off();
        this.#unsubscribes = [];
        this.#subscribed = false;
    }

    // A reconnect seeds again to backfill any metrics missed while disconnected.
    async #seed(): Promise<void> {
        await Promise.all([this.#refreshStats(), this.#refreshInfo()]);
    }

    async #refreshStats(): Promise<void> {
        const generation = this.#generation;
        try {
            const [sys, history] = await Promise.all([
                systemApi.getStats(),
                systemApi.getMetricsHistory().catch(() => []),
            ]);
            if (generation !== this.#generation) return;
            this.version = sys.version;
            this.uptime = sys.uptime;
            this.cpuUsage = sys.cpuUsage;
            this.memUsage = sys.memUsage;
            this.metricsHistory = retainRecent(history, METRICS_RETENTION_MS);
        } catch {
            // System stats are secondary.
        }
    }

    async #refreshInfo(): Promise<void> {
        const request = ++this.#infoRequest;
        try {
            const info = await systemApi.getInfo();
            if (request !== this.#infoRequest) return;
            this.fingerprint = info.fingerprint;
            this.name = info.name;
            this.timezone = info.resolvedTimezone;
            this.timezoneSource = info.timezoneSource;
            this.configStale = info.configStale;
            this.runsAsRoot = info.runsAsRoot;
            this.stationEnabled = info.stationEnabled;
            this.stationUrl = info.stationUrl ?? "";
            this.schedulingActive = info.schedulingActive;
            this.updateAvailable = info.updateAvailable;
            this.latestVersion = info.latestVersion;
            this.checkUpdates = info.checkUpdates;
            const started = Date.parse(info.startedAt);
            this.startedAt = Number.isNaN(started) ? 0 : started;
        } catch {
            // Retry on the next reload or reconnect.
        }
    }

    #subscribe(): void {
        if (this.#subscribed) return;
        this.#subscribed = true;
        this.#unsubscribes.push(
            connectionStore.onReconnect(() => void this.#seed()),
            appEventStream.subscribe("tasks.changed", () => void this.#refreshInfo()),
            appEventStream.subscribe("system", (data) => {
                const parsed = safeParseJSON(data, systemEventSchema);
                if (!parsed.success) {
                    this.#logger.warn("Invalid system SSE payload", parsed.error);
                    return;
                }
                const { sample, uptime, tasks, runs } = parsed.data;
                this.cpuUsage = sample.cpuUsage;
                this.memUsage = sample.memUsage;
                this.metricsHistory = retainRecent(
                    [...this.metricsHistory, sample],
                    METRICS_RETENTION_MS,
                );
                this.uptime = uptime;
                this.#taskUsage = tasks ?? {};
                this.#runUsage = runs ?? {};
            }),
            appEventStream.subscribe("config.stale", (data) => {
                const parsed = safeParseJSON(data, configStaleEventSchema);
                if (!parsed.success) {
                    this.#logger.warn("Invalid config.stale SSE payload", parsed.error);
                    return;
                }
                this.configStale = parsed.data.stale;
            }),
        );
    }
}

export const systemStore = new SystemStore();
