import {
  afterEach,
  beforeEach,
  describe,
  expect,
  it,
  vi,
  type Mock,
} from "vitest";
import { createTabStream, type StreamSubscriber } from "./tabStream";

// Delivers to sibling channels of the same name, never to the sender
// (matching real semantics). A shared registry lets multiple TabStream
// instances in one test stand in for multiple tabs, and lets tests inject
// claim/release messages as if from another tab.
const bcRegistry = new Map<string, Set<MockBroadcastChannel>>();

class MockBroadcastChannel {
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  constructor(public readonly name: string) {
    if (!bcRegistry.has(name)) bcRegistry.set(name, new Set());
    bcRegistry.get(name)!.add(this);
  }
  postMessage(data: unknown) {
    for (const ch of bcRegistry.get(this.name) ?? []) {
      if (ch !== this && ch.onmessage) {
        const handler = ch.onmessage;
        queueMicrotask(() => handler({ data }));
      }
    }
  }
  close() {
    bcRegistry.get(this.name)?.delete(this);
  }
}

// Posts a message into a named channel as if from another tab.
const postAs = (name: string, data: unknown) => {
  const ch = new MockBroadcastChannel(name);
  ch.postMessage(data);
  ch.close();
};

// A never-resolving stream body that unwinds when its signal aborts — stands
// in for a long-lived server-stream that stays open.
const openUntilAborted = (signal: AbortSignal): Promise<void> =>
  new Promise((resolve) => {
    if (signal.aborted) return resolve();
    signal.addEventListener("abort", () => resolve(), { once: true });
  });

type Msg = { id: number };

const streamOf = (msg: Msg) =>
  vi.fn((signal: AbortSignal) =>
    (async function* () {
      yield msg;
      await openUntilAborted(signal);
    })(),
  );

const spySubscriber = (): StreamSubscriber<Msg> & {
  onMessage: Mock;
  onConnectOrResync: Mock;
} => ({
  onMessage: vi.fn(),
  onConnectOrResync: vi.fn(),
});

const tick = (ms = 2) => new Promise((r) => setTimeout(r, ms));
const flushMicrotasks = async (rounds = 8) => {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
};

const stubDocumentHidden = (initial = false) => {
  let hidden = initial;
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
  return {
    set(value: boolean) {
      hidden = value;
    },
  };
};

beforeEach(() => {
  bcRegistry.clear();
  vi.stubGlobal("BroadcastChannel", MockBroadcastChannel);
});

