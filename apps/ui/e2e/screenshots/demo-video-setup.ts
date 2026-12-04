// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Global setup for the showcase clip (playwright.demo-video.config.ts): the
// screenshot harness's demo daemon, with backup-postgres sped up. The demo runs
// it at real speed (SQL for ~20s, then a pg_dump bar ticking every 16-30s), so
// its progress bars would never reach the camera. Only the sleeps change; the
// output is the same.

import type { FullConfig } from "@playwright/test";
import { bootDemoDaemon } from "./global-setup";

const SPEEDUPS: [from: string, to: string][] = [
    // Pause between the SQL statements.
    [
        `if [ -z "$line" ]; then sleep "$(( 2 + RANDOM % 4 )).$(( RANDOM % 10 ))"; continue; fi`,
        `if [ -z "$line" ]; then sleep 0.3; continue; fi`,
    ],
    // pg_dump bar: 60 ticks.
    [
        `if [ "$i" -le 60 ]; then sleep "$pace.$(( RANDOM % 10 ))"; fi`,
        `if [ "$i" -le 60 ]; then sleep 0.045; fi`,
    ],
    // S3 upload bar: 40 ticks.
    [
        `if [ "$i" -le 40 ]; then sleep "$(( 3 + RANDOM % 4 )).$(( RANDOM % 10 ))"; fi`,
        `if [ "$i" -le 40 ]; then sleep 0.035; fi`,
    ],
];

function speedUpBackup(toml: string): string {
    return SPEEDUPS.reduce((out, [from, to]) => {
        // Fail loudly when the demo script changes, rather than record a clip
        // that silently lost its progress bars again.
        if (!out.includes(from)) throw new Error(`demo-video setup: no "${from}" in demo config`);
        return out.replace(from, to);
    }, toml);
}

export default function globalSetup(_config: FullConfig): Promise<void> {
    return bootDemoDaemon(speedUpBackup);
}
