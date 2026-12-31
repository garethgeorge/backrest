import {
  Operation,
  OperationEventType,
  OperationStatus,
} from "../../gen/ts/v1/operations_pb";
import {
  GetOperationsRequest,
  GetOperationsRequestSchema,
  OpSelector,
} from "../../gen/ts/v1/service_pb";
import { getOperations, operationsStream } from "./oplog";
import { create } from "@bufbuild/protobuf";

type Subscriber = (
  ids: bigint[],
  flowIDs: bigint[],
  event: OperationEventType,
) => void;

export const syncStateFromRequest = (
  state: OplogState,
  req: GetOperationsRequest,
  onError?: (e: Error) => void,
  onInitialLoad?: () => void,
): (() => void) => {
  let cancelled = false;
  let loadSeq = 0;

  // The stream carries only deltas, which may have gaps across a connect or
  // resync, so (re)load the full set from the API and replace state atomically.
  const load = () => {
    const seq = ++loadSeq;
    getOperations(req)
      .then((res) => {
        if (cancelled || seq !== loadSeq) return;
        state.replace(...res);
        onInitialLoad?.();
      })
      .catch((e) => {
        if (cancelled || seq !== loadSeq) return;
        onError?.(e);
        onInitialLoad?.();
      });
  };

  const unsubscribe = operationsStream.subscribe({
    onMessage: (event) => {
      if (cancelled) return;
      switch (event.event.case) {
        case "createdOperations":
        case "updatedOperations": {
          let ops = event.event.value.operations;
          if (req.selector) {
            ops = ops.filter((op) => matchSelector(req.selector!, op));
          }
          state.add(...ops);
          break;
        }
        case "deletedOperations":
          state.removeIDs(...event.event.value.values);
          break;
      }
    },
    onConnectOrResync: load,
  });

  return () => {
    cancelled = true;
    loadSeq++;
    unsubscribe();
  };
};

// getStatus returns the status of the last N operations that belong to a single snapshot.
const getStatus = async (req: GetOperationsRequest) => {
  let ops = await getOperations(req);
  ops.sort((a, b) => {
    return Number(b.unixTimeStartMs - a.unixTimeStartMs);
  });

  let flowID: bigint | undefined = undefined;
  for (const op of ops) {
    if (
      op.status === OperationStatus.STATUS_PENDING ||
      op.status === OperationStatus.STATUS_SYSTEM_CANCELLED ||
      op.op.case === "operationRunHook"
    ) {
      continue;
    }
    if (flowID === undefined) {
      flowID = op.flowId;
    } else if (flowID !== op.flowId) {
      break;
    }
    if (op.status !== OperationStatus.STATUS_SUCCESS) {
      return op.status;
    }
  }
  return OperationStatus.STATUS_SUCCESS;
};

export const getStatusForSelector = async (sel: OpSelector) => {
  const req = create(GetOperationsRequestSchema, {
    selector: sel,
    lastN: BigInt(20),
  });
  return await getStatus(req);
};

export class OplogState {
  private byID: Map<bigint, Operation> = new Map();
  private byFlowID: Map<bigint, Operation[]> = new Map();

  private subscribers: Set<Subscriber> = new Set();

  constructor(private filter: (op: Operation) => boolean = () => true) {}

  public subscribe(subscriber: Subscriber) {
    this.subscribers.add(subscriber);
  }

  public unsubscribe(subscriber: Subscriber) {
    this.subscribers.delete(subscriber);
  }

  public reset() {
    const idsRemoved = Array.from(this.byID.keys());
    const flowIDsRemoved = Array.from(this.byFlowID.keys());
    this.byID.clear();
    this.byFlowID.clear();

    for (let subscriber of this.subscribers) {
      subscriber(idsRemoved, flowIDsRemoved, OperationEventType.EVENT_DELETED);
    }
  }

  public replace(...ops: Operation[]) {
    const ids = new Set(this.byID.keys());
    const flowIDs = new Set(this.byFlowID.keys());
    this.byID.clear();
    this.byFlowID.clear();
    for (const op of ops) {
      if (!this.filter(op)) continue;
      ids.add(op.id);
      flowIDs.add(op.flowId);
      this.addHelper(op);
    }
    if (ids.size === 0 && flowIDs.size === 0) return;
    const ev = this.byID.size > 0 ? OperationEventType.EVENT_CREATED : OperationEventType.EVENT_DELETED;
    for (const sub of this.subscribers) sub(Array.from(ids), Array.from(flowIDs), ev);
  }

  public getByFlowID(flowID: bigint): Operation[] | undefined {
    return this.byFlowID.get(flowID);
  }

  public getByID(id: bigint): Operation | undefined {
    return this.byID.get(id);
  }

