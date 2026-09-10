// Pool scheduling helpers (W1–W9). Pure functions only: the pool semantics
// live in @multica/core so every surface (list grouping, detail readouts,
// selectors) reads them from one place instead of re-deriving "default".

import type { AgentRuntime } from "../types";

// Matches poolsched.DefaultPool on the server and the agent_runtime.pool /
// agent_task_queue.pool column default (migration 343).
export const DEFAULT_RUNTIME_POOL = "default";

/**
 * The runtime's pool, normalized. Backends predating W9 omit `pool`, and an
 * empty string never occurs on real rows (NOT NULL DEFAULT 'default'), so
 * both collapse to "default" here — callers can group without a null branch.
 */
export function runtimePoolOrDefault(
  runtime: Pick<AgentRuntime, "pool"> | undefined | null,
): string {
  const pool = runtime?.pool?.trim();
  return pool ? pool : DEFAULT_RUNTIME_POOL;
}

export interface RuntimePoolGroup {
  /** Normalized pool name (never empty). */
  pool: string;
  /** True for the implicit pool every W1-predating runtime lives in. */
  isDefault: boolean;
  runtimes: AgentRuntime[];
}

/**
 * Partitions runtimes into pool groups ordered deterministically: the
 * default pool first (it is the unremarkable baseline), then named pools
 * alphabetically. Within a group the input order is preserved — callers pass
 * the server's created_at ordering so grouping never shuffles rows.
 */
export function groupRuntimesByPool(
  runtimes: readonly AgentRuntime[],
): RuntimePoolGroup[] {
  const groups = new Map<string, RuntimePoolGroup>();
  for (const runtime of runtimes) {
    const pool = runtimePoolOrDefault(runtime);
    let group = groups.get(pool);
    if (!group) {
      group = {
        pool,
        isDefault: pool === DEFAULT_RUNTIME_POOL,
        runtimes: [],
      };
      groups.set(pool, group);
    }
    group.runtimes.push(runtime);
  }
  return [...groups.values()].sort((a, b) => {
    if (a.isDefault !== b.isDefault) return a.isDefault ? -1 : 1;
    return a.pool.localeCompare(b.pool);
  });
}

/**
 * Occupancy readout for the detail page. `known` is false when the backend
 * did not report occupancy (pre-W9, or the `owner=me` read path) or reported
 * a non-finite number — the UI must render "unknown", not "0 / 2".
 */
export function runtimeOccupancy(
  runtime: Pick<AgentRuntime, "current_occupancy">,
): { known: boolean; current: number } {
  const raw = runtime.current_occupancy;
  if (typeof raw !== "number" || !Number.isFinite(raw) || raw < 0) {
    return { known: false, current: 0 };
  }
  return { known: true, current: Math.floor(raw) };
}

/**
 * Sorted label entries for key/value rendering. Values are shown verbatim;
 * keys sort with the same deterministic locale comparison as pool names.
 */
export function runtimeLabelEntries(
  runtime: Pick<AgentRuntime, "labels">,
): Array<[string, string]> {
  const labels = runtime.labels;
  if (!labels) return [];
  return Object.entries(labels)
    .filter((entry): entry is [string, string] => typeof entry[1] === "string")
    .sort(([a], [b]) => a.localeCompare(b));
}

// Runtime kinds (W11), matching the CHECK constraint on
// agent_runtime.runtime_kind (migration 350). "cli" is the only executable
// kind today; the other two are P2 placeholders.
export const RUNTIME_KIND_CLI = "cli";
export const RUNTIME_KIND_SERVER = "server";
export const RUNTIME_KIND_REST_AGENT = "rest_agent";

/**
 * The runtime's execution-channel kind, normalized (W11). Backends predating
 * W11 omit `runtime_kind` and an empty string never occurs on real rows
 * (NOT NULL DEFAULT 'cli'), so both collapse to "cli". An unrecognized
 * future kind is returned verbatim — the UI switch must keep a default
 * branch for it.
 */
export function runtimeKindOrDefault(
  runtime: Pick<AgentRuntime, "runtime_kind"> | undefined | null,
): string {
  const kind = runtime?.runtime_kind?.trim();
  return kind ? kind : RUNTIME_KIND_CLI;
}

/**
 * Sorted business-attribute entries (W11), same rendering contract as
 * runtimeLabelEntries. These are the server-owned layer edited via PATCH.
 */
export function runtimeBusinessLabelEntries(
  runtime: Pick<AgentRuntime, "business_labels">,
): Array<[string, string]> {
  const labels = runtime.business_labels;
  if (!labels) return [];
  return Object.entries(labels)
    .filter((entry): entry is [string, string] => typeof entry[1] === "string")
    .sort(([a], [b]) => a.localeCompare(b));
}

export interface RuntimeToolEntry {
  name: string;
  /** Version string, or null when the daemon advertised `true` (present, version unknown). */
  version: string | null;
}

/**
 * Capability tools as display entries, sorted by name. The daemon's probe
 * reports `true` for a tool whose version it could not read (W2) — that is
 * "present, version unknown", rendered as a bare checkmark.
 */
export function runtimeToolEntries(
  runtime: Pick<AgentRuntime, "capabilities">,
): RuntimeToolEntry[] {
  const tools = runtime.capabilities?.tools;
  if (!tools) return [];
  return Object.entries(tools)
    .map(([name, value]) => ({
      name,
      version: typeof value === "string" ? value : null,
    }))
    .sort((a, b) => a.name.localeCompare(b.name));
}

/** Capability actions as advertised (e.g. "code-edit", "test"), sorted. */
export function runtimeActionEntries(
  runtime: Pick<AgentRuntime, "capabilities">,
): string[] {
  const actions = runtime.capabilities?.actions;
  if (!Array.isArray(actions)) return [];
  return actions
    .filter((action): action is string => typeof action === "string")
    .sort((a, b) => a.localeCompare(b));
}