afterEach(() => {
  delete (document as unknown as { hidden?: unknown }).hidden;
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("tabStream", () => {
  it("streams, reconnects with backoff, and fires onConnectOrResync on subscribe and each connect attempt", async () => {
    let call = 0;
    const connect = vi.fn((signal: AbortSignal) => {
      call++;
      const n = call;
      return (async function* () {
        if (n === 1) {
          yield { id: 1 };
          return; // stream ends → triggers a reconnect
        }
        yield { id: 2 };
        await openUntilAborted(signal);
      })();
    });

    const stream = createTabStream<Msg>({
      name: "t1",
      connect,
      backoffMs: 5,
    });

    const sub = spySubscriber();
    const dispose = stream.subscribe(sub);

    await vi.waitFor(() =>
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 2 }),
    );
    expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 });
    // Once on first eligible connect, once on reconnect (no duplicate on subscribe).
    expect(sub.onConnectOrResync).toHaveBeenCalledTimes(2);

    // A late joiner on an already-running stream still receives an initial resync.
    const lateSub = spySubscriber();
    const disposeLate = stream.subscribe(lateSub);
    expect(lateSub.onConnectOrResync).toHaveBeenCalledTimes(1);

    disposeLate();
    dispose();
  });

  it("fires onConnectOrResync once on subscribe when initially hidden, and wakes error backoff on eligibility regain", async () => {
    vi.useFakeTimers();
    const hidden = stubDocumentHidden(true);
    let attempt = 0;
    const connect = vi.fn((signal: AbortSignal) => {
      attempt++;
      const n = attempt;
      return (async function* () {
        if (n === 1) {
          throw new Error("transient stream failure");
        }
        yield { id: n };
        await openUntilAborted(signal);
      })();
    });

    const stream = createTabStream<Msg>({
      name: "t1-hidden-wake",
      connect,
      backoffMs: 5_000,
    });
    const sub = spySubscriber();
    let dispose: (() => void) | undefined;
    try {
      dispose = stream.subscribe(sub);
      // Hidden tab parks without connecting, so subscribe fires initial resync once.
      expect(sub.onConnectOrResync).toHaveBeenCalledTimes(1);
      expect(connect).not.toHaveBeenCalled();

      // Becoming visible connects immediately, fails, and enters 5s backoff.
      hidden.set(false);
      document.dispatchEvent(new Event("visibilitychange"));
      await vi.advanceTimersByTimeAsync(10);
      expect(connect).toHaveBeenCalledTimes(1);
      expect(sub.onConnectOrResync).toHaveBeenCalledTimes(2);

      // Simulate pagehide -> pageshow during the 5s backoff: wakes immediately.
      window.dispatchEvent(new Event("pagehide"));
      window.dispatchEvent(new Event("pageshow"));
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(2);
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 2 });
    } finally {
      dispose?.();
      vi.useRealTimers();
    }
  });

  it("hands the stream to the most recently started tab", async () => {
    const connectA = streamOf({ id: 1 });
    const connectB = streamOf({ id: 2 });
    const streamA = createTabStream<Msg>({ name: "t2", connect: connectA });
    const streamB = createTabStream<Msg>({ name: "t2", connect: connectB });

    const subA = spySubscriber();
    const disposeA = streamA.subscribe(subA);
    await vi.waitFor(() =>
      expect(subA.onMessage).toHaveBeenCalledWith({ id: 1 }),
    );

    // B starts later, so its claim is newer: A stands down, B streams.
    await tick();
    const subB = spySubscriber();
    const disposeB = streamB.subscribe(subB);
    await vi.waitFor(() =>
      expect(subB.onMessage).toHaveBeenCalledWith({ id: 2 }),
    );
    const aSignal = connectA.mock.calls[0][0];
    expect(aSignal.aborted).toBe(true);
    expect(connectA).toHaveBeenCalledTimes(1); // A did not reconnect

    disposeA();
    disposeB();
  });

  it("stands down for a newer claim and reclaims on that tab's release", async () => {
    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({ name: "t3", connect, backoffMs: 5 });

    const sub = spySubscriber();
    const dispose = stream.subscribe(sub);
    await vi.waitFor(() =>
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 }),
    );

    // Another tab claims: this tab's connection aborts and stays down.
    postAs("t3", { t: "claim", ts: Date.now() + 1000, id: "other" });
    await vi.waitFor(() =>
      expect(connect.mock.calls[0][0].aborted).toBe(true),
    );
    await tick(20);
    expect(connect).toHaveBeenCalledTimes(1);

    // That tab goes away: this tab reclaims and reconnects.
    postAs("t3", { t: "release", id: "other" });
    await vi.waitFor(() => expect(connect).toHaveBeenCalledTimes(2));
    await vi.waitFor(() =>
      expect(sub.onMessage).toHaveBeenCalledTimes(2),
    );

    dispose();
  });

  it("releases its claim on teardown so another tab can reclaim", async () => {
    const connectA = streamOf({ id: 1 });
    const connectB = streamOf({ id: 2 });
    const streamA = createTabStream<Msg>({ name: "t4", connect: connectA });
    const streamB = createTabStream<Msg>({ name: "t4", connect: connectB });

    const disposeA = streamA.subscribe(spySubscriber());
    await tick();
    const subB = spySubscriber();
    const disposeB = streamB.subscribe(subB);
    await vi.waitFor(() =>
      expect(subB.onMessage).toHaveBeenCalledWith({ id: 2 }),
    );

    // B (the streamer) tears down: A reclaims and starts streaming.
    disposeB();
    await vi.waitFor(() => expect(connectA).toHaveBeenCalledTimes(2));

    disposeA();
  });

  it("stops streaming when hidden past the grace period and reconnects with a reload on return", async () => {
    let hidden = false;
    Object.defineProperty(document, "hidden", {
      configurable: true,
      get: () => hidden,
    });

    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({
      name: "t5",
      connect,
      hiddenGraceMs: 20,
    });

    const sub = spySubscriber();
    const dispose = stream.subscribe(sub);
    await vi.waitFor(() =>
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 }),
    );
    const before = sub.onConnectOrResync.mock.calls.length;

    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() =>
      expect(connect.mock.calls[0][0].aborted).toBe(true),
    );

    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.waitFor(() => expect(connect).toHaveBeenCalledTimes(2));
    expect(sub.onConnectOrResync.mock.calls.length).toBe(before + 1);

    dispose();
    delete (document as unknown as { hidden?: unknown }).hidden;
  });

  it("streams per tab when BroadcastChannel is unavailable", async () => {
    vi.stubGlobal("BroadcastChannel", undefined);

    const connectA = streamOf({ id: 1 });
    const connectB = streamOf({ id: 2 });
    const streamA = createTabStream<Msg>({ name: "t6", connect: connectA });
    const streamB = createTabStream<Msg>({ name: "t6", connect: connectB });

    const subA = spySubscriber();
    const subB = spySubscriber();
    const disposeA = streamA.subscribe(subA);
    const disposeB = streamB.subscribe(subB);

    // No claims can be heard, so both stream for themselves.
    await vi.waitFor(() =>
      expect(subA.onMessage).toHaveBeenCalledWith({ id: 1 }),
    );
    await vi.waitFor(() =>
      expect(subB.onMessage).toHaveBeenCalledWith({ id: 2 }),
    );

    disposeA();
    disposeB();
  });

  it("aborts the active stream immediately and broadcasts release on pagehide, then resyncs on pageshow", async () => {
    const messages: unknown[] = [];
    const observer = new MockBroadcastChannel("t7");
    observer.onmessage = (ev) => messages.push(ev.data);

    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({ name: "t7", connect });

    const sub = spySubscriber();
    const dispose = stream.subscribe(sub);
    await vi.waitFor(() =>
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 }),
    );
    const resyncsBefore = sub.onConnectOrResync.mock.calls.length;

    // pagehide must abort synchronously (no grace timer) and emit release.
    window.dispatchEvent(new Event("pagehide"));
    expect(connect.mock.calls[0][0].aborted).toBe(true);
    await vi.waitFor(() =>
      expect(messages).toContainEqual({ t: "release", id: expect.any(String) }),
    );

    // While inactive after pagehide, focus or peer release must not reclaim.
    window.dispatchEvent(new Event("focus"));
    postAs("t7", { t: "release", id: "other" });
    await tick(20);
    expect(connect).toHaveBeenCalledTimes(1);

    // pageshow restores eligibility, triggers resync, and opens a new stream.
    window.dispatchEvent(new Event("pageshow"));
    await vi.waitFor(() => expect(connect).toHaveBeenCalledTimes(2));
    await vi.waitFor(() => expect(sub.onMessage).toHaveBeenCalledTimes(2));
    expect(sub.onConnectOrResync.mock.calls.length).toBe(resyncsBefore + 1);

    dispose();
    observer.close();
  });

  it("refreshes document.hidden on pageshow and stays parked until visible", async () => {
    vi.useFakeTimers();
    const hidden = stubDocumentHidden(false);
    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({
      name: "t8",
      connect,
      hiddenGraceMs: 50,
    });

    const sub = spySubscriber();
    let dispose: (() => void) | undefined;
    try {
      dispose = stream.subscribe(sub);
      await flushMicrotasks();
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 });

      // Hide briefly (grace timer armed) then immediately receive pagehide.
      hidden.set(true);
      document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("pagehide"));
      expect(connect.mock.calls[0][0].aborted).toBe(true);

      // Restoring via pageshow while still hidden keeps the stream parked.
      window.dispatchEvent(new Event("pageshow"));
      await vi.advanceTimersByTimeAsync(60);
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(1);

      // Becoming visible later reclaims and starts streaming again.
      hidden.set(false);
      document.dispatchEvent(new Event("visibilitychange"));
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(2);
    } finally {
      dispose?.();
      vi.useRealTimers();
    }
  });

  it("hands off leadership to a sibling tab on pagehide and reclaims via focus or pageshow", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(1_000_000);
    const messages: unknown[] = [];
    const observer = new MockBroadcastChannel("t9");
    observer.onmessage = (ev) => messages.push(ev.data);

    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({ name: "t9", connect });

    const sub = spySubscriber();
    let dispose: (() => void) | undefined;
    try {
      dispose = stream.subscribe(sub);
      await flushMicrotasks();
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 });

      // Simulate pagehide handoff: local tab releases, sibling tab claims.
      window.dispatchEvent(new Event("pagehide"));
      expect(connect.mock.calls[0][0].aborted).toBe(true);
      await flushMicrotasks();
      expect(messages).toContainEqual({ t: "release", id: expect.any(String) });

      const peerClaimTs = Date.now() - 1;
      postAs("t9", { t: "claim", ts: peerClaimTs, id: "sibling" });
      await vi.advanceTimersByTimeAsync(10);
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(1);

      // Returning via pageshow (newer timestamp) reclaims from the sibling.
      await vi.advanceTimersByTimeAsync(5);
      window.dispatchEvent(new Event("pageshow"));
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(2);

      // Another tab takes over; focusing this tab reclaims once active & visible.
      postAs("t9", { t: "claim", ts: Date.now() + 50, id: "sibling-2" });
      await flushMicrotasks();
      expect(connect.mock.calls[1][0].aborted).toBe(true);

      await vi.advanceTimersByTimeAsync(100);
      await flushMicrotasks();
      window.dispatchEvent(new Event("focus"));
      // 3rd rapid reconnect within 1s triggers the 100ms baseCooldownMs pacing.
      await vi.advanceTimersByTimeAsync(100);
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(3);
    } finally {
      dispose?.();
      observer.close();
      vi.useRealTimers();
    }
  });

  it("keeps streaming without reloading across brief visibility dips within hiddenGraceMs", async () => {
    vi.useFakeTimers();
    const hidden = stubDocumentHidden(false);
    const messages: unknown[] = [];
    const observer = new MockBroadcastChannel("t10");
    observer.onmessage = (ev) => messages.push(ev.data);

    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({
      name: "t10",
      connect,
      hiddenGraceMs: 200,
    });

    const sub = spySubscriber();
    let dispose: (() => void) | undefined;
    try {
      dispose = stream.subscribe(sub);
      await flushMicrotasks();
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 });
      expect(messages.length).toBe(1); // initial claim
      const resyncsAfterStart = sub.onConnectOrResync.mock.calls.length;

      for (let i = 0; i < 10; i++) {
        hidden.set(true);
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(2);
        hidden.set(false);
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(2);
      }
      await flushMicrotasks();

      expect(connect.mock.calls[0][0].aborted).toBe(false);
      expect(connect).toHaveBeenCalledTimes(1);
      expect(sub.onConnectOrResync).toHaveBeenCalledTimes(resyncsAfterStart);
      expect(messages.length).toBe(1); // no redundant claim spam
    } finally {
      dispose?.();
      observer.close();
      vi.useRealTimers();
    }
  });

  it("prevents tight reconnect or claim busy-loops on rapid pagehide/pageshow and visibilitychange events", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(1_000_000);
    const messages: unknown[] = [];
    const observer = new MockBroadcastChannel("t11");
    observer.onmessage = (ev) => messages.push(ev.data);

    const connect = streamOf({ id: 1 });
    const stream = createTabStream<Msg>({
      name: "t11",
      connect,
      hiddenGraceMs: 0,
    });

    const sub = spySubscriber();
    let dispose: (() => void) | undefined;
    try {
      dispose = stream.subscribe(sub);
      await flushMicrotasks();
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 1 });
      expect(messages.length).toBe(1); // initial claim

      // Duplicate pageshow / focus events while already active must be no-ops.
      for (let i = 0; i < 20; i++) {
        window.dispatchEvent(new Event("pageshow"));
        window.dispatchEvent(new Event("focus"));
      }
      await vi.advanceTimersByTimeAsync(10);
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(1);
      expect(messages.length).toBe(1);

      // 1. Synchronous burst of pagehide/pageshow pairs + duplicate events.
      for (let i = 0; i < 20; i++) {
        window.dispatchEvent(new Event("pagehide"));
        window.dispatchEvent(new Event("pagehide"));
        window.dispatchEvent(new Event("pageshow"));
        window.dispatchEvent(new Event("pageshow"));
      }
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(2);
      // Duplicate pagehide/pageshow in each iteration must not double-broadcast.
      expect(messages.length).toBe(41);

      // 2. Async rapid pagehide/pageshow flap storm across ticks.
      const countBeforeAsyncBurst = connect.mock.calls.length;
      for (let i = 0; i < 20; i++) {
        window.dispatchEvent(new Event("pagehide"));
        await vi.advanceTimersByTimeAsync(2);
        window.dispatchEvent(new Event("pageshow"));
        await vi.advanceTimersByTimeAsync(2);
      }
      await vi.advanceTimersByTimeAsync(150);
      await flushMicrotasks();
      expect(sub.onMessage.mock.calls.length).toBeGreaterThan(
        countBeforeAsyncBurst,
      );
      // Cooldown must absorb the storm instead of reconnecting 20 times.
      expect(connect.mock.calls.length - countBeforeAsyncBurst).toBeLessThanOrEqual(
        4,
      );

      // 3. Rapid visibilitychange toggles with hiddenGraceMs: 0 must also stay bounded.
      const hidden = stubDocumentHidden(false);
      const countBeforeVisBurst = connect.mock.calls.length;
      for (let i = 0; i < 15; i++) {
        hidden.set(true);
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(2);
        hidden.set(false);
        document.dispatchEvent(new Event("visibilitychange"));
        await vi.advanceTimersByTimeAsync(2);
      }
      await vi.advanceTimersByTimeAsync(150);
      await flushMicrotasks();
      expect(sub.onMessage.mock.calls.length).toBeGreaterThan(
        countBeforeVisBurst,
      );
      expect(connect.mock.calls.length - countBeforeVisBurst).toBeLessThanOrEqual(
        4,
      );

      // If a rapid burst ends on pagehide, no lingering timer reconnects it.
      const countBeforeFinalHide = connect.mock.calls.length;
      window.dispatchEvent(new Event("pagehide"));
      expect(connect.mock.calls.at(-1)![0].aborted).toBe(true);
      await vi.advanceTimersByTimeAsync(150);
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(countBeforeFinalHide);
    } finally {
      dispose?.();
      observer.close();
      vi.useRealTimers();
    }
  });

  it("applies capped exponential backoff on consecutive failures", async () => {
    vi.useFakeTimers();
    let attempt = 0;
    const connect = vi.fn((signal: AbortSignal) => (async function* () {
      const n = ++attempt;
      if (n <= 3) throw new Error(`fail-${n}`);
      yield { id: n };
      await openUntilAborted(signal);
    })());
    const stream = createTabStream<Msg>({ name: "t-exp-backoff", connect, backoffMs: 1_000 });
    const sub = spySubscriber();
    const dispose = stream.subscribe(sub);
    try {
      await flushMicrotasks();
      expect(connect).toHaveBeenCalledTimes(1);
      for (const [wait, expected] of [[999, 1], [1, 2], [1_500, 2], [500, 3], [3_500, 3], [500, 4]] as const) {
        await vi.advanceTimersByTimeAsync(wait);
        await flushMicrotasks();
        expect(connect).toHaveBeenCalledTimes(expected);
      }
      expect(sub.onMessage).toHaveBeenCalledWith({ id: 4 });
    } finally {
      dispose();
      vi.useRealTimers();
    }
  });
});
