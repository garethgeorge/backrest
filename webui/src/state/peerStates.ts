import { useEffect, useRef } from "react";
import { Config, Repo_Engine } from "../../gen/ts/v1/config_pb";
import { StateTopic } from "../../gen/ts/v1/service_pb";
import { PeerState } from "../../gen/ts/v1sync/syncservice_pb";
import { syncStateService } from "../api/client";
import { useConfig } from "../app/provider";
import { createSyncedResource } from "./syncedResource";

// Type intersection to combine properties from Repo and RepoMetadata
export interface RepoProps {
  id: string;
  guid: string;
  engine?: Repo_Engine;
  description?: string;
}

const peerStatesResource = createSyncedResource<PeerState[]>({
  topic: StateTopic.PEER_STATES,
  initialValue: [],
  clearOnIdle: true,
  fetch: async () => {
    const next = new Map<string, PeerState>();
    for await (const state of syncStateService.getPeerSyncStatesStream({
      subscribe: false,
    })) {
      next.set(state.peerKeyid, state);
    }
    return Array.from(next.values());
  },
  onError: (err, prev) => {
    console.warn("failed to reload peer states", err);
    return prev;
  },
});

export const resetPeerStatesStore = () => {
  peerStatesResource.reset();
};

const configReferencesPeers = (config: Config | null): boolean =>
  !!(
    config?.multihost?.knownHosts?.length ||
    config?.multihost?.authorizedClients?.length
  );

const getPeerConfigKey = (config: Config | null): string => {
  if (!config?.multihost) return "";
  const known = (config.multihost.knownHosts ?? [])
    .map((p) => `${p.keyid}:${p.instanceId}`)
    .sort();
  const auth = (config.multihost.authorizedClients ?? [])
    .map((p) => `${p.keyid}:${p.instanceId}`)
    .sort();
  return JSON.stringify([known, auth]);
};

export const useSyncStates = (): PeerState[] => {
  const [config] = useConfig();
  const enabled = configReferencesPeers(config);
  const peerConfigKey = getPeerConfigKey(config);
  const snapshot = peerStatesResource.useResource(enabled);

  const prevPeerConfigKeyRef = useRef<string | null>(null);
  useEffect(() => {
    if (!enabled) {
      prevPeerConfigKeyRef.current = null;
      return;
    }
    if (
      prevPeerConfigKeyRef.current !== null &&
      prevPeerConfigKeyRef.current !== peerConfigKey
    ) {
      void peerStatesResource.refresh({ force: true });
    }
    prevPeerConfigKeyRef.current = peerConfigKey;
  }, [enabled, peerConfigKey]);

  return enabled ? snapshot.data : [];
};
