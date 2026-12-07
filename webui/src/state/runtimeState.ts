import { create } from "@bufbuild/protobuf";
import { EmptySchema } from "@bufbuild/protobuf/wkt";
import {
  PausePlanRequestSchema,
  type RuntimeState,
  StateTopic,
} from "../../gen/ts/v1/service_pb";
import { backrestService } from "../api/client";
import { createSyncedResource } from "./syncedResource";

export interface RuntimeStateSnapshot {
  pausedPlansUntilMs: Record<string, number>;
  serverTimeMs: number;
  serverClockOffsetMs: number;
  serverTimezone: string;
  serverTimezoneOffsetSeconds: number;
  initialized: boolean;
}

const initialData: Omit<RuntimeStateSnapshot, "initialized"> = {
  pausedPlansUntilMs: {},
  serverTimeMs: 0,
  serverClockOffsetMs: 0,
  serverTimezone: "",
  serverTimezoneOffsetSeconds: 0,
};

type RuntimeStateData = Omit<RuntimeStateSnapshot, "initialized">;

const MAX_TIMEOUT_MS = 2_147_483_647;
let expiryTimer: ReturnType<typeof setTimeout> | null = null;

/** Best estimate of current server wall-clock unix millis using last observed clock skew. */
export const estimatedServerNowMs = (
  state?: Pick<RuntimeStateSnapshot, "serverClockOffsetMs">,
): number => {
  const offset =
    state?.serverClockOffsetMs ??
    runtimeStateResource.getState().data.serverClockOffsetMs;
  return Date.now() + offset;
};

const parseRuntimeStateResponse = (resp: RuntimeState): RuntimeStateData => {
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
  };
};

const clearExpiryTimer = () => {
  if (expiryTimer !== null) {
    clearTimeout(expiryTimer);
    expiryTimer = null;
  }
};

const scheduleExpiryCheck = (
  data: RuntimeStateData,
  activeConsumers: number,
) => {
  clearExpiryTimer();
  if (activeConsumers === 0) return;

  const now = Date.now() + data.serverClockOffsetMs;
  let earliest = Infinity;
  for (const ms of Object.values(data.pausedPlansUntilMs)) {
    if (ms > now && ms < earliest) {
      earliest = ms;
    }
  }
  if (!Number.isFinite(earliest)) return;

  const delay = Math.min(MAX_TIMEOUT_MS, Math.max(1, earliest - now + 25));
  expiryTimer = setTimeout(() => {
    expiryTimer = null;
    const curData = runtimeStateResource.getState().data;
    const curNow = Date.now() + curData.serverClockOffsetMs;
    const pruned: Record<string, number> = {};
    let changed = false;
    for (const [planId, ms] of Object.entries(curData.pausedPlansUntilMs)) {
      if (ms > curNow) {
        pruned[planId] = ms;
      } else {
        changed = true;
      }
    }
    if (changed) {
      runtimeStateResource.setData({
        ...curData,
        pausedPlansUntilMs: pruned,
      });
    }
  }, delay);
};

const runtimeStateResource = createSyncedResource<RuntimeStateData>({
  topic: StateTopic.RUNTIME_STATE,
  initialValue: initialData,
  fetch: async () => {
    const resp = await backrestService.getRuntimeState(create(EmptySchema, {}));
    return parseRuntimeStateResponse(resp);
  },
  onChange: scheduleExpiryCheck,
});

export const resetRuntimeStateStore = () => {
  clearExpiryTimer();
  runtimeStateResource.reset();
};

export const refreshRuntimeState = (): Promise<void> =>
  runtimeStateResource.refresh();

export const setPlanPause = (
  planId: string,
  durationSeconds: number,
): Promise<number> =>
  runtimeStateResource.mutate(async () => {
    const resp = await backrestService.pausePlan(
      create(PausePlanRequestSchema, {
        planId,
        durationSeconds: BigInt(durationSeconds),
      }),
    );
    const data = parseRuntimeStateResponse(resp);
    return { data, result: data.pausedPlansUntilMs[planId] ?? 0 };
  });

export const useRuntimeState = (): RuntimeStateSnapshot => {
  const snapshot = runtimeStateResource.useResource(true);
  return {
    ...snapshot.data,
    initialized: snapshot.initialized,
  };
};
