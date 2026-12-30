// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

import { isService, runStatus, type RunStatus, type Run, type Task } from "@runwisp/common";
import { hasCron, isServiceStopped, taskGroup } from "#lib/utils/task.ts";

export type OverviewTaskState =
    "attention" | "running" | "stopped" | "paused" | "scheduled" | "manual" | "idle";
export type OverviewTaskFilter = "all" | "attention" | "running" | "scheduled" | "manual";
export type OverviewTaskSortKey = "attention" | "last_activity" | "next_run" | "name";

export interface TaskOverview {
    task: Task;
    lastRun: Run | undefined;
    lastStatus: RunStatus | undefined;
    /** The run that needs a person: one whose agent waits for an approval, else the
     *  task's newest ended run when it failed, so a task stays failing while a new
     *  run of it is in progress. A service that's running again is not failing,
     *  unless some of its instances are down. A service can need attention without
     *  such a run: ask `needsAttention`. */
    attention: Run | undefined;
    state: OverviewTaskState;
    nextRunMs: number | undefined;
    isApiOnly: boolean;
}

export type OverviewTaskCounts = Record<OverviewTaskFilter, number>;

const TASK_STATE_ORDER: Record<OverviewTaskState, number> = {
    attention: 0,
    running: 1,
    stopped: 2,
    paused: 3,
    scheduled: 4,
    manual: 5,
    idle: 6,
};
const LOWEST_PRIORITY_TIME = -1;

export function needsAttention(task: Pick<TaskOverview, "attention" | "state">): boolean {
    return task.attention !== undefined || task.state === "attention";
}

/**
 * Whether a service has an instance that is down after a failure or for good.
 * The daemon also calls it degraded while instances start for the first time or
 * after an operator's restart, which is no reason for alarm.
 */
function hasDownInstance({ service }: Task, lastEnded: Run | undefined): boolean {
    if (service?.state !== "degraded" && service?.state !== "fatal") return false;
    return (service.instances ?? []).some(
        (i) =>
            i.state === "fatal" ||
            i.state === "stopped" ||
            (i.state === "restarting" &&
                (i.startFails > 0 || (i.restartCount > 0 && lastEnded?.isFailure === true))),
    );
}

export function buildTaskOverviews(
    tasks: Task[],
    recentRuns: Run[],
    runningRuns: Run[],
): TaskOverview[] {
    // Talking about a run is not a run of the task: it neither fails nor fixes it.
    const recent = recentRuns.filter(isTaskRun);
    const recentRunsByTask = buildLatestRunByTask(recent, (run) => toTimestamp(run.createdAt));
    const runningRunsByTask = buildLatestRunByTask(runningRuns.filter(isTaskRun), runStartTime);
    const endedRunsByTask = buildLatestRunByTask(
        recent.filter((run) => run.status === "ended"),
        runStartTime,
    );
    const waitingRunsByTask = buildLatestRunByTask(
        runningRuns.filter((run) => run.waitingSince),
        runStartTime,
    );

    return tasks.map((task) => {
        const activeRun = runningRunsByTask.get(task.name);
        // The recent-runs list is capped globally, so a task whose last run is
        // older than that window is absent from it. Fall back to the task's own
        // lastRun (the running run may also be outside the running-runs cap).
        const lastRun = activeRun ?? newerRun(recentRunsByTask.get(task.name), task.lastRun);
        const lastStatus = lastRun ? runStatus(lastRun) : undefined;
        const nextRunMs = toTimestamp(task.nextRunAt);
        // A service is never API-triggered: its manualTrigger gates stop/start.
        const isApiOnly = !isService(task.kind) && task.manualTrigger && !hasCron(task);
        const running = activeRun !== undefined || lastRun?.status === "running";
        const lastEnded = newerRun(task.lastEndedRun, endedRunsByTask.get(task.name));
        const waiting = waitingRunsByTask.get(task.name);
        const down = hasDownInstance(task, lastEnded);
        const lastFailure =
            lastEnded?.isFailure === true && (down || !(running && isService(task.kind)))
                ? lastEnded
                : undefined;

        let state: OverviewTaskState = "idle";
        if (waiting || down) {
            state = "attention";
        } else if (running) {
            state = "running";
        } else if (lastFailure) {
            state = "attention";
        } else if (isServiceStopped(task)) {
            state = "stopped";
        } else if (task.pausedAt) {
            state = "paused";
        } else if (nextRunMs !== undefined) {
            state = "scheduled";
        } else if (isApiOnly) {
            state = "manual";
        }

        return {
            task,
            lastRun,
            lastStatus,
            attention: waiting ?? lastFailure,
            state,
            nextRunMs,
            isApiOnly,
        };
    });
}

/**
 * The unread notifications to list under the failing tasks, newest first: a
 * listed task's own are skipped, since its card is already on screen.
 */
export function attentionNotifications<T extends { taskName: string; readAt?: string | undefined }>(
    notifications: T[],
    failing: TaskOverview[],
    limit: number,
): T[] {
    const listed = new Set(failing.map(({ task }) => task.name));
    return notifications.filter((n) => !n.readAt && !listed.has(n.taskName)).slice(0, limit);
}

export function countTaskOverviews(taskOverviews: TaskOverview[]): OverviewTaskCounts {
    const count = (filter: OverviewTaskFilter) =>
        taskOverviews.filter((task) => matchesFilter(task, filter)).length;
    return {
        all: count("all"),
        attention: count("attention"),
        running: count("running"),
        scheduled: count("scheduled"),
        manual: count("manual"),
    };
}

export interface OverviewTaskGroup {
    name: string;
    count: number;
}

