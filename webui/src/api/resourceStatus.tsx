import { useEffect, useState } from "react";
import { toJsonString } from "@bufbuild/protobuf";
import { Operation, OperationStatus } from "../../gen/ts/v1/operations_pb";
import { OpSelector, OpSelectorSchema } from "../../gen/ts/v1/service_pb";
import { operationsStream } from "./oplog";
import { getStatusForSelector, matchSelector } from "./logState";
import { debounce } from "../lib/util";

// Module-level shared state: all registered selectors and their cached statuses.
const selectors = new Map<
  string,
  { selector: OpSelector; refCount: number; seq: number }
>();
const statuses = new Map<string, OperationStatus>();
const listeners = new Set<() => void>();
let unsubscribe: (() => void) | null = null;
let nextFetchSeq = 0;

export const selectorKey = (selector: OpSelector): string =>
  toJsonString(OpSelectorSchema, selector);

const notify = () => {
  for (const l of listeners) l();
};

const fetchStatus = async (key: string, selector: OpSelector) => {
  const entry = selectors.get(key);
  if (!entry) return;
  const seq = ++nextFetchSeq;
  entry.seq = seq;
  try {
    const status = await getStatusForSelector(selector);
    const current = selectors.get(key);
    if (!current || current.seq !== seq) return;
    statuses.set(key, status);
    notify();
  } catch (_) {}
};

// Track pending keys to refresh; the debounced function drains this set.
const pendingKeys = new Set<string>();

const flushPending = debounce(
  () => {
    for (const key of pendingKeys) {
      const entry = selectors.get(key);
      if (entry) {
        fetchStatus(key, entry.selector);
      }
    }
    pendingKeys.clear();
  },
  1000,
  { maxWait: 10000, trailing: true },
);

const refreshAll = () => {
  for (const key of selectors.keys()) {
    pendingKeys.add(key);
  }
  flushPending();
};

const refreshMatching = (ops: Operation[]) => {
  for (const [key, { selector }] of selectors) {
    if (ops.some((op) => matchSelector(selector, op))) {
      pendingKeys.add(key);
    }
  }
  if (pendingKeys.size > 0) {
    flushPending();
  }
};

const register = (selector: OpSelector): string => {
  const key = selectorKey(selector);
  const existing = selectors.get(key);
  if (existing) {
    existing.refCount++;
    return key;
  }
  selectors.set(key, { selector, refCount: 1, seq: 0 });
  fetchStatus(key, selector);
  if (!unsubscribe) {
    unsubscribe = operationsStream.subscribe({
      onMessage: (event) => {
        switch (event.event.case) {
          case "createdOperations":
          case "updatedOperations":
            refreshMatching(event.event.value.operations);
            break;
          case "deletedOperations":
            refreshAll();
            break;
        }
      },
      // May have missed events; re-fetch every tracked selector.
      onConnectOrResync: () => refreshAll(),
    });
  }
  return key;
};

const unregister = (key: string) => {
  const entry = selectors.get(key);
  if (!entry) return;
  entry.refCount--;
  if (entry.refCount <= 0) {
    selectors.delete(key);
    statuses.delete(key);
    notify();
    if (selectors.size === 0 && unsubscribe) {
      unsubscribe();
      unsubscribe = null;
      flushPending.cancel();
      pendingKeys.clear();
    }
  }
};

/**
 * Hook that returns the OperationStatus for a given selector.
 * Shares a single global operation event subscription across all consumers.
 */
export const useResourceStatus = (selector: OpSelector): OperationStatus => {
  const key = selectorKey(selector);
  const [status, setStatus] = useState<OperationStatus>(
    () => statuses.get(key) ?? OperationStatus.STATUS_UNKNOWN,
  );

  useEffect(() => {
    const k = register(selector);
    const listener = () => {
      setStatus(statuses.get(k) ?? OperationStatus.STATUS_UNKNOWN);
    };
    listeners.add(listener);
    // Sync in case status was fetched between render and effect
    listener();
    return () => {
      listeners.delete(listener);
      unregister(k);
    };
  }, [key]);

  return status;
};
