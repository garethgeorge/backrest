import { ChakraProvider, defaultSystem } from "@chakra-ui/react";
import { ThemeProvider } from "next-themes";
import React, { useContext, useEffect, useMemo, useRef, useState } from "react";
import { useUserPreferences } from "../lib/userPreferences";
import { Config, Repo, Repo_Engine } from "../../gen/ts/v1/config_pb";
import { CapabilitiesResponse } from "../../gen/ts/v1/service_pb";
import { backrestService } from "../api/client";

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
  const [config, setConfig] = useState<Config | null>(null);
  const [capabilities, setCapabilities] = useState<CapabilitiesResponse | null>(
    null,
  );
  const configRef = useRef(config);
  configRef.current = config;

  // Memoize the context value: a fresh array per render re-rendered every
  // useConfig() consumer (and cascaded into full tree remounts) on each
  // config save/focus refresh.
  const configValue = useMemo<[Config | null, (config: Config) => void]>(
    () => [config, setConfig],
    [config],
  );

  const capabilitiesValue = useMemo<CapabilitiesCtx>(
    () => [capabilities, setCapabilities],
    [capabilities],
  );

  // Refresh config from the backend when the window regains focus,
  // so background config changes (e.g. from another tab or peer sync)
  // become visible without a manual reload.
  useEffect(() => {
    const handleFocus = async () => {
      // Skip the initial focus tick before bootstrap has loaded a config.
      if (!configRef.current) return;
      try {
        const fresh = await backrestService.getConfig({});
        setConfig(fresh);
      } catch {
        // Ignore: transient fetch failures shouldn't break the UI.
      }
    };
    window.addEventListener("focus", handleFocus);
    return () => window.removeEventListener("focus", handleFocus);
  }, []);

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
