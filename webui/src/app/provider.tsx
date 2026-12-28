import { ChakraProvider, defaultSystem } from "@chakra-ui/react";
import { ThemeProvider } from "next-themes";
import React, {
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useUserPreferences } from "../lib/userPreferences";
import { Config, Repo, Repo_Engine } from "../../gen/ts/v1/config_pb";
import { CapabilitiesResponse, StateTopic } from "../../gen/ts/v1/service_pb";
import { backrestService } from "../api/client";
import { subscribeStateTopic } from "../state/stateEvents";

// Config Context Logic
type ConfigCtx = [Config | null, (config: Config) => void];
export const ConfigContext = React.createContext<ConfigCtx>([null, () => {}]);

export const useConfig = (): ConfigCtx => {
  const context = useContext(ConfigContext);
  return context;
};

// Server Capabilities Context Logic
type CapabilitiesCtx = [
  CapabilitiesResponse | null,
  (caps: CapabilitiesResponse | null) => void,
];
export const CapabilitiesContext = React.createContext<CapabilitiesCtx>([
  null,
  () => {},
]);

export const useCapabilitiesState = (): CapabilitiesCtx => {
  return useContext(CapabilitiesContext);
};

export const useCapabilities = (): CapabilitiesResponse | null => {
  return useContext(CapabilitiesContext)[0];
};

export const isEngineAvailable = (
  caps: CapabilitiesResponse | null,
  engine: Repo_Engine,
): boolean => {
  if (engine === Repo_Engine.RUSTIC) {
    return !!caps?.engines.some(
      (e) => e.engine === Repo_Engine.RUSTIC && e.available,
    );
  }
  if (!caps) {
    return true;
  }
  return caps.engines.some(
    (e) => e.engine === Repo_Engine.RESTIC && e.available,
  );
};

export const canMutateConfig = (caps: CapabilitiesResponse | null): boolean =>
  !caps?.configReadOnly;

export const hasSecurityCapability = (
  caps: CapabilitiesResponse | null,
  cap: string,
): boolean => {
  if (!caps?.security) {
    return true;
  }
  return caps.security.allowedCapabilities.includes(cap);
};

// Lookup of repos by their stable GUID, derived from the config. Cached on the
// config object's identity so it is built once per config instance and shared
// across all consumers (and garbage-collected when the config is replaced),
// giving an O(1) lookup instead of rescanning config.repos on every render.
const EMPTY_REPOS_BY_GUID: Map<string, Repo> = new Map();
const reposByGuidCache = new WeakMap<Config, Map<string, Repo>>();

export const useReposByGuid = (): Map<string, Repo> => {
  const [config] = useConfig();
  if (!config) return EMPTY_REPOS_BY_GUID;
  let byGuid = reposByGuidCache.get(config);
  if (!byGuid) {
    byGuid = new Map(config.repos.map((r) => [r.guid, r]));
    reposByGuidCache.set(config, byGuid);
  }
  return byGuid;
};

export function AppProvider(props: { children: React.ReactNode }) {
  useUserPreferences(); // Ensure locale is synced on startup
  const [config, setConfigState] = useState<Config | null>(null);
  const [capabilities, setCapabilities] = useState<CapabilitiesResponse | null>(
    null,
  );
  const configRef = useRef(config);
  configRef.current = config;
  const configSeqRef = useRef(0);
  const inFlightRefreshRef = useRef<Promise<void> | null>(null);
  const pendingRefreshRef = useRef(false);

  const setConfig = useCallback((next: Config) => {
    configSeqRef.current++;
    pendingRefreshRef.current = false;
    configRef.current = next;
    setConfigState(next);
  }, []);

  // Memoize the context value: a fresh array per render re-rendered every
  // useConfig() consumer (and cascaded into full tree remounts) on each
  // config save/refresh.
  const configValue = useMemo<[Config | null, (config: Config) => void]>(
    () => [config, setConfig],
    [config, setConfig],
  );

  const capabilitiesValue = useMemo<CapabilitiesCtx>(
    () => [capabilities, setCapabilities],
    [capabilities],
  );

  // Refresh config from the backend when notified of server-side config changes
  // or when the shared state-events stream reconnects / reclaims focus.
  const hasConfig = config !== null;
  useEffect(() => {
    if (!hasConfig) return;
    let active = true;
    const refresh = () => {
      if (!active || !configRef.current) return;
      if (inFlightRefreshRef.current) {
        pendingRefreshRef.current = true;
        return;
      }
      const seq = configSeqRef.current;
      let req: Promise<void> | null = null;
      req = (async () => {
        try {
          const fresh = await backrestService.getConfig({});
          if (!active || seq !== configSeqRef.current || !configRef.current) {
            return;
          }
          configSeqRef.current++;
          configRef.current = fresh;
          setConfigState(fresh);
        } catch {
          // Ignore: transient fetch failures shouldn't break the UI.
        } finally {
          if (inFlightRefreshRef.current === req) {
            inFlightRefreshRef.current = null;
          }
          if (active && pendingRefreshRef.current && configRef.current) {
            pendingRefreshRef.current = false;
            refresh();
          }
        }
      })();
      inFlightRefreshRef.current = req;
    };

    return subscribeStateTopic(StateTopic.CONFIG, {
      onInvalidate: refresh,
      onResync: refresh,
    });
  }, [hasConfig]);

  return (
    <ChakraProvider value={defaultSystem}>
      <ThemeProvider attribute="class" disableTransitionOnChange>
        <ConfigContext.Provider value={configValue}>
          <CapabilitiesContext.Provider value={capabilitiesValue}>
            {props.children}
          </CapabilitiesContext.Provider>
        </ConfigContext.Provider>
      </ThemeProvider>
    </ChakraProvider>
  );
}
