// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: Apache-2.0

export type {
  Task,
  Run,
  RunActivity,
  paths as APIPaths,
  operations as APIOperations,
  Schemas as APISchemas,
} from "./generated/api.js";

import type { components, operations, Run } from "./generated/api.js";

/** One event of the live feed (GET /api/events/stream). */
type AppEvent =
  operations["streamAppEvents"]["responses"][200]["content"]["text/event-stream"][number];
export type AppEventName = AppEvent["event"];
export type AppEventData<N extends AppEventName> = Extract<AppEvent, { event: N }>["data"];

export type RunSelector = components["schemas"]["RunSelector"];

/** Live CPU and memory use of a task's running processes. */
export type ResourceUsage = components["schemas"]["ResourceUsage"];

/** An AI agent's chat: one turn per run, each a list of blocks. */
export type Chat = components["schemas"]["ChatBody"];
export type ChatTurn = components["schemas"]["ChatTurn"];
export type ChatBlock = components["schemas"]["ChatBlock"];
export type ChatAnswer = components["schemas"]["AnswerInputBody"]["answer"];

/** The average CPU and highest memory use of a run inside one stretch of time. */
export type UsagePoint = components["schemas"]["UsagePoint"];
export type UsageHistory = components["schemas"]["UsageHistory"];

/** A per-execution parameter an operator may supply at manual trigger time. */
export type TaskParam = components["schemas"]["TaskParam"];

export type AuthChallengeBody = components["schemas"]["AuthChallengeBody"];
export type AuthStatusBody = components["schemas"]["AuthStatusBody"];

/**
 * EndReason is the union of all reasons a run can end. The single source of
 * truth is the Go `model.EndReason` enum, surfaced via the OpenAPI spec
 * (`components.schemas.EndReason`) and consumed here from the generated
 * `api.ts`. Add new reasons in Go; this re-export keeps the TS surface in
 * lockstep.
 */
export type EndReason = components["schemas"]["EndReason"];

// Runtime constants remain manual until the Go app exposes enum metadata.
export const RUN_PHASES = ["pending", "running", "ended"] as const;
export type RunPhase = (typeof RUN_PHASES)[number];

/**
 * Runtime mirror of the generated `EndReason` union. Needed because the
 * generated TS type is structural-only (no runtime form), but consumers
 * (zod schemas, status filters) need an enumerable list. Drift is guarded
 * on both sides: the `satisfies` clause rejects unknown values, and the
 * `_EndReasonsExhaustive` check below rejects missing ones.
 */
export const END_REASONS = [
  "succeeded",
  "failed",
  "stopped",
  "timeout",
  "crashed",
  "skipped",
  "log_overflow",
  "queue_full",
  "dst_skipped",
  "daemon_stopped",
  "missed",
  "start_failed",
  "unhealthy",
  "container_down",
  "agent_failed",
  "needs_input",
  "out_of_memory",
] as const satisfies readonly EndReason[];

// Compile-time exhaustiveness: identity-asserts that every EndReason
// produced by the Go spec appears in END_REASONS. If Go adds a new value
// without updating this array, this line fails with a missing-member error.
type _EndReasonsExhaustive = Exclude<
  EndReason,
  (typeof END_REASONS)[number]
> extends never
  ? true
  : false;
// Triggers a compile-time error if any EndReason is missing from END_REASONS.
true satisfies _EndReasonsExhaustive;

/** Union of phases and end-reasons for UI display/filtering. */
export type RunStatus = RunPhase | EndReason;

export const TRIGGERS = ["cron", "api", "ui", "cli", "station", "service", "startup", "hook"] as const;

export type Trigger = (typeof TRIGGERS)[number];

/** Derive a display status from a run's phase + optional end reason. */
export function displayStatus(
  phase: RunPhase,
  endReason?: EndReason | null,
): RunStatus {
  if (phase === "ended") {
    if (endReason) return endReason;
    return "ended";
  }
  return phase;
}

/**
 * What to show for a run. An agent that waits for an approval is still running,
 * but what matters about it is the same as once it gave up waiting.
 */
export function runStatus(
  run: Pick<Run, "status" | "endReason" | "waitingSince">,
): RunStatus {
  if (run.waitingSince) return "needs_input";
  return displayStatus(run.status, run.endReason);
}

export function isService(kind: string | undefined | null): boolean {
  return kind === "service";
}
