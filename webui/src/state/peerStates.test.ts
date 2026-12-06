import { create } from "@bufbuild/protobuf";
import { act, renderHook, waitFor } from "@testing-library/react";
import React, { useCallback, useMemo, useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Config } from "../../gen/ts/v1/config_pb";
import {
  ConnectionState,
  PeerState,
  PeerStateSchema,
} from "../../gen/ts/v1sync/syncservice_pb";
import { syncStateService } from "../api/client";
import { ConfigContext } from "../app/provider";
import { makeEventStream } from "../test/mocks/client";
import { makeConfig } from "../test/proto";
import { useSyncStates } from "./peerStates";

const makePeerState = (
  peerKeyid: string,
  peerInstanceId: string,
  state = ConnectionState.CONNECTED,
): PeerState =>
  create(PeerStateSchema, {
    peerKeyid,
    peerInstanceId,
    state,
  });

const createWrapper = (initialConfig: Config | null) => {
  let updateConfig!: (c: Config | null) => void;
  const Wrapper = ({ children }: { children: React.ReactNode }) => {
    const [config, setConfigState] = useState<Config | null>(initialConfig);
    updateConfig = setConfigState;
    const setConfig = useCallback((c: Config) => setConfigState(c), []);
    const value = useMemo<[Config | null, (c: Config) => void]>(
      () => [config, setConfig],
      [config, setConfig],
    );
    return React.createElement(ConfigContext.Provider, { value }, children);
  };
  return {
    Wrapper,
    setConfig: (c: Config | null) => act(() => updateConfig(c)),
  };
};

describe("useSyncStates", () => {
  it("does not open a stream when no peers are configured", () => {
    const { Wrapper } = createWrapper(makeConfig());
    const { result } = renderHook(() => useSyncStates(), { wrapper: Wrapper });

    expect(result.current).toEqual([]);
    expect(syncStateService.getPeerSyncStatesStream).not.toHaveBeenCalled();
  });

  it("clears peer states and pending notifications when the last peer is deleted", async () => {
    let liveStream = makeEventStream<PeerState>();
    let snapshotStates: PeerState[] = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
    ];

    vi.mocked(syncStateService.getPeerSyncStatesStream).mockImplementation(
      (req: any, opts?: any) => {
        if (req?.subscribe) {
          opts?.signal?.addEventListener("abort", () => liveStream.end(), {
            once: true,
          });
          return liveStream.stream;
        }
        const snap = snapshotStates;
        return (async function* () {
          for (const s of snap) yield s;
        })();
      },
    );

    const cfgWithPeer = makeConfig({
      multihost: {
        authorizedClients: [{ keyid: "key-1", instanceId: "peer-1" }],
      },
    });
    const { Wrapper, setConfig } = createWrapper(cfgWithPeer);
    const { result } = renderHook(() => useSyncStates(), { wrapper: Wrapper });

    // Initial mount reloads once (no double-fetch) and opens subscribe stream.
    await waitFor(() => expect(result.current).toHaveLength(1));
    expect(result.current[0].peerKeyid).toBe("key-1");
    expect(syncStateService.getPeerSyncStatesStream).toHaveBeenCalledTimes(2);

    // Emit a live delta so a debounced notifyTimeout is pending, then delete the last peer.
    liveStream.emit(
      makePeerState("key-1", "peer-1", ConnectionState.ERROR_AUTH),
    );
    setConfig(
      makeConfig({ multihost: { authorizedClients: [], knownHosts: [] } }),
    );

    await waitFor(() => expect(result.current).toEqual([]));

    // Wait past the 100ms debounce to confirm cancelled notifyTimeout does not re-populate stale state.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 150));
    });
    expect(result.current).toEqual([]);

    // Re-adding a peer later starts cleanly without stale entries from before deletion.
    liveStream = makeEventStream<PeerState>();
    snapshotStates = [
      makePeerState("key-2", "peer-2", ConnectionState.CONNECTED),
    ];
    setConfig(
      makeConfig({
        multihost: {
          authorizedClients: [{ keyid: "key-2", instanceId: "peer-2" }],
        },
      }),
    );

    await waitFor(() => expect(result.current).toHaveLength(1));
    expect(result.current[0].peerKeyid).toBe("key-2");
  });

  it("reloads peer states when peers are added, deleted, or re-paired while enabled stays true", async () => {
    const liveStream = makeEventStream<PeerState>();
    let snapshotStates: PeerState[] = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
    ];

    vi.mocked(syncStateService.getPeerSyncStatesStream).mockImplementation(
      (req: any, opts?: any) => {
        if (req?.subscribe) {
          opts?.signal?.addEventListener("abort", () => liveStream.end(), {
            once: true,
          });
          return liveStream.stream;
        }
        const snap = snapshotStates;
        return (async function* () {
          for (const s of snap) yield s;
        })();
      },
    );

    const { Wrapper, setConfig } = createWrapper(
      makeConfig({
        multihost: {
          authorizedClients: [{ keyid: "key-1", instanceId: "peer-1" }],
        },
      }),
    );
    const { result } = renderHook(() => useSyncStates(), { wrapper: Wrapper });

    await waitFor(() => expect(result.current).toHaveLength(1));

    // Add peer-2 while peer-1 remains (enabled stays true): triggers snapshot reload without tearing down subscribe stream.
    snapshotStates = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
      makePeerState("key-2", "peer-2", ConnectionState.DISCONNECTED),
    ];
    setConfig(
      makeConfig({
        multihost: {
          authorizedClients: [{ keyid: "key-1", instanceId: "peer-1" }],
          knownHosts: [
            {
              keyid: "key-2",
              instanceId: "peer-2",
              instanceUrl: "https://peer-2:9898",
            },
          ],
        },
      }),
    );

    await waitFor(() => expect(result.current).toHaveLength(2));
    expect(result.current.map((s) => s.peerKeyid).sort()).toEqual([
      "key-1",
      "key-2",
    ]);

    // Subscribe stream was opened only once across the peer config change.
    const subscribeCalls = vi
      .mocked(syncStateService.getPeerSyncStatesStream)
      .mock.calls.filter(([req]) => req?.subscribe === true);
    expect(subscribeCalls).toHaveLength(1);

    // Delete peer-2 and re-pair with a new keyid while peer-1 remains; live stream updates reflect re-paired peer.
    snapshotStates = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
      makePeerState("key-2-repaired", "peer-2", ConnectionState.DISCONNECTED),
    ];
    setConfig(
      makeConfig({
        multihost: {
          authorizedClients: [{ keyid: "key-1", instanceId: "peer-1" }],
          knownHosts: [
            {
              keyid: "key-2-repaired",
              instanceId: "peer-2",
              instanceUrl: "https://peer-2:9898",
            },
          ],
        },
      }),
    );

    await waitFor(() =>
      expect(result.current.some((s) => s.peerKeyid === "key-2-repaired")).toBe(
        true,
      ),
    );
    expect(result.current.some((s) => s.peerKeyid === "key-2")).toBe(false);

    // Streamed status delta updates the re-paired peer's live state.
    liveStream.emit(
      makePeerState("key-2-repaired", "peer-2", ConnectionState.CONNECTED),
    );

    await waitFor(() => {
      const repaired = result.current.find(
        (s) => s.peerKeyid === "key-2-repaired",
      );
      expect(repaired?.state).toBe(ConnectionState.CONNECTED);
    });
  });
});
