import { describe, expect, it } from "vitest";
import type { Agent, AgentRuntime, AgentTask } from "@multica/core/types";
import { buildWorkloadIndex, runtimeOccupancySuffix } from "./runtime-list";

function makeAgent(overrides: Partial<Agent> = {}): Agent {
  return {
    id: "agent-1",
    workspace_id: "ws-1",
    runtime_id: "runtime-1",
    name: "Agent",
    description: "",
    instructions: "",
    avatar_url: null,
    runtime_mode: "local",
    runtime_config: {},
    custom_args: [],
    visibility: "private",
    permission_mode: "private",
    invocation_targets: [],
    status: "idle",
    max_concurrent_tasks: 1,
    model: "gpt-5.4",
    owner_id: "user-1",
    skills: [],
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    archived_at: null,
    archived_by: null,
    ...overrides,
  };
}

function makeTask(overrides: Partial<AgentTask> = {}): AgentTask {
  return {
    id: "task-1",
    agent_id: "agent-1",
    issue_id: "issue-1",
    status: "running",
    priority: 1,
    dispatched_at: null,
    started_at: null,
    completed_at: null,
    result: null,
    error: null,
    created_at: "2026-01-01T00:00:00Z",
    runtime_id: "runtime-1",
    attempt: 1,
    ...overrides,
  };
}

describe("buildWorkloadIndex", () => {
  it("excludes archived agents from runtime agent counts and workload", () => {
    const activeAgent = makeAgent({ id: "active-agent" });
    const archivedAgent = makeAgent({
      id: "archived-agent",
      archived_at: "2026-01-02T00:00:00Z",
    });

    const tasks = [
      makeTask({ id: "active-task", agent_id: activeAgent.id, status: "running" }),
      makeTask({ id: "archived-task", agent_id: archivedAgent.id, status: "queued" }),
    ];

    const workload = buildWorkloadIndex([activeAgent, archivedAgent], tasks).get("runtime-1");

    expect(workload).toEqual({
      agentIds: [activeAgent.id],
      runningCount: 1,
      queuedCount: 0,
    });
  });
});

// W9 occupancy suffix — the canonical matrix lives here (pure function);
// the mounted HealthCell test keeps only the wiring happy path.
describe("runtimeOccupancySuffix", () => {
  const fmt = {
    slots: (v: { current: number; max: number }) => `${v.current}/${v.max}`,
    slotsNoCeiling: (v: { current: number }) => `${v.current}`,
  };

  function makeRuntime(overrides: Partial<AgentRuntime> = {}): AgentRuntime {
    return {
      id: "runtime-1",
      workspace_id: "ws-1",
      daemon_id: null,
      name: "Claude (dev.local)",
      runtime_mode: "local",
      provider: "claude",
      launch_header: "",
      status: "online",
      device_info: "",
      metadata: {},
      owner_id: null,
      visibility: "private",
      last_seen_at: null,
      created_at: "",
      updated_at: "",
      ...overrides,
    };
  }

  it("renders current/max slots when the backend reported both", () => {
    expect(
      runtimeOccupancySuffix(
        makeRuntime({ current_occupancy: 2, max_concurrency: 4 }),
        fmt,
      ),
    ).toBe("2/4");
  });

  it("renders the bare count when the ceiling is unknown", () => {
    expect(
      runtimeOccupancySuffix(makeRuntime({ current_occupancy: 3 }), fmt),
    ).toBe("3");
  });

  it("stays silent for an idle runtime with a known ceiling", () => {
    expect(
      runtimeOccupancySuffix(
        makeRuntime({ current_occupancy: 0, max_concurrency: 4 }),
        fmt,
      ),
    ).toBeNull();
  });

  it("renders nothing when the backend reported no occupancy at all", () => {
    // Pre-W9 backend / owner=me read: null must not become "0/0".
    expect(
      runtimeOccupancySuffix(
        makeRuntime({ current_occupancy: null, max_concurrency: 4 }),
        fmt,
      ),
    ).toBeNull();
  });
});
