import {
  type StateEvent,
  StateTopic,
} from "../../gen/ts/v1/service_pb";
import { backrestService } from "../api/client";
import { createTabStream } from "../api/streams/tabStream";

export interface StateTopicHandlers {
  onInvalidate: () => void;
  onResync?: () => void;
}

const stateEventsStream = createTabStream<StateEvent>({
  name: "backrest:state-events",
  connect: (signal) => backrestService.getStateEvents({}, { signal }),
});

const topicSubscribers = new Map<StateTopic, Set<StateTopicHandlers>>();
let totalSubscribers = 0;
let streamUnsubscribe: (() => void) | null = null;
let initializingStream = false;

const deliverInvalidated = (event: StateEvent) => {
  for (const topic of event.invalidated ?? []) {
    const subs = topicSubscribers.get(topic);
    if (!subs) continue;
    for (const h of subs) {
      h.onInvalidate();
    }
  }
};

const deliverResync = () => {
  if (initializingStream) {
    return;
  }
  for (const subs of topicSubscribers.values()) {
    for (const h of subs) {
      (h.onResync ?? h.onInvalidate)();
    }
  }
};

const ensureStreamSubscribed = () => {
  if (streamUnsubscribe !== null) {
    return;
  }
  initializingStream = true;
  try {
    streamUnsubscribe = stateEventsStream.subscribe({
      onMessage: deliverInvalidated,
      onConnectOrResync: deliverResync,
    });
  } finally {
    initializingStream = false;
  }
};

/**
 * Subscribes handlers to invalidation hints (and reconnect/tab-reclaim resyncs)
 * for a given StateTopic over the shared app-level state-events TabStream.
 */
export const subscribeStateTopic = (
  topic: StateTopic,
  handlers: StateTopicHandlers,
): (() => void) => {
  let set = topicSubscribers.get(topic);
  if (!set) {
    set = new Set();
    topicSubscribers.set(topic, set);
  }
  set.add(handlers);
  totalSubscribers++;
  ensureStreamSubscribed();

  return () => {
    const subs = topicSubscribers.get(topic);
    if (!subs || !subs.delete(handlers)) {
      return;
    }
    if (subs.size === 0) {
      topicSubscribers.delete(topic);
    }
    if (totalSubscribers > 0 && --totalSubscribers === 0) {
      streamUnsubscribe?.();
      streamUnsubscribe = null;
    }
  };
};

export const resetStateEventsStore = () => {
  streamUnsubscribe?.();
  streamUnsubscribe = null;
  topicSubscribers.clear();
  totalSubscribers = 0;
  initializingStream = false;
};
