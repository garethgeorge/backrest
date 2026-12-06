import { useEffect, useState } from "react";
import { create } from "@bufbuild/protobuf";
import { backrestService } from "../../api/client";
import {
  ListDockerContainersRequestSchema,
  type DockerContainer,
} from "../../../gen/ts/v1/service_pb";

export interface DockerContainersState {
  available: boolean;
  error: string;
  serverVersion: string;
  containers: DockerContainer[];
  loading: boolean;
  initialized: boolean;
}

const initialState: DockerContainersState = {
  available: false,
  error: "",
  serverVersion: "",
  containers: [],
  loading: false,
  initialized: false,
};

let storeState: DockerContainersState = { ...initialState };
let inFlight: Promise<void> | null = null;
let requestSeq = 0;
const listeners = new Set<() => void>();
let focusListenerAttached = false;

const notifyListeners = () => {
  for (const listener of listeners) {
    listener();
  }
};

const handleWindowFocus = () => {
  if (listeners.size === 0) return;
  void refreshDockerContainers(false);
};

export const resetDockerContainersStore = () => {
  requestSeq++;
  storeState = { ...initialState };
  inFlight = null;
  notifyListeners();
};

export const refreshDockerContainers = async (
  forceRefresh = false,
): Promise<void> => {
  if (inFlight && !forceRefresh) {
    return inFlight;
  }

  const seq = ++requestSeq;
  storeState = { ...storeState, loading: true };
  notifyListeners();

  let request: Promise<void> | null = null;
  request = (async () => {
    try {
      const resp = await backrestService.listDockerContainers(
        create(ListDockerContainersRequestSchema, { forceRefresh }),
      );
      if (seq !== requestSeq) {
        return;
      }
      storeState = {
        available: resp.available,
        error: resp.error,
        serverVersion: resp.serverVersion,
        containers: resp.containers ?? [],
        loading: false,
        initialized: true,
      };
    } catch (err: unknown) {
      if (seq !== requestSeq) {
        return;
      }
      const errMsg = err instanceof Error ? err.message : String(err);
      storeState = {
        available: false,
        error: errMsg,
        serverVersion: "",
        containers: [],
        loading: false,
        initialized: true,
      };
    } finally {
      if (inFlight === request) {
        inFlight = null;
      }
      if (seq === requestSeq) {
        notifyListeners();
      }
    }
  })();

  inFlight = request;
  return request;
};

export const useDockerContainers = (enabled = true) => {
  const [state, setState] = useState<DockerContainersState>(storeState);

  useEffect(() => {
    if (!enabled) return;

    const update = () => setState(storeState);
    listeners.add(update);
    setState(storeState);

    if (
      typeof window !== "undefined" &&
      !focusListenerAttached &&
      listeners.size > 0
    ) {
      window.addEventListener("focus", handleWindowFocus);
      focusListenerAttached = true;
    }

    if (!storeState.initialized && !inFlight) {
      void refreshDockerContainers(false);
    }

    return () => {
      listeners.delete(update);
      if (
        typeof window !== "undefined" &&
        focusListenerAttached &&
        listeners.size === 0
      ) {
        window.removeEventListener("focus", handleWindowFocus);
        focusListenerAttached = false;
      }
    };
  }, [enabled]);

  return state;
};
