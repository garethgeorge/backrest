import { create } from "@bufbuild/protobuf";
import { act, renderHook, waitFor } from "@testing-library/react";
import React, { useEffect } from "react";
import { describe, expect, it, vi } from "vitest";
import {
  type StateEvent,
  StateEventSchema,
  StateTopic,
} from "../../gen/ts/v1/service_pb";
import { backrestService } from "../api/client";
import { AppProvider, useConfig } from "../app/provider";
import { makeEventStream } from "../test/mocks/client";
import { makeConfig } from "../test/proto";
import { createSyncedResource } from "./syncedResource";

const installStateEventsStream = () => {
  const stream = makeEventStream<StateEvent>();
  vi.mocked(backrestService.getStateEvents).mockImplementation((_req, opts) => {
    opts?.signal?.addEventListener("abort", () => stream.end(), { once: true });
    return stream.stream;
  });
  return stream;
};

describe("createSyncedResource & AppProvider config sync", () => {
  it("fetches once on mount, ignores empty keepalives, and refetches on matching topic invalidation", async () => {
    const stream = installStateEventsStream();
    let count = 0;
    const fetchFn = vi.fn(async () => `v${++count}`);
    const resource = createSyncedResource({
      topic: StateTopic.RUNTIME_STATE,
      initialValue: "init",
      fetch: fetchFn,
    });

    const { result, unmount } = renderHook(() => resource.useResource(true));
    await waitFor(() => expect(result.current.data).toBe("v1"));
    expect(fetchFn).toHaveBeenCalledTimes(1);

    // Keepalive and unrelated topic must not refetch.
    stream.emit(create(StateEventSchema, { invalidated: [] }));
    stream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.CONFIG] }),
    );
    await act(async () => {
      await Promise.resolve();
    });
    expect(fetchFn).toHaveBeenCalledTimes(1);

    // Matching topic invalidates and refetches.
    stream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.RUNTIME_STATE] }),
    );
    await waitFor(() => expect(result.current.data).toBe("v2"));
    expect(fetchFn).toHaveBeenCalledTimes(2);

    unmount();
    resource.reset();
  });

  it("queues a follow-up fetch if invalidated while a fetch is already in flight", async () => {
    const stream = installStateEventsStream();
    let resolveFirst!: (val: string) => void;
    let resolveSecond!: (val: string) => void;
    const fetchFn = vi
      .fn<() => Promise<string>>()
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveFirst = resolve;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveSecond = resolve;
          }),
      );

    const resource = createSyncedResource({
      topic: StateTopic.RUNTIME_STATE,
      initialValue: "init",
      fetch: fetchFn,
    });

    const { result, unmount } = renderHook(() => resource.useResource(true));
    await waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(1));

    // Invalidation arrives mid-flight.
    stream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.RUNTIME_STATE] }),
    );
    await act(async () => {
      await Promise.resolve();
    });
    expect(fetchFn).toHaveBeenCalledTimes(1);

    // Resolving the first fetch triggers the queued follow-up fetch.
    await act(async () => {
      resolveFirst("stale");
      await Promise.resolve();
    });
    await waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(2));

    await act(async () => {
      resolveSecond("fresh");
      await Promise.resolve();
    });
    await waitFor(() => expect(result.current.data).toBe("fresh"));

    unmount();
    resource.reset();
  });

  it("drops stale in-flight fetch responses when mutate commits newer data", async () => {
    installStateEventsStream();
    let resolveFetch!: (val: string) => void;
    const fetchFn = vi.fn<() => Promise<string>>(
      () =>
        new Promise((resolve) => {
          resolveFetch = resolve;
        }),
    );

    const resource = createSyncedResource({
      topic: StateTopic.RUNTIME_STATE,
      initialValue: "init",
      fetch: fetchFn,
    });

    const { result, unmount } = renderHook(() => resource.useResource(true));
    await waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(1));

    await act(async () => {
      await resource.mutate(async () => ({
        data: "mutated",
        result: "ok",
      }));
    });
    expect(result.current.data).toBe("mutated");

    // Earlier in-flight fetch now resolves with stale data and must be dropped.
    await act(async () => {
      resolveFetch("stale");
      await Promise.resolve();
    });
    expect(result.current.data).toBe("mutated");

    unmount();
    resource.reset();
  });

  it("clears state on idle when clearOnIdle is enabled", async () => {
    installStateEventsStream();
    const fetchFn = vi.fn(async () => ["item-1"]);
    const resource = createSyncedResource<string[]>({
      topic: StateTopic.PEER_STATES,
      initialValue: [],
      clearOnIdle: true,
      fetch: fetchFn,
    });

    const { result, rerender, unmount } = renderHook(
      ({ enabled }: { enabled: boolean }) => resource.useResource(enabled),
      { initialProps: { enabled: true } },
    );

    await waitFor(() => expect(result.current.data).toEqual(["item-1"]));
    expect(resource.getState().initialized).toBe(true);

    rerender({ enabled: false });
    await waitFor(() => expect(result.current.data).toEqual([]));
    expect(resource.getState().initialized).toBe(false);
    expect(resource.getState().data).toEqual([]);

    unmount();
    resource.reset();
  });

  it("updates AppProvider config on StateTopic.CONFIG and drops stale background fetches after setConfig", async () => {
    const stream = installStateEventsStream();
    const initialCfg = makeConfig({ modno: 1 });
    const reloadedCfg = makeConfig({ modno: 2, instance: "reloaded" });
    const localSavedCfg = makeConfig({ modno: 3, instance: "local-save" });

    let resolveStaleRefresh!: (val: ReturnType<typeof makeConfig>) => void;
    vi.mocked(backrestService.getConfig)
      .mockResolvedValueOnce(reloadedCfg)
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveStaleRefresh = resolve;
          }),
      );

    const Wrapper = ({ children }: { children: React.ReactNode }) =>
      React.createElement(AppProvider, null, children);

    const { result } = renderHook(
      () => {
        const [config, setConfig] = useConfig();
        useEffect(() => {
          setConfig(initialCfg);
        }, [setConfig]);
        return { config, setConfig };
      },
      { wrapper: Wrapper },
    );

    await waitFor(() => expect(result.current.config?.modno).toBe(1));

    // Server-side config change invalidates and updates context cleanly.
    stream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.CONFIG] }),
    );
    await waitFor(() =>
      expect(result.current.config?.instance).toBe("reloaded"),
    );

    // Start another background getConfig, then supersede it via local setConfig.
    stream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.CONFIG] }),
    );
    await waitFor(() =>
      expect(backrestService.getConfig).toHaveBeenCalledTimes(2),
    );

    act(() => {
      result.current.setConfig(localSavedCfg);
    });
    expect(result.current.config?.instance).toBe("local-save");

    await act(async () => {
      resolveStaleRefresh(makeConfig({ modno: 99, instance: "stale-bg" }));
      await Promise.resolve();
    });
    expect(result.current.config?.instance).toBe("local-save");
  });

  it("defers invalidations during mutate() and drains in finally", async () => {
    const stream = installStateEventsStream();
    let n = 0;
    const fetchFn = vi.fn(async () => `fetch-${++n}`);
    const resource = createSyncedResource({ topic: StateTopic.RUNTIME_STATE, initialValue: "init", fetch: fetchFn });
    const { result, unmount } = renderHook(() => resource.useResource(true));
    await waitFor(() => expect(result.current.data).toBe("fetch-1"));

    let resolveM!: (v: { data: string; result: string }) => void;
    const m1 = resource.mutate<string>(() => new Promise((r) => { resolveM = r; }));
    stream.emit(create(StateEventSchema, { invalidated: [StateTopic.RUNTIME_STATE] }));
    await act(async () => { await Promise.resolve(); });
    expect(fetchFn).toHaveBeenCalledTimes(1);
    await act(async () => { resolveM({ data: "mutated", result: "ok" }); await m1; });
    await waitFor(() => expect(result.current.data).toBe("fetch-2"));

    let rejectM!: (e: Error) => void;
    const m2 = resource.mutate(() => new Promise((_r, j) => { rejectM = j; }));
    stream.emit(create(StateEventSchema, { invalidated: [StateTopic.RUNTIME_STATE] }));
    await act(async () => { await Promise.resolve(); });
    expect(fetchFn).toHaveBeenCalledTimes(2);
    await act(async () => { rejectM(new Error("fail")); await expect(m2).rejects.toThrow("fail"); });
    await waitFor(() => expect(fetchFn).toHaveBeenCalledTimes(3));
    unmount();
    resource.reset();
  });
});
