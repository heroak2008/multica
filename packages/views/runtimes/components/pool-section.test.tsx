// @vitest-environment jsdom

import { describe, it, expect, vi, beforeEach } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import type { AgentRuntime } from "@multica/core/types";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../../locales/en/common.json";
import enRuntimes from "../../locales/en/runtimes.json";

const TEST_RESOURCES = {
  en: { common: enCommon, runtimes: enRuntimes },
};

const mockDrain = vi.hoisted(() => vi.fn());
const mockUndrain = vi.hoisted(() => vi.fn());

vi.mock("@multica/core/runtimes/mutations", () => ({
  useDrainRuntime: () => ({
    mutate: (id: string, opts?: { onError?: () => void }) => {
      mockDrain(id);
      opts?.onError?.();
    },
    isPending: false,
  }),
  useUndrainRuntime: () => ({
    mutate: (id: string, opts?: { onError?: () => void }) => {
      mockUndrain(id);
      opts?.onError?.();
    },
    isPending: false,
  }),
  useUpdateRuntime: () => ({ mutate: vi.fn(), isPending: false }),
  useDeleteRuntime: () => ({ mutate: vi.fn(), isPending: false, mutateAsync: vi.fn() }),
  useUnbindAgentsAndDeleteRuntime: () => ({
    mutate: vi.fn(),
    isPending: false,
    mutateAsync: vi.fn(),
  }),
}));

vi.mock("sonner", () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}));

import { PoolSection } from "./pool-section";
import { PoolBadge } from "./pool-badge";

function makeRuntime(overrides: Partial<AgentRuntime> = {}): AgentRuntime {
  return {
    id: "rt-1",
    workspace_id: "ws-1",
    daemon_id: null,
    name: "Local Runtime",
    runtime_mode: "local",
    provider: "claude",
    launch_header: "",
    status: "online",
    device_info: "host.local",
    metadata: {},
    owner_id: "user-me",
    visibility: "private",
    last_seen_at: "2026-04-27T11:59:50Z",
    created_at: "2026-04-01T00:00:00Z",
    updated_at: "2026-04-01T00:00:00Z",
    ...overrides,
  };
}

function renderPoolSection(
  runtime: AgentRuntime,
  { canDrain = true }: { canDrain?: boolean } = {},
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={qc}>
        <PoolSection runtime={runtime} wsId="ws-1" canDrain={canDrain} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

describe("PoolSection (W9)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("renders the pool name, labels, tools with versions, actions and occupancy", () => {
    renderPoolSection(
      makeRuntime({
        pool: "gpu",
        labels: { arch: "arm64", os: "linux" },
        capabilities: {
          tools: { docker: true, node: "22.4.0" },
          actions: ["test", "code-edit"],
        },
        max_concurrency: 4,
        current_occupancy: 2,
      }),
    );

    expect(screen.getByText("gpu")).toBeInTheDocument();
    expect(screen.getByText("arch")).toBeInTheDocument();
    expect(screen.getByText("arm64")).toBeInTheDocument();
    expect(screen.getByText("os")).toBeInTheDocument();
    expect(screen.getByText("linux")).toBeInTheDocument();
    expect(screen.getByText("node")).toBeInTheDocument();
    expect(screen.getByText("22.4.0")).toBeInTheDocument();
    expect(screen.getByText("docker")).toBeInTheDocument();
    expect(screen.getByText("installed")).toBeInTheDocument();
    expect(screen.getByText("code-edit")).toBeInTheDocument();
    expect(screen.getByText("test")).toBeInTheDocument();
    expect(screen.getByText("2 / 4 in flight")).toBeInTheDocument();
  });

  it("normalizes a missing pool to the default label", () => {
    renderPoolSection(makeRuntime({}));
    expect(screen.getByText("default")).toBeInTheDocument();
    // The implicit baseline pool earns the "Default" chip; a named pool
    // (rendered verbatim) must not be mislabeled as the default one.
    expect(screen.getByText("Default")).toBeInTheDocument();
  });

  it("does not badge a named pool as the default one", () => {
    renderPoolSection(makeRuntime({ pool: "gpu" }));
    expect(screen.getByText("gpu")).toBeInTheDocument();
    expect(screen.queryByText("Default")).not.toBeInTheDocument();
  });

  it("renders empty-state copy when the daemon advertised nothing", () => {
    renderPoolSection(makeRuntime({ pool: "gpu" }));
    expect(
      screen.getByText("No scheduling labels advertised"),
    ).toBeInTheDocument();
    expect(screen.getByText("No tools advertised")).toBeInTheDocument();
    expect(screen.getByText("No actions advertised")).toBeInTheDocument();
  });

  it("reports unknown occupancy instead of pretending zero is known", () => {
    renderPoolSection(
      makeRuntime({ pool: "gpu", max_concurrency: 4, current_occupancy: null }),
    );
    expect(screen.getByText("In-flight count unavailable")).toBeInTheDocument();
  });

  it("shows the current count with an unknown ceiling when max_concurrency is unset", () => {
    renderPoolSection(
      makeRuntime({ pool: "gpu", current_occupancy: 3 }),
    );
    expect(
      screen.getByText("3 in flight · ceiling unknown"),
    ).toBeInTheDocument();
  });

  it("offers Drain on an online runtime and calls the drain mutation", () => {
    renderPoolSection(makeRuntime({ status: "online" }));
    const button = screen.getByRole("button", { name: "Drain" });
    fireEvent.click(button);
    // The mock's mutate forwards only the runtime id, so assert on that and
    // on the undrain hook staying untouched — the second mutate argument is
    // the callbacks bag, which belongs to React Query, not to the contract.
    expect(mockDrain).toHaveBeenCalledWith("rt-1");
    expect(mockUndrain).not.toHaveBeenCalled();
  });

  it("offers Undrain on a draining runtime and calls the undrain mutation", () => {
    renderPoolSection(makeRuntime({ status: "draining" }));
    const button = screen.getByRole("button", { name: "Undrain" });
    // ByRole's string `name` matcher is exact, so "Drain" cannot hit the
    // Undrain button — this pins the toggle actually flipped.
    expect(
      screen.queryByRole("button", { name: "Drain" }),
    ).not.toBeInTheDocument();
    fireEvent.click(button);
    expect(mockUndrain).toHaveBeenCalledWith("rt-1");
    expect(mockDrain).not.toHaveBeenCalled();
  });

  it("hides the drain affordance entirely for callers who cannot edit", () => {
    // Mirrors the server's canEditRuntime gate: owner or workspace
    // admin only. A plain member sees read-only scheduling metadata.
    renderPoolSection(makeRuntime({ pool: "gpu", status: "online" }), {
      canDrain: false,
    });
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.getByText("gpu")).toBeInTheDocument();
  });
});

describe("PoolBadge (W9)", () => {
  function renderBadge(pool: string | undefined, showDefault = false) {
    return render(
      <I18nProvider locale="en" resources={TEST_RESOURCES}>
        <PoolBadge pool={pool} showDefault={showDefault} />
      </I18nProvider>,
    );
  }

  it("renders a named pool", () => {
    renderBadge("gpu");
    expect(screen.getByText("gpu")).toBeInTheDocument();
  });

  it("stays hidden for the default pool unless explicitly requested", () => {
    const { container } = renderBadge(undefined);
    expect(container).toBeEmptyDOMElement();

    renderBadge("default", true);
    expect(screen.getByText("Default")).toBeInTheDocument();
  });
});
