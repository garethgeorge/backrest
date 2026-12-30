import { create } from "@bufbuild/protobuf";
import { describe, expect, it, vi } from "vitest";
import {
  Operation,
  OperationEventType,
  OperationListSchema,
  OperationSchema,
  OperationStatus,
} from "../../gen/ts/v1/operations_pb";
import {
  GetOperationsRequestSchema,
  OpSelectorSchema,
} from "../../gen/ts/v1/service_pb";
import { backrestService } from "./client";
import { getStatusForSelector, matchSelector, OplogState, syncStateFromRequest } from "./logState";
import { operationsStream } from "./oplog";

const makeSnapOp = (
  id: bigint,
  flowId: bigint,
  snapshotId: string,
  status = OperationStatus.STATUS_SUCCESS,
): Operation =>
  create(OperationSchema, {
    id,
    flowId,
    repoId: "repo1",
    repoGuid: "guid1",
    planId: "plan1",
    instanceId: "inst1",
    unixTimeStartMs: 1_700_000_000_000n,
    unixTimeEndMs: 1_700_000_001_000n,
    status,
    snapshotId,
    op: {
      case: "operationIndexSnapshot",
      value: {
        snapshot: {
          id: snapshotId,
          unixTimeMs: 1_700_000_000_000n,
        },
      },
    },
  });

describe("OplogState", () => {
  it("retains sibling duplicate ops so deleting one does not erase the snapshot from state", () => {
    const state = new OplogState();
    const op1 = makeSnapOp(1n, 1n, "snap-1");
    const op2 = makeSnapOp(2n, 1n, "snap-1");

    state.add(op1, op2);
    expect(state.getAll().map((o) => o.id)).toEqual([1n, 2n]);

    state.removeIDs(1n);
    expect(state.getAll().map((o) => o.id)).toEqual([2n]);
    expect(state.getByFlowID(1n)?.map((o) => o.id)).toEqual([2n]);
  });

  it("moves an operation across byFlowID buckets and notifies both flows when flowId changes", () => {
    const state = new OplogState();
    const events: { flowIDs: bigint[]; event: OperationEventType }[] = [];
    state.subscribe((_ids, flowIDs, event) => {
      events.push({ flowIDs, event });
    });

    const initial = makeSnapOp(10n, 10n, "snap-x");
    state.add(initial);
    expect(state.getByFlowID(10n)?.map((o) => o.id)).toEqual([10n]);

    const relinked = makeSnapOp(10n, 20n, "snap-x");
    state.add(relinked);

    expect(state.getByFlowID(10n)).toBeUndefined();
    expect(state.getByFlowID(20n)?.map((o) => o.id)).toEqual([10n]);
    expect(events[1].flowIDs).toEqual(expect.arrayContaining([10n, 20n]));
  });

  it("removes freshly deserialized operations from byFlowID when they no longer match filter", () => {
    const state = new OplogState(
      (op) => op.status !== OperationStatus.STATUS_SYSTEM_CANCELLED,
    );

    const op1 = makeSnapOp(5n, 5n, "snap-y", OperationStatus.STATUS_PENDING);
    state.add(op1);
    expect(state.getByFlowID(5n)).toHaveLength(1);

    // Distinct object instance with same id failing filter.
    const cancelledCopy = makeSnapOp(
      5n,
      5n,
      "snap-y",
      OperationStatus.STATUS_SYSTEM_CANCELLED,
    );
    state.add(cancelledCopy);

    expect(state.getByID(5n)).toBeUndefined();
    expect(state.getByFlowID(5n)).toBeUndefined();
  });

  it("does not notify subscribers when removeIDs matches nothing", () => {
    const state = new OplogState();
    let calls = 0;
    state.subscribe(() => {
      calls++;
    });

    state.removeIDs(999n);
    expect(calls).toBe(0);
  });

  it("ignores untracked filtered ops and replaces atomically", () => {
    const state = new OplogState((op) => op.status !== OperationStatus.STATUS_SYSTEM_CANCELLED);
    const events: [bigint[], OperationEventType][] = [];
    state.subscribe((ids, _f, ev) => events.push([ids, ev]));
    state.add(makeSnapOp(99n, 99n, "z", OperationStatus.STATUS_SYSTEM_CANCELLED));
    state.replace();
    expect(events).toEqual([]);
    state.replace(makeSnapOp(1n, 1n, "s1"));
    state.replace(makeSnapOp(2n, 2n, "s2"));
    expect(events).toHaveLength(2);
    expect(events[1][0]).toEqual([1n, 2n]);
    expect(state.getAll().map((o) => o.id)).toEqual([2n]);
  });
});

