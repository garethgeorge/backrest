import { create } from "@bufbuild/protobuf";
import { act, renderHook, waitFor } from "@testing-library/react";
import React, { useCallback, useMemo, useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Config } from "../../gen/ts/v1/config_pb";
import {
  type StateEvent,
  StateEventSchema,
  StateTopic,
} from "../../gen/ts/v1/service_pb";
import {
  ConnectionState,
  PeerState,
  PeerStateSchema,
} from "../../gen/ts/v1sync/syncservice_pb";
import { backrestService, syncStateService } from "../api/client";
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
  it("does not fetch or subscribe when no peers are configured", () => {
    const { Wrapper } = createWrapper(makeConfig());
    const { result } = renderHook(() => useSyncStates(), { wrapper: Wrapper });

    expect(result.current).toEqual([]);
    expect(syncStateService.getPeerSyncStatesStream).not.toHaveBeenCalled();
    expect(backrestService.getStateEvents).not.toHaveBeenCalled();
  });

  it("clears peer states when the last peer is deleted and never opens a subscribe stream", async () => {
    const stateStream = makeEventStream<StateEvent>();
    vi.mocked(backrestService.getStateEvents).mockImplementation(
      (_req, opts) => {
        opts?.signal?.addEventListener("abort", () => stateStream.end(), {
          once: true,
        });
        return stateStream.stream;
      },
    );

    let snapshotStates: PeerState[] = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
    ];
    vi.mocked(syncStateService.getPeerSyncStatesStream).mockImplementation(
      () => {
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

    // Initial mount fetches once via subscribe: false and opens shared getStateEvents stream.
    await waitFor(() => expect(result.current).toHaveLength(1));
    expect(result.current[0].peerKeyid).toBe("key-1");
    expect(syncStateService.getPeerSyncStatesStream).toHaveBeenCalledTimes(1);
    expect(syncStateService.getPeerSyncStatesStream).toHaveBeenCalledWith({
      subscribe: false,
    });
    expect(backrestService.getStateEvents).toHaveBeenCalledTimes(1);

    // Delete the last peer -> clears immediately.
    setConfig(
      makeConfig({ multihost: { authorizedClients: [], knownHosts: [] } }),
    );
    await waitFor(() => expect(result.current).toEqual([]));

    // Re-adding a peer later starts cleanly without stale entries from before deletion.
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

  it("reloads peer states on config changes and StateTopic.PEER_STATES invalidation", async () => {
    const stateStream = makeEventStream<StateEvent>();
    vi.mocked(backrestService.getStateEvents).mockImplementation(
      (_req, opts) => {
        opts?.signal?.addEventListener("abort", () => stateStream.end(), {
          once: true,
        });
        return stateStream.stream;
      },
    );

    let snapshotStates: PeerState[] = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
    ];
    vi.mocked(syncStateService.getPeerSyncStatesStream).mockImplementation(
      () => {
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

    // Add peer-2 while peer-1 remains: triggers snapshot reload without tearing down getStateEvents.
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

    // No subscribe: true stream is ever opened for peer states; shared getStateEvents stays single-stream.
    const subscribeCalls = vi
      .mocked(syncStateService.getPeerSyncStatesStream)
      .mock.calls.filter(([req]) => req?.subscribe === true);
    expect(subscribeCalls).toHaveLength(0);
    expect(backrestService.getStateEvents).toHaveBeenCalledTimes(1);

    // Delete peer-2 and re-pair with a new keyid while peer-1 remains.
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

    // Server StateTopic.PEER_STATES invalidation triggers refetch and reflects updated peer state.
    snapshotStates = [
      makePeerState("key-1", "peer-1", ConnectionState.CONNECTED),
      makePeerState("key-2-repaired", "peer-2", ConnectionState.CONNECTED),
    ];
    stateStream.emit(
      create(StateEventSchema, { invalidated: [StateTopic.PEER_STATES] }),
    );

    await waitFor(() => {
      const repaired = result.current.find(
        (s) => s.peerKeyid === "key-2-repaired",
      );
      expect(repaired?.state).toBe(ConnectionState.CONNECTED);
    });
  });
});
