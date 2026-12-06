import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  Operation,
  OperationEventType,
  OperationSchema,
  OperationStatus,
} from "../../gen/ts/v1/operations_pb";
import { OplogState } from "./logState";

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
});