describe("syncStateFromRequest & getStatusForSelector", () => {
  it("ignores stale responses, post-unmount errors, and handles flowId 0n", async () => {
    let res1!: (v: any) => void, res2!: (v: any) => void, rej3!: (e: Error) => void;
    vi.mocked(backrestService.getOperations)
      .mockImplementationOnce(() => new Promise((r) => { res1 = r; }))
      .mockImplementationOnce(() => new Promise((r) => { res2 = r; }))
      .mockImplementationOnce(() => new Promise((_r, j) => { rej3 = j; }));
    let onResync!: () => void;
    const subSpy = vi.spyOn(operationsStream, "subscribe").mockImplementation((sub) => { onResync = sub.onConnectOrResync; onResync(); return () => {}; });
    try {
      const state = new OplogState();
      const onError = vi.fn();
      const unsub = syncStateFromRequest(state, create(GetOperationsRequestSchema, {}), onError);
      onResync();
      res2(create(OperationListSchema, { operations: [makeSnapOp(2n, 2n, "s2")] }));
      await Promise.resolve(); await Promise.resolve();
      expect(state.getAll().map((o) => o.id)).toEqual([2n]);
      res1(create(OperationListSchema, { operations: [makeSnapOp(1n, 1n, "s1")] }));
      await Promise.resolve(); await Promise.resolve();
      onResync();
      expect(state.getAll().map((o) => o.id)).toEqual([2n]);
      unsub();
      rej3(new Error("boom"));
      await Promise.resolve(); await Promise.resolve();
      expect(onError).not.toHaveBeenCalled();
    } finally { subSpy.mockRestore(); }
    const err0 = makeSnapOp(1n, 0n, "s0", OperationStatus.STATUS_ERROR);
    const ok0 = create(OperationSchema, { ...makeSnapOp(2n, 0n, "s0", OperationStatus.STATUS_SUCCESS), unixTimeStartMs: 1_700_000_010_000n });
    const err5 = create(OperationSchema, { ...makeSnapOp(3n, 5n, "s5", OperationStatus.STATUS_ERROR), unixTimeStartMs: 1_699_000_000_000n });
    vi.mocked(backrestService.getOperations).mockResolvedValueOnce(create(OperationListSchema, { operations: [ok0, err0, err5] }));
    expect(await getStatusForSelector(create(OpSelectorSchema, {}))).toBe(OperationStatus.STATUS_ERROR);
  });
});

describe("matchSelector", () => {
  const makeInitOp = (
    id: bigint,
    repoId: string,
    repoGuid: string,
    instanceId = "inst1",
    modno = 1n,
  ): Operation =>
    create(OperationSchema, {
      id,
      flowId: id,
      modno,
      repoId,
      repoGuid,
      planId: "_system_",
      instanceId,
      unixTimeStartMs: 1_700_000_000_000n,
      status: OperationStatus.STATUS_PENDING,
      op: {
        case: "operationInitialize",
        value: {},
      },
    });

  it("matches and isolates pending repo operations by repoId and empty repoGuid", () => {
    const pendingA = makeInitOp(1n, "pending-a", "", "inst1");
    const pendingB = makeInitOp(2n, "pending-b", "", "inst1");
    const activeA = makeInitOp(3n, "pending-a", "guid-a", "inst1");
    const otherInstA = makeInitOp(4n, "pending-a", "", "inst2");

    const selector = create(OpSelectorSchema, {
      instanceId: "inst1",
      repoGuid: "",
      repoId: "pending-a",
    });

    expect(matchSelector(selector, pendingA)).toBe(true);
    expect(matchSelector(selector, pendingB)).toBe(false);
    expect(matchSelector(selector, activeA)).toBe(false);
    expect(matchSelector(selector, otherInstA)).toBe(false);
  });

  it("matches by repoId alone", () => {
    const opA = makeInitOp(1n, "repo-a", "guid-a");
    const opB = makeInitOp(2n, "repo-b", "guid-b");
    const selector = create(OpSelectorSchema, { repoId: "repo-a" });

    expect(matchSelector(selector, opA)).toBe(true);
    expect(matchSelector(selector, opB)).toBe(false);
  });

  it("ignores optional fields explicitly set to undefined", () => {
    const op = makeInitOp(1n, "pending-a", "", "inst1");
    const selector = create(OpSelectorSchema, {
      instanceId: undefined,
      repoGuid: "",
      repoId: "pending-a",
    });

    expect(matchSelector(selector, op)).toBe(true);
  });

  it("filters by modnoGte", () => {
    const opLow = makeInitOp(1n, "repo-a", "guid-a", "inst1", 5n);
    const opEq = makeInitOp(2n, "repo-a", "guid-a", "inst1", 10n);
    const opHigh = makeInitOp(3n, "repo-a", "guid-a", "inst1", 15n);
    const selector = create(OpSelectorSchema, { modnoGte: 10n });

    expect(matchSelector(selector, opLow)).toBe(false);
    expect(matchSelector(selector, opEq)).toBe(true);
    expect(matchSelector(selector, opHigh)).toBe(true);
  });
});
