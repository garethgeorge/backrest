import { useEffect, useState } from "react";
import { create } from "@bufbuild/protobuf";
import { EmptySchema } from "@bufbuild/protobuf/wkt";
import { backrestService } from "../api/client";
import {
  PausePlanRequestSchema,
  type RuntimeState,
} from "../../gen/ts/v1/service_pb";

export interface RuntimeStateSnapshot {
  pausedPlansUntilMs: Record<string, number>;
  serverTimeMs: number;
  serverClockOffsetMs: number;
  serverTimezone: string;
  serverTimezoneOffsetSeconds: number;
  initialized: boolean;
}

const initialState: RuntimeStateSnapshot = {
  pausedPlansUntilMs: {},
  serverTimeMs: 0,
  serverClockOffsetMs: 0,
  serverTimezone: "",
  serverTimezoneOffsetSeconds: 0,
  initialized: false,
};

let storeState: RuntimeStateSnapshot = { ...initialState };
let inFlight: Promise<void> | null = null;
let requestSeq = 0;
let expiryTimer: ReturnType<typeof setTimeout> | null = null;
const listeners = new Set<() => void>();

const MAX_TIMEOUT_MS = 2_147_483_647;

/** Best estimate of current server wall-clock unix millis using last observed clock skew. */
export const estimatedServerNowMs = (
  state: RuntimeStateSnapshot = storeState,
): number => Date.now() + state.serverClockOffsetMs;

const applyRuntimeStateResponse = (
  resp: RuntimeState,
): RuntimeStateSnapshot => {
  const clientNowMs = Date.now();
  const serverTimeMs = Number(resp.serverTimeMs ?? 0n);
  const serverClockOffsetMs =
    serverTimeMs > 0 ? serverTimeMs - clientNowMs : 0;
  const effectiveNowMs = clientNowMs + serverClockOffsetMs;

  const pausedPlansUntilMs: Record<string, number> = {};
  if (resp.pausedPlansUntilMs) {
    for (const [planId, until] of Object.entries(resp.pausedPlansUntilMs)) {
      const ms = Number(until);
      if (ms > effectiveNowMs) {
        pausedPlansUntilMs[planId] = ms;
      }
    }
  }

  return {
    pausedPlansUntilMs,
    serverTimeMs,
    serverClockOffsetMs,
    serverTimezone: resp.serverTimezone ?? "",
    serverTimezoneOffsetSeconds: resp.serverTimezoneOffsetSeconds ?? 0,
    initialized: true,
  };
};

const clearExpiryTimer = () => {
  if (expiryTimer !== null) {
    clearTimeout(expiryTimer);
    expiryTimer = null;
  }
};

const notifyListeners = () => {
  for (const listener of listeners) {
    listener();
  }
};

const scheduleExpiryCheck = () => {
  clearExpiryTimer();
  if (listeners.size === 0) return;

  const now = estimatedServerNowMs(storeState);
  let earliest = Infinity;
  for (const ms of Object.values(storeState.pausedPlansUntilMs)) {
    if (ms > now && ms < earliest) {
      earliest = ms;
    }
  }
  if (!Number.isFinite(earliest)) return;

  const delay = Math.min(MAX_TIMEOUT_MS, Math.max(1, earliest - now + 25));
  expiryTimer = setTimeout(() => {
    expiryTimer = null;
    const pruned: Record<string, number> = {};
    const cur = estimatedServerNowMs(storeState);
    let changed = false;
    for (const [planId, ms] of Object.entries(storeState.pausedPlansUntilMs)) {
      if (ms > cur) {
        pruned[planId] = ms;
      } else {
        changed = true;
      }
    }
    if (changed) {
      storeState = { ...storeState, pausedPlansUntilMs: pruned };
      notifyListeners();
    }
    scheduleExpiryCheck();
  }, delay);
};

export const resetRuntimeStateStore = () => {
  requestSeq++;
  clearExpiryTimer();
  inFlight = null;
  storeState = { ...initialState };
  notifyListeners();
};

export const refreshRuntimeState = async (): Promise<void> => {
  if (inFlight) {
    return inFlight;
  }
  const seq = ++requestSeq;
  let request: Promise<void> | null = null;
  request = (async () => {
    try {
      const resp = await backrestService.getRuntimeState(
        create(EmptySchema, {}),
      );
      if (seq !== requestSeq) return;
      storeState = applyRuntimeStateResponse(resp);
      scheduleExpiryCheck();
    } catch {
      if (seq !== requestSeq) return;
      storeState = { ...storeState, initialized: true };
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

export const setPlanPause = async (
  planId: string,
  durationSeconds: number,
): Promise<number> => {
  const seq = ++requestSeq;
  const resp = await backrestService.pausePlan(
    create(PausePlanRequestSchema, {
      planId,
      durationSeconds: BigInt(durationSeconds),
    }),
  );
  const next = applyRuntimeStateResponse(resp);
  if (seq === requestSeq) {
    storeState = next;
    scheduleExpiryCheck();
    notifyListeners();
  }
  return next.pausedPlansUntilMs[planId] ?? 0;
};

export const useRuntimeState = (): RuntimeStateSnapshot => {
  const [state, setState] = useState<RuntimeStateSnapshot>(storeState);

  useEffect(() => {
    const update = () => setState(storeState);
    listeners.add(update);
    setState(storeState);
    scheduleExpiryCheck();

    if (!storeState.initialized && !inFlight) {
      void refreshRuntimeState();
    }

    return () => {
      listeners.delete(update);
      if (listeners.size === 0) {
        clearExpiryTimer();
      }
    };
  }, []);

  return state;
};
