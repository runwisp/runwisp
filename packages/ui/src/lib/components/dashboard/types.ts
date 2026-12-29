// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

import type { UsageHistory, UsagePoint } from "@runwisp/common";

/** A run's CPU and memory history, oldest first; from `since` on when given. */
export type FetchUsageFn = (runId: string, since?: Date) => Promise<UsagePoint[]>;

export interface DaemonStats {
    cpuUsage: number;
    memUsage: number;
    activeTasks: number;
    successRate: number;
}

/** A single output-search hit surfaced under its run in the history rail. */
export interface RunOutputMatch {
    line: number;
    text: string;
}

/** The machine history of a range, and the time its axis covers. */
export interface MachineUsageFrame {
    history: UsageHistory;
    from: number;
    to: number;
}

/** Reads the machine history of the last `span` ms. */
export type FetchMachineUsageFn = (span: number) => Promise<MachineUsageFrame>;
