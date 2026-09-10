// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { AgentRuntime } from "../types";
import { parseWithFallback } from "./schema";
import { AgentRuntimeListSchema, AgentRuntimeSchema, EMPTY_AGENT_RUNTIME } from "./schemas";

// parseWithFallback anchors its return type to the fallback's type, so the
// empty-list fallback needs the explicit shape rather than a `never[]`.
const EMPTY_LIST: AgentRuntime[] = [];

const baseRuntime = {
  id: "11111111-1111-1111-1111-111111111111",
  workspace_id: "ws-1",
  daemon_id: "daemon-1",
  name: "Claude (dev.local)",
  runtime_mode: "local",
  provider: "claude",
  launch_header: "",
  status: "online",
  device_info: "dev.local · claude 1.0.0",
  metadata: { cli_version: "0.3.0" },
  owner_id: "user-1",
  visibility: "private",
  last_seen_at: "2026-05-17T11:59:50Z",
  created_at: "2026-05-17T11:00:00Z",
  updated_at: "2026-05-17T11:00:00Z",
};

const w9Runtime = {
  ...baseRuntime,
  pool: "gpu",
  labels: { os: "linux", arch: "arm64" },
  capabilities: {
    tools: { node: "22.4.0", docker: true },
    actions: ["code-edit", "test"],
  },
  max_concurrency: 4,
  current_occupancy: 2,
};

const ENDPOINT = { endpoint: "GET /api/runtimes" };