/** The task groups in config order, each with how many tasks it holds. */
export function listTaskGroups(taskOverviews: TaskOverview[]): OverviewTaskGroup[] {
    const counts = new Map<string, number>();
    for (const { task } of taskOverviews) {
        const name = taskGroup(task);
        counts.set(name, (counts.get(name) ?? 0) + 1);
    }
    return [...counts].map(([name, count]) => ({ name, count }));
}

/** The tasks in `group`, or all of them when no group is picked. */
export function inTaskGroup(
    taskOverviews: TaskOverview[],
    group: string | undefined,
): TaskOverview[] {
    if (!group) return taskOverviews;
    return taskOverviews.filter(({ task }) => taskGroup(task) === group);
}

export function filterTaskOverviews(
    taskOverviews: TaskOverview[],
    searchQuery: string,
    filter: OverviewTaskFilter,
    sortBy: OverviewTaskSortKey,
): TaskOverview[] {
    const normalizedQuery = searchQuery.trim().toLowerCase();

    const filtered = taskOverviews.filter((task) => {
        if (!matchesFilter(task, filter)) {
            return false;
        }
        if (!normalizedQuery) {
            return true;
        }
        return matchesSearch(task, normalizedQuery);
    });

    return sortTaskOverviews(filtered, sortBy);
}

export function sortRunsByStartDesc(runs: Run[]): Run[] {
    return [...runs].sort(
        (left, right) =>
            (runStartTime(right) ?? LOWEST_PRIORITY_TIME) -
            (runStartTime(left) ?? LOWEST_PRIORITY_TIME),
    );
}

/** False for a reply to an agent chat, which is a run but not one of the task's work. */
function isTaskRun(run: Run): boolean {
    return run.message === undefined;
}

/** When the run started, falling back to when it was created. */
function runStartTime(run: Run | undefined): number | undefined {
    return toTimestamp(run?.startedAt) ?? toTimestamp(run?.createdAt);
}

/** The run that started later; either may be missing. */
function newerRun(left: Run | undefined, right: Run | undefined): Run | undefined {
    if (!left || !right) return left ?? right;
    return (runStartTime(right) ?? LOWEST_PRIORITY_TIME) >
        (runStartTime(left) ?? LOWEST_PRIORITY_TIME)
        ? right
        : left;
}

function buildLatestRunByTask(
    runs: Run[],
    getTimestamp: (run: Run) => number | undefined,
): Map<string, Run> {
    const sortedRuns = [...runs].sort((left, right) => {
        const leftTime = getTimestamp(left) ?? LOWEST_PRIORITY_TIME;
        const rightTime = getTimestamp(right) ?? LOWEST_PRIORITY_TIME;
        return rightTime - leftTime;
    });

    const runsByTask = new Map<string, Run>();
    for (const run of sortedRuns) {
        if (!runsByTask.has(run.taskName)) {
            runsByTask.set(run.taskName, run);
        }
    }
    return runsByTask;
}

function matchesFilter(task: TaskOverview, filter: OverviewTaskFilter): boolean {
    switch (filter) {
        case "all":
            return true;
        case "scheduled":
            return task.nextRunMs !== undefined;
        case "manual":
            return task.isApiOnly && task.nextRunMs === undefined;
        case "attention":
            return needsAttention(task);
        default:
            return task.state === filter;
    }
}

function matchesSearch(task: TaskOverview, query: string): boolean {
    const group = task.task.group?.toLowerCase() ?? "";
    const description = task.task.description?.toLowerCase() ?? "";
    const cron = task.task.cron?.toLowerCase() ?? "";

    return [task.task.name.toLowerCase(), group, description, cron].some((value) =>
        value.includes(query),
    );
}

type TaskOverviewComparator = (left: TaskOverview, right: TaskOverview) => number;

/** Combines comparators, applying each in order until one returns non-zero. */
function compareBy(...comparators: TaskOverviewComparator[]): TaskOverviewComparator {
    return (left, right) =>
        comparators.reduce(
            (result, comparator) => (result !== 0 ? result : comparator(left, right)),
            0,
        );
}

const byName: TaskOverviewComparator = (left, right) =>
    left.task.name.localeCompare(right.task.name);

const byNextRunAscending: TaskOverviewComparator = (left, right) =>
    compareOptional(left.nextRunMs, right.nextRunMs, 1);

const byLastActivityDescending: TaskOverviewComparator = (left, right) =>
    compareOptional(runStartTime(left.lastRun), runStartTime(right.lastRun), -1);

const byStateOrder: TaskOverviewComparator = (left, right) =>
    TASK_STATE_ORDER[left.state] - TASK_STATE_ORDER[right.state];

const SORT_COMPARATORS: Record<OverviewTaskSortKey, TaskOverviewComparator> = {
    name: byName,
    next_run: compareBy(byNextRunAscending, byLastActivityDescending, byName),
    last_activity: compareBy(byLastActivityDescending, byNextRunAscending, byName),
    attention: compareBy(byStateOrder, byLastActivityDescending, byNextRunAscending, byName),
};

function sortTaskOverviews(
    taskOverviews: TaskOverview[],
    sortBy: OverviewTaskSortKey,
): TaskOverview[] {
    return [...taskOverviews].sort(SORT_COMPARATORS[sortBy]);
}

/** Orders numbers by `direction` (1 ascending, -1 descending); undefined always sorts last. */
function compareOptional(
    left: number | undefined,
    right: number | undefined,
    direction: 1 | -1,
): number {
    if (left === right) {
        return 0;
    }
    if (left === undefined) {
        return 1;
    }
    if (right === undefined) {
        return -1;
    }
    return (left - right) * direction;
}

function toTimestamp(value: string | undefined): number | undefined {
    if (!value) {
        return undefined;
    }

    const timestamp = new Date(value).getTime();
    return Number.isNaN(timestamp) ? undefined : timestamp;
}
