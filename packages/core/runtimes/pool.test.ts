// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { AgentRuntime } from "../types";
import {
  DEFAULT_RUNTIME_POOL,
  groupRuntimesByPool,
  runtimeActionEntries,
  runtimeLabelEntries,
  runtimeOccupancy,
  runtimePoolOrDefault,
  runtimeToolEntries,
} from "./pool";

function makeRuntime(overrides: Partial<AgentRuntime> = {}): AgentRuntime {
  return {
    id: "runtime-1",
    workspace_id: "ws-1",
    daemon_id: "daemon-1",
    name: "Claude (dev.local)",
    runtime_mode: "local",
    provider: "claude",
    launch_header: "",
    status: "online",
    device_info: "dev.local",
    metadata: {},
    owner_id: "user-1",
    visibility: "private",
    last_seen_at: null,
    created_at: "2026-05-17T11:00:00Z",
    updated_at: "2026-05-17T11:00:00Z",
    ...overrides,
  };
}

describe("runtimePoolOrDefault", () => {
  it("returns the pool when present", () => {
    expect(runtimePoolOrDefault(makeRuntime({ pool: "gpu" }))).toBe("gpu");
  });

  it("normalizes missing, empty and whitespace-only pools to default", () => {
    // Pre-W9 backends omit the field entirely; the column default makes a
    // real empty string impossible, but the helper stays total anyway.
    expect(runtimePoolOrDefault(makeRuntime({}))).toBe(DEFAULT_RUNTIME_POOL);
    expect(runtimePoolOrDefault(makeRuntime({ pool: "" }))).toBe(DEFAULT_RUNTIME_POOL);
    expect(runtimePoolOrDefault(makeRuntime({ pool: "   " }))).toBe(DEFAULT_RUNTIME_POOL);
    expect(runtimePoolOrDefault(null)).toBe(DEFAULT_RUNTIME_POOL);
    expect(runtimePoolOrDefault(undefined)).toBe(DEFAULT_RUNTIME_POOL);
  });
});

describe("groupRuntimesByPool", () => {
  it("groups by pool with default first, then named pools alphabetically", () => {
    const groups = groupRuntimesByPool([
      makeRuntime({ id: "a", pool: "windows" }),
      makeRuntime({ id: "b" }), // pre-W9 row → default
      makeRuntime({ id: "c", pool: "gpu" }),
      makeRuntime({ id: "d", pool: "default" }),
      makeRuntime({ id: "e", pool: "gpu" }),
    ]);

    expect(groups.map((g) => g.pool)).toEqual(["default", "gpu", "windows"]);
    expect(groups[0]?.isDefault).toBe(true);
    expect(groups[0]?.runtimes.map((r) => r.id)).toEqual(["b", "d"]);
    expect(groups[1]?.runtimes.map((r) => r.id)).toEqual(["c", "e"]);
    expect(groups.slice(1).every((g) => !g.isDefault)).toBe(true);
  });

  it("preserves input order inside a group and returns [] for no runtimes", () => {
    const groups = groupRuntimesByPool([
      makeRuntime({ id: "late", pool: "gpu", created_at: "2026-06-01T00:00:00Z" }),
      makeRuntime({ id: "early", pool: "gpu", created_at: "2026-05-01T00:00:00Z" }),
    ]);
    // The server orders by created_at; grouping must not re-sort rows.
    expect(groups[0]?.runtimes.map((r) => r.id)).toEqual(["late", "early"]);
    expect(groupRuntimesByPool([])).toEqual([]);
  });
});

describe("runtimeOccupancy", () => {
  it("reports a known numeric occupancy", () => {
    expect(runtimeOccupancy(makeRuntime({ current_occupancy: 2 }))).toEqual({
      known: true,
      current: 2,
    });
    expect(runtimeOccupancy(makeRuntime({ current_occupancy: 0 }))).toEqual({
      known: true,
      current: 0,
    });
  });

  it("reports unknown for missing, null and non-finite values", () => {
    // The `owner=me` read and pre-W9 backends never send the field; that is
    // "unknown", which the UI must render differently from "0 in flight".
    expect(runtimeOccupancy(makeRuntime({}))).toEqual({ known: false, current: 0 });
    expect(runtimeOccupancy(makeRuntime({ current_occupancy: null }))).toEqual({
      known: false,
      current: 0,
    });
    expect(runtimeOccupancy(makeRuntime({ current_occupancy: -1 }))).toEqual({
      known: false,
      current: 0,
    });
  });
});

describe("runtimeLabelEntries", () => {
  it("returns sorted key/value pairs", () => {
    expect(
      runtimeLabelEntries(makeRuntime({ labels: { arch: "arm64", os: "linux" } })),
    ).toEqual([
      ["arch", "arm64"],
      ["os", "linux"],
    ]);
  });

  it("returns [] when labels are absent", () => {
    expect(runtimeLabelEntries(makeRuntime({}))).toEqual([]);
  });
});

describe("runtimeToolEntries", () => {
  it("maps string versions and `true` (version unknown) entries, sorted by name", () => {
    expect(
      runtimeToolEntries(
        makeRuntime({ capabilities: { tools: { docker: true, node: "22.4.0" } } }),
      ),
    ).toEqual([
      { name: "docker", version: null },
      { name: "node", version: "22.4.0" },
    ]);
  });

  it("returns [] when the capabilities document is absent", () => {
    expect(runtimeToolEntries(makeRuntime({}))).toEqual([]);
    expect(
      runtimeToolEntries(makeRuntime({ capabilities: { actions: ["test"] } })),
    ).toEqual([]);
  });
});

describe("runtimeActionEntries", () => {
  it("returns the sorted action list", () => {
    expect(
      runtimeActionEntries(
        makeRuntime({ capabilities: { actions: ["test", "code-edit"] } }),
      ),
    ).toEqual(["code-edit", "test"]);
  });

  it("drops non-string entries and returns [] when absent", () => {
    expect(
      runtimeActionEntries(
        makeRuntime({
          capabilities: { actions: ["test", 42] as unknown as string[] },
        }),
      ),
    ).toEqual(["test"]);
    expect(runtimeActionEntries(makeRuntime({}))).toEqual([]);
  });
});
