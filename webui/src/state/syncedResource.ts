import { useEffect, useState } from "react";
import { StateTopic } from "../../gen/ts/v1/service_pb";
import { subscribeStateTopic } from "./stateEvents";

export interface ResourceSnapshot<T> {
  data: T;
  loading: boolean;
  initialized: boolean;
}

export interface SyncedResourceOptions<T, TArg = void> {
  topic: StateTopic;
  initialValue: T;
  fetch: (arg: TArg) => Promise<T>;
  onError?: (err: unknown, prev: T) => T;
  onChange?: (data: T, activeConsumers: number) => void;
  clearOnIdle?: boolean;
}

export interface RefreshOptions<TArg = void> {
  force?: boolean;
  arg?: TArg;
}

export interface SyncedResource<T, TArg = void> {
  getState(): ResourceSnapshot<T>;
  refresh(opts?: RefreshOptions<TArg>): Promise<void>;
  setData(data: T): void;
  mutate<R>(fn: () => Promise<{ data: T; result: R }>): Promise<R>;
  useResource(enabled?: boolean): ResourceSnapshot<T>;
  reset(): void;
}

/**
 * Shared client-side store for unary snapshot resources synchronized via
 * server StateTopic invalidation hints and TabStream resync events.
 */
export function createSyncedResource<T, TArg = void>(
  opts: SyncedResourceOptions<T, TArg>,
): SyncedResource<T, TArg> {
  let state: ResourceSnapshot<T> = {
    data: opts.initialValue,
    loading: false,
    initialized: false,
  };
  let requestSeq = 0;
  let inFlight: Promise<void> | null = null;
  let activeMutations = 0;
  let pendingInvalidate = false;
  let pendingArg: TArg | undefined;
  let activeConsumers = 0;
  let topicUnsubscribe: (() => void) | null = null;
  const listeners = new Set<() => void>();

  const notify = () => {
    opts.onChange?.(state.data, activeConsumers);
    for (const listener of listeners) {
      listener();
    }
  };

  const runFetch = (arg: TArg): Promise<void> => {
    const seq = ++requestSeq;
    state = { ...state, loading: true };
    notify();

    let request: Promise<void> | null = null;
    request = (async () => {
      try {
        const data = await opts.fetch(arg);
        if (seq !== requestSeq) return;
        state = {
          data,
          loading: false,
          initialized: true,
        };
      } catch (err) {
        if (seq !== requestSeq) return;
        state = {
          data: opts.onError ? opts.onError(err, state.data) : state.data,
          loading: false,
          initialized: true,
        };
      } finally {
        if (inFlight === request) {
          inFlight = null;
        }
        if (seq === requestSeq) {
          notify();
        }
        if (
          pendingInvalidate &&
          inFlight === null &&
          activeMutations === 0 &&
          activeConsumers > 0
        ) {
          const nextArg = pendingArg as TArg;
          pendingInvalidate = false;
          pendingArg = undefined;
          void runFetch(nextArg);
        }
      }
    })();

    inFlight = request;
    return request;
  };

  const refresh = (refreshOpts?: RefreshOptions<TArg>): Promise<void> => {
    const force = refreshOpts?.force ?? false;
    const arg = refreshOpts?.arg as TArg;
    if (inFlight && !force) {
      return inFlight;
    }
    pendingInvalidate = false;
    pendingArg = undefined;
    return runFetch(arg);
  };

  const invalidate = () => {
    if (inFlight) {
      pendingInvalidate = true;
      return;
    }
    void runFetch(undefined as TArg);
  };

  const ensureTopicSubscribed = () => {
    if (topicUnsubscribe !== null) return;
    topicUnsubscribe = subscribeStateTopic(opts.topic, {
      onInvalidate: invalidate,
      onResync: invalidate,
    });
  };

  const releaseTopicIfIdle = () => {
    if (activeConsumers > 0) return;
    topicUnsubscribe?.();
    topicUnsubscribe = null;
    pendingInvalidate = false;
    pendingArg = undefined;
    if (opts.clearOnIdle) {
      requestSeq++;
      inFlight = null;
      state = {
        data: opts.initialValue,
        loading: false,
        initialized: false,
      };
      opts.onChange?.(state.data, 0);
    }
  };

  const setData = (data: T) => {
    requestSeq++;
    pendingInvalidate = false;
    pendingArg = undefined;
    state = {
      data,
      loading: false,
      initialized: true,
    };
    notify();
  };

  const mutate = async <R>(
    fn: () => Promise<{ data: T; result: R }>,
  ): Promise<R> => {
    const seq = ++requestSeq;
    pendingInvalidate = false;
    pendingArg = undefined;
    activeMutations++;
    try {
      const { data, result } = await fn();
      if (seq === requestSeq) {
        pendingInvalidate = false;
        pendingArg = undefined;
        state = {
          data,
          loading: false,
          initialized: true,
        };
        notify();
      }
      return result;
    } finally {
      activeMutations--;
    }
  };

  const useResource = (enabled = true): ResourceSnapshot<T> => {
    const [snapshot, setSnapshot] = useState<ResourceSnapshot<T>>(state);

    useEffect(() => {
      if (!enabled) {
        setSnapshot(
          opts.clearOnIdle
            ? { data: opts.initialValue, loading: false, initialized: false }
            : state,
        );
        return;
      }

      const update = () => setSnapshot(state);
      listeners.add(update);
      activeConsumers++;
      setSnapshot(state);
      ensureTopicSubscribed();
      opts.onChange?.(state.data, activeConsumers);

      if (!state.initialized && !inFlight) {
        void refresh();
      }

      return () => {
        listeners.delete(update);
        if (activeConsumers > 0) {
          activeConsumers--;
        }
        opts.onChange?.(state.data, activeConsumers);
        releaseTopicIfIdle();
      };
    }, [enabled]);

    return snapshot;
  };

  const reset = () => {
    requestSeq++;
    inFlight = null;
    pendingInvalidate = false;
    pendingArg = undefined;
    activeConsumers = 0;
    topicUnsubscribe?.();
    topicUnsubscribe = null;
    state = {
      data: opts.initialValue,
      loading: false,
      initialized: false,
    };
    notify();
  };

  return {
    getState: () => state,
    refresh,
    setData,
    mutate,
    useResource,
    reset,
  };
}
