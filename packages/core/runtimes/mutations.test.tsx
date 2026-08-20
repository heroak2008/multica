/**
 * @vitest-environment jsdom
 *
 * W9 drain/undrain mutation hooks. The behavioral contract under test:
 * the mutation hits the right endpoint and the settled handler invalidates
 * the workspace's runtime queries (list + machine grouping recompute).
 */
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";

const mockDrain = vi.hoisted(() => vi.fn());
const mockUndrain = vi.hoisted(() => vi.fn());

vi.mock("../api", () => ({
  api: {
    drainRuntime: (...args: unknown[]) => mockDrain(...args),
    undrainRuntime: (...args: unknown[]) => mockUndrain(...args),
  },
}));

import { useDrainRuntime, useUndrainRuntime } from "./mutations";
import { runtimeKeys } from "./queries";

function createWrapper(qc: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
  };
}

describe("useDrainRuntime / useUndrainRuntime", () => {
  let qc: QueryClient;
  let invalidateSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    invalidateSpy = vi.spyOn(qc, "invalidateQueries");
    mockDrain.mockReset();
    mockUndrain.mockReset();
  });

  afterEach(() => {
    qc.clear();
    vi.clearAllMocks();
  });

  it("drains the runtime and invalidates the workspace runtime queries", async () => {
    mockDrain.mockResolvedValue({ id: "rt-1", status: "draining" });
    const { result } = renderHook(() => useDrainRuntime("ws-1"), {
      wrapper: createWrapper(qc),
    });

    await act(async () => {
      await result.current.mutateAsync("rt-1");
    });

    expect(mockDrain).toHaveBeenCalledWith("rt-1");
    expect(mockUndrain).not.toHaveBeenCalled();
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: runtimeKeys.all("ws-1"),
    });
  });

  it("undrains the runtime and invalidates the workspace runtime queries", async () => {
    mockUndrain.mockResolvedValue({ id: "rt-1", status: "online" });
    const { result } = renderHook(() => useUndrainRuntime("ws-1"), {
      wrapper: createWrapper(qc),
    });

    await act(async () => {
      await result.current.mutateAsync("rt-1");
    });

    expect(mockUndrain).toHaveBeenCalledWith("rt-1");
    expect(mockDrain).not.toHaveBeenCalled();
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: runtimeKeys.all("ws-1"),
    });
  });

  it("still invalidates when the mutation rejects, so the UI resyncs with the server", async () => {
    mockDrain.mockRejectedValue(new Error("403"));
    const { result } = renderHook(() => useDrainRuntime("ws-1"), {
      wrapper: createWrapper(qc),
    });

    await expect(
      act(async () => {
        await result.current.mutateAsync("rt-1");
      }),
    ).rejects.toThrow("403");

    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: runtimeKeys.all("ws-1"),
      }),
    );
  });
});
