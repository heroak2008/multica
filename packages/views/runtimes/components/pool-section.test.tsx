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
const mockUpdateBusinessLabels = vi.hoisted(() => vi.fn());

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
  useUpdateRuntimeBusinessLabels: () => ({
    mutate: (
      args: { runtimeId: string; businessLabels: Record<string, string> },
      opts?: { onSuccess?: () => void; onError?: () => void },
    ) => {
      mockUpdateBusinessLabels(args.runtimeId, args.businessLabels);
      opts?.onSuccess?.();
    },
    isPending: false,
  }),
  useUpdateRuntime: () => ({ mutate: vi.fn(), isPending: false }),
  useDeleteRuntime: () => ({ mutate: vi.fn(), isPending: false, mutateAsync: vi.fn() }),
  useArchiveAgentsAndDeleteRuntime: () => ({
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
  { canEdit = true }: { canEdit?: boolean } = {},
) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={qc}>
        <PoolSection runtime={runtime} wsId="ws-1" canEdit={canEdit} />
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
      canEdit: false,
    });
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(screen.getByText("gpu")).toBeInTheDocument();
  });
});

describe("PoolSection W11 (kind badge + two label layers)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("shows the machine attributes as read-only and the business attributes as chips", () => {
    renderPoolSection(
      makeRuntime({
        labels: { os: "linux" },
        business_labels: { team: "payments", env: "prod" },
      }),
    );
    // Two distinct groups with their own headings; the machine layer carries
    // the daemon read-only badge.
    expect(screen.getByText("Machine attributes")).toBeInTheDocument();
    expect(screen.getByText("Daemon")).toBeInTheDocument();
    expect(screen.getByText("Business attributes")).toBeInTheDocument();
    expect(screen.getByText("team=payments")).toBeInTheDocument();
    expect(screen.getByText("env=prod")).toBeInTheDocument();
  });

  it("renders the runtime kind badge for each known kind and verbatim for an unknown one", () => {
    const { unmount } = renderPoolSection(makeRuntime({ runtime_kind: "cli" }));
    expect(screen.getByText("CLI")).toBeInTheDocument();
    unmount();

    const second = renderPoolSection(makeRuntime({ runtime_kind: "server" }));
    expect(screen.getByText("Server")).toBeInTheDocument();
    second.unmount();

    const third = renderPoolSection(makeRuntime({ runtime_kind: "rest_agent" }));
    expect(screen.getByText("REST Agent")).toBeInTheDocument();
    third.unmount();

    // Default branch: a server-driven enum value this client predates must
    // render verbatim rather than being dropped or crashing the switch.
    renderPoolSection(makeRuntime({ runtime_kind: "future_kind" }));
    expect(screen.getByText("future_kind")).toBeInTheDocument();
  });

  it("normalizes a missing runtime_kind to the CLI badge", () => {
    renderPoolSection(makeRuntime({}));
    expect(screen.getByText("CLI")).toBeInTheDocument();
  });

  it("offers an add entry on empty business attributes and saves through the mutation", () => {
    renderPoolSection(makeRuntime({}));
    fireEvent.click(screen.getByText("Add business attributes"));

    // Edit mode starts with zero rows for an empty layer; add one and fill it.
    fireEvent.click(screen.getByRole("button", { name: "Add row" }));
    fireEvent.change(screen.getByPlaceholderText("key"), {
      target: { value: " team " },
    });
    fireEvent.change(screen.getByPlaceholderText("value"), {
      target: { value: "payments" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    // The save trims keys/values and PATCHes the whole document.
    expect(mockUpdateBusinessLabels).toHaveBeenCalledWith("rt-1", {
      team: "payments",
    });
  });

  it("prefills the editor from existing attributes and supports clearing to an empty map", () => {
    renderPoolSection(makeRuntime({ business_labels: { team: "payments" } }));
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));

    expect(screen.getByDisplayValue("team")).toBeInTheDocument();
    expect(screen.getByDisplayValue("payments")).toBeInTheDocument();

    // Removing the only row and saving clears the layer (empty object).
    fireEvent.click(screen.getByRole("button", { name: "Remove row" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(mockUpdateBusinessLabels).toHaveBeenCalledWith("rt-1", {});
  });

  it("hides the edit affordances for callers who cannot edit", () => {
    renderPoolSection(makeRuntime({ business_labels: { team: "payments" } }), {
      canEdit: false,
    });
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
    expect(screen.queryByText("Add business attributes")).not.toBeInTheDocument();
    // The values themselves stay visible — read-only metadata.
    expect(screen.getByText("team=payments")).toBeInTheDocument();
  });

  it("shows the plain empty-state copy (no add entry) for read-only viewers", () => {
    renderPoolSection(makeRuntime({}), { canEdit: false });
    expect(screen.getByText("No business attributes")).toBeInTheDocument();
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