describe("AgentRuntimeListSchema (W9 pool fields)", () => {
  it("parses a well-formed W9 response and keeps the pool fields", () => {
    const parsed = parseWithFallback([w9Runtime], AgentRuntimeListSchema, EMPTY_LIST, ENDPOINT);
    expect(parsed).toHaveLength(1);
    expect(parsed[0]).toMatchObject({
      pool: "gpu",
      labels: { os: "linux", arch: "arm64" },
      max_concurrency: 4,
      current_occupancy: 2,
    });
    expect(parsed[0]?.capabilities).toEqual({
      tools: { node: "22.4.0", docker: true },
      actions: ["code-edit", "test"],
    });
  });

  it("parses a pre-W9 response (no pool fields at all)", () => {
    // Backward compatibility is the whole point of the optional fields: an
    // installed client must keep rendering the runtime list against an older
    // backend that never sent pool/labels/capabilities/occupancy.
    const parsed = parseWithFallback([baseRuntime], AgentRuntimeListSchema, EMPTY_LIST, ENDPOINT);
    expect(parsed).toHaveLength(1);
    expect(parsed[0]?.id).toBe(baseRuntime.id);
    expect(parsed[0]?.pool).toBeUndefined();
    expect(parsed[0]?.labels).toBeUndefined();
    expect(parsed[0]?.capabilities).toBeUndefined();
    expect(parsed[0]?.max_concurrency).toBeUndefined();
    expect(parsed[0]?.current_occupancy).toBeUndefined();
  });

  it("treats a null current_occupancy as unknown rather than failing the row", () => {
    const parsed = parseWithFallback(
      [{ ...baseRuntime, current_occupancy: null }],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]?.current_occupancy).toBeNull();
  });

  it("degrades a wrong-typed pool field to absent instead of failing the row", () => {
    const parsed = parseWithFallback(
      [{ ...baseRuntime, pool: 42 }],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    // `.catch(undefined)` on the additive field: the runtime still renders,
    // grouping falls back to "default".
    expect(parsed[0]?.id).toBe(baseRuntime.id);
    expect(parsed[0]?.pool).toBeUndefined();
  });

  it("degrades wrong-typed labels / capabilities / max_concurrency independently", () => {
    const parsed = parseWithFallback(
      [
        {
          ...baseRuntime,
          labels: ["not", "an", "object"],
          capabilities: "nope",
          max_concurrency: "4",
          current_occupancy: "2",
        },
      ],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]?.id).toBe(baseRuntime.id);
    expect(parsed[0]?.labels).toBeUndefined();
    expect(parsed[0]?.capabilities).toBeUndefined();
    expect(parsed[0]?.max_concurrency).toBeUndefined();
    expect(parsed[0]?.current_occupancy).toBeUndefined();
  });

  it("collapses malformed capabilities.tools / actions to empty documents", () => {
    const parsed = parseWithFallback(
      [
        {
          ...baseRuntime,
          capabilities: { tools: "nope", actions: [1, 2] },
        },
      ],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]?.capabilities).toEqual({ tools: {}, actions: [] });
  });

  it("falls back to the empty list when the body is not an array", () => {
    expect(
      parseWithFallback({ runtimes: [] }, AgentRuntimeListSchema, EMPTY_LIST, ENDPOINT),
    ).toEqual([]);
    expect(parseWithFallback(null, AgentRuntimeListSchema, EMPTY_LIST, ENDPOINT)).toEqual(
      [],
    );
    expect(parseWithFallback("oops", AgentRuntimeListSchema, EMPTY_LIST, ENDPOINT)).toEqual(
      [],
    );
  });

  it("falls back to the empty list when a row drops the required id", () => {
    // `id` is the one field every consumer keys off; a row without it is
    // unusable, so the whole response degrades rather than rendering a
    // keyless row.
    expect(
      parseWithFallback(
        [{ ...baseRuntime, id: 42 }],
        AgentRuntimeListSchema,
        EMPTY_LIST,
        ENDPOINT,
      ),
    ).toEqual([]);
  });

  it("parses the W11 runtime_kind / business_labels fields", () => {
    const parsed = parseWithFallback(
      [
        {
          ...baseRuntime,
          runtime_kind: "cli",
          business_labels: { team: "payments", env: "prod" },
        },
      ],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]?.runtime_kind).toBe("cli");
    expect(parsed[0]?.business_labels).toEqual({ team: "payments", env: "prod" });
  });

  it("degrades wrong-typed W11 fields independently instead of failing the row", () => {
    const parsed = parseWithFallback(
      [
        {
          ...baseRuntime,
          runtime_kind: 42,
          business_labels: ["not", "an", "object"],
        },
      ],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    // `.catch(undefined)` per additive field: the runtime still renders and
    // the kind falls back to "cli" in the UI layer.
    expect(parsed[0]?.id).toBe(baseRuntime.id);
    expect(parsed[0]?.runtime_kind).toBeUndefined();
    expect(parsed[0]?.business_labels).toBeUndefined();
  });

  it("keeps an unknown future runtime_kind (server-driven enum survives the schema)", () => {
    const parsed = parseWithFallback(
      [{ ...baseRuntime, runtime_kind: "future_kind" }],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]?.runtime_kind).toBe("future_kind");
  });

  it("keeps unknown future fields via .loose()", () => {
    const parsed = parseWithFallback(
      [{ ...w9Runtime, future_field: true }],
      AgentRuntimeListSchema,
      EMPTY_LIST,
      ENDPOINT,
    );
    expect(parsed[0]).toMatchObject({ future_field: true } as Record<string, unknown>);
  });
});

describe("AgentRuntimeSchema (single-runtime drain/undrain responses)", () => {
  const SINGLE = { endpoint: "POST /api/runtimes/:id/drain" };

  it("parses a draining runtime", () => {
    const parsed = parseWithFallback(
      { ...w9Runtime, status: "draining" },
      AgentRuntimeSchema,
      EMPTY_AGENT_RUNTIME,
      SINGLE,
    );
    expect(parsed.status).toBe("draining");
    expect(parsed.pool).toBe("gpu");
  });

  it("returns the fallback for a malformed single-runtime body", () => {
    expect(
      parseWithFallback(null, AgentRuntimeSchema, EMPTY_AGENT_RUNTIME, SINGLE),
    ).toBe(EMPTY_AGENT_RUNTIME);
    expect(
      parseWithFallback({ id: 1 }, AgentRuntimeSchema, EMPTY_AGENT_RUNTIME, SINGLE),
    ).toBe(EMPTY_AGENT_RUNTIME);
  });
});