  public getAll(): Operation[] {
    return Array.from(this.byID.values());
  }

  public add(...ops: Operation[]) {
    const idsRemoved: bigint[] = [];
    const ids: bigint[] = [];
    const flowIDsRemoved = new Set<bigint>();
    const flowIDs = new Set<bigint>();
    for (let op of ops) {
      const prev = this.byID.get(op.id);
      if (!this.filter(op)) {
        if (prev !== undefined) {
          idsRemoved.push(op.id);
          flowIDsRemoved.add(prev.flowId);
          this.removeHelper(op);
        }
      } else {
        if (prev && prev.flowId !== op.flowId) {
          flowIDs.add(prev.flowId);
        }
        ids.push(op.id);
        flowIDs.add(op.flowId);
        this.addHelper(op);
      }
    }

    if (idsRemoved.length > 0) {
      for (let subscriber of this.subscribers) {
        subscriber(
          idsRemoved,
          Array.from(flowIDsRemoved),
          OperationEventType.EVENT_DELETED,
        );
      }
    }
    if (ids.length > 0) {
      for (let subscriber of this.subscribers) {
        subscriber(ids, Array.from(flowIDs), OperationEventType.EVENT_CREATED);
      }
    }
  }

  public removeIDs(...ids: bigint[]) {
    const ops: Operation[] = [];
    for (let id of ids) {
      let op = this.byID.get(id);
      if (op) {
        ops.push(op);
      }
    }
    this.remove(...ops);
  }

  public remove(...ops: Operation[]) {
    const ids: bigint[] = [];
    const flowIDs = new Set<bigint>();
    for (let op of ops) {
      ids.push(op.id);
      flowIDs.add(op.flowId);
      this.removeHelper(op);
    }
    if (ids.length === 0) return;

    for (let subscriber of this.subscribers) {
      subscriber(ids, Array.from(flowIDs), OperationEventType.EVENT_DELETED);
    }
  }

  private addHelper(op: Operation) {
    const prev = this.byID.get(op.id);
    if (prev && prev.flowId !== op.flowId) {
      this.removeFromFlow(prev);
    }
    this.byID.set(op.id, op);
    let ops = this.byFlowID.get(op.flowId);
    if (!ops) {
      ops = [];
      this.byFlowID.set(op.flowId, ops);
    }
    let index = ops.findIndex((o) => o.id === op.id);
    if (index !== -1) {
      ops[index] = op;
    } else {
      ops.push(op);
    }
  }

  private removeFromFlow(op: Operation) {
    let ops = this.byFlowID.get(op.flowId);
    if (ops) {
      let index = ops.findIndex((o) => o.id === op.id);
      if (index !== -1) {
        ops.splice(index, 1);
      }
      if (ops.length === 0) {
        this.byFlowID.delete(op.flowId);
      }
    }
  }

  private removeHelper(op: Operation) {
    const existing = this.byID.get(op.id);
    this.byID.delete(op.id);
    if (existing) {
      this.removeFromFlow(existing);
    } else {
      this.removeFromFlow(op);
    }
  }
}

// Defining matchers for each field in OpSelector to determine if an operation matches the selector.
// Type system asserts that a check must exist for each field in OpSelector.
const selectorFieldMatchers: {
  [K in Exclude<keyof OpSelector, "$unknown">]-?: (
    op: Operation,
    sel: OpSelector,
  ) => boolean;
} = {
  planId: (op, sel) => op.planId === sel.planId,
  repoGuid: (op, sel) => op.repoGuid === sel.repoGuid,
  repoId: (op, sel) => op.repoId === sel.repoId,
  flowId: (op, sel) => op.flowId === sel.flowId,
  instanceId: (op, sel) => op.instanceId === sel.instanceId,
  snapshotId: (op, sel) => op.snapshotId === sel.snapshotId,
  originalInstanceKeyid: (op, sel) =>
    op.originalInstanceKeyid === sel.originalInstanceKeyid,
  modnoGte: (op, sel) => sel.modnoGte === undefined || op.modno >= sel.modnoGte,
  ids: (op: Operation, sel: OpSelector) =>
    sel.ids.length === 0 || sel.ids.includes(op.id),
  ["$typeName"]: (op: Operation, sel: OpSelector): boolean => true, // $typeName is a proto property that isn't used for matching
};

export const matchSelector = (selector: OpSelector, op: Operation): boolean => {
  for (const key in selector) {
    const k = key as Exclude<keyof OpSelector, "$unknown">;
    if (selector[k] === undefined) {
      continue;
    }
    const matcher = selectorFieldMatchers[k];
    if (matcher && !matcher(op, selector)) {
      return false;
    }
  }
  return true;
};
