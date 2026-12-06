// @vitest-environment node
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  Operation,
  OperationBackupSchema,
  OperationIndexSnapshotSchema,
  OperationSchema,
  OperationStatus,
} from "../../gen/ts/v1/operations_pb";
import {
  DisplayType,
  deduplicateFlowsForDisplay,
  deduplicateSnapshotOperations,
  displayInfoForFlow,
  shouldPreferIndexSnapshotOp,
} from "./flowDisplayAggregator";

describe("displayInfoForFlow", () => {
  const makeForgotBackupOp = (snapshotForgot = false) =>
    create(OperationSchema, {
      id: 1n,
      flowId: 1n,
      planId: "plan1",
      repoId: "repo1",
      instanceId: "inst1",
      snapshotId: "abcdef1234567890",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_060_000n,
      op: {
        case: "operationBackup",
        value: create(OperationBackupSchema, { snapshotForgot }),
      },
    });

  const makeForgotIndexOp = (forgot: boolean) =>
    create(OperationSchema, {
      id: 2n,
      flowId: 1n,
      planId: "plan1",
      repoId: "repo1",
      instanceId: "inst1",
      snapshotId: "abcdef1234567890",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_061_000n,
      unixTimeEndMs: 1_700_000_062_000n,
      op: {
        case: "operationIndexSnapshot",
        value: create(OperationIndexSnapshotSchema, { forgot }),
      },
    });

  it("shows active backup + index snapshot flow", () => {
    const info = displayInfoForFlow([makeForgotBackupOp(false), makeForgotIndexOp(false)]);
    expect(info.hidden).toBe(false);
    expect(info.type).toBe(DisplayType.BACKUP);
  });

  it("hides flow when index snapshot is marked forgot", () => {
    const info = displayInfoForFlow([makeForgotBackupOp(false), makeForgotIndexOp(true)]);
    expect(info.hidden).toBe(true);
  });

  it("keeps flow hidden after GC deletes index snapshot when backup has snapshotForgot=true", () => {
    const info = displayInfoForFlow([makeForgotBackupOp(true)]);
    expect(info.hidden).toBe(true);
  });

  it("keeps unindexed backup visible when snapshotForgot=false", () => {
    const info = displayInfoForFlow([makeForgotBackupOp(false)]);
    expect(info.hidden).toBe(false);
    expect(info.type).toBe(DisplayType.BACKUP);
  });
});

const makeIndexOp = (opts: {
  id: bigint;
  flowId?: bigint;
  snapshotId: string;
  repoGuid?: string;
  instanceId?: string;
  originalInstanceKeyid?: string;
  modno?: bigint;
  forgot?: boolean;
  startMs?: bigint;
}): Operation => {
  const startMs = opts.startMs ?? 1_700_000_000_000n;
  return create(OperationSchema, {
    id: opts.id,
    flowId: opts.flowId ?? opts.id,
    modno: opts.modno ?? 0n,
    repoId: "repo1",
    repoGuid: opts.repoGuid ?? "guid1",
    planId: "plan1",
    instanceId: opts.instanceId ?? "client-a",
    originalInstanceKeyid: opts.originalInstanceKeyid ?? "",
    unixTimeStartMs: startMs,
    unixTimeEndMs: startMs + 1000n,
    status: OperationStatus.STATUS_SUCCESS,
    snapshotId: opts.snapshotId,
    op: {
      case: "operationIndexSnapshot",
      value: {
        forgot: opts.forgot ?? false,
        snapshot: {
          id: opts.snapshotId,
          unixTimeMs: startMs,
        },
      },
    },
  });
};

const makeBackupOp = (opts: {
  id: bigint;
  flowId?: bigint;
  snapshotId?: string;
  repoGuid?: string;
  instanceId?: string;
  originalInstanceKeyid?: string;
  status?: OperationStatus;
  dryRun?: boolean;
  startMs?: bigint;
}): Operation => {
  const startMs = opts.startMs ?? 1_700_000_000_000n;
  return create(OperationSchema, {
    id: opts.id,
    flowId: opts.flowId ?? opts.id,
    repoId: "repo1",
    repoGuid: opts.repoGuid ?? "guid1",
    planId: "plan1",
    instanceId: opts.instanceId ?? "client-a",
    originalInstanceKeyid: opts.originalInstanceKeyid ?? "",
    unixTimeStartMs: startMs,
    unixTimeEndMs: startMs + 2000n,
    status: opts.status ?? OperationStatus.STATUS_SUCCESS,
    snapshotId: opts.snapshotId ?? "",
    op: {
      case: "operationBackup",
      value: {
        dryRun: opts.dryRun ?? false,
      },
    },
  });
};

const makeRestoreOp = (opts: {
  id: bigint;
  snapshotId: string;
  repoGuid?: string;
}): Operation =>
  create(OperationSchema, {
    id: opts.id,
    flowId: opts.id,
    repoId: "repo1",
    repoGuid: opts.repoGuid ?? "guid1",
    planId: "plan1",
    instanceId: "client-a",
    unixTimeStartMs: 1_700_000_050_000n,
    unixTimeEndMs: 1_700_000_055_000n,
    status: OperationStatus.STATUS_SUCCESS,
    snapshotId: opts.snapshotId,
    op: {
      case: "operationRestore",
      value: {
        path: "/",
        target: "/tmp/restore",
      },
    },
  });

describe("flowDisplayAggregator snapshot deduplication", () => {
  it("deduplicates operationIndexSnapshot rows across different flow IDs while preserving other ops and repos", () => {
    const ops = [
      makeBackupOp({ id: 1n, flowId: 1n, snapshotId: "snap-a" }),
      makeIndexOp({
        id: 2n,
        flowId: 1n,
        snapshotId: "snap-a",
        originalInstanceKeyid: "key-a",
      }),
      makeIndexOp({
        id: 3n,
        flowId: 3n,
        snapshotId: "snap-a",
        originalInstanceKeyid: "",
      }),
      makeIndexOp({
        id: 4n,
        flowId: 4n,
        snapshotId: "snap-b",
      }),
      // Same snapshotId in a different repoGuid must not collapse together.
      makeIndexOp({
        id: 5n,
        flowId: 5n,
        snapshotId: "snap-a",
        repoGuid: "guid2",
      }),
      // Failed backup attempts with empty snapshotId must all remain visible.
      makeBackupOp({
        id: 6n,
        snapshotId: "",
        status: OperationStatus.STATUS_ERROR,
      }),
      makeBackupOp({
        id: 7n,
        snapshotId: "",
        status: OperationStatus.STATUS_ERROR,
      }),
      // Multiple restores of snap-a must all remain visible.
      makeRestoreOp({ id: 8n, snapshotId: "snap-a" }),
      makeRestoreOp({ id: 9n, snapshotId: "snap-a" }),
    ];

    const deduped = deduplicateSnapshotOperations(ops);
    const ids = deduped.map((o) => o.id);

    // Keeps backup (1), remote snap-a in guid1 (2) over local duplicate (3),
    // snap-b (4), snap-a in guid2 (5), both failed backups (6, 7), both restores (8, 9).
    expect(ids).toEqual([1n, 2n, 4n, 5n, 6n, 7n, 8n, 9n]);
  });

  it("deduplicates same-flow index snapshots inside displayInfoForFlow without mutating input", () => {
    const input = [
      makeIndexOp({ id: 10n, flowId: 1n, snapshotId: "snap-1", originalInstanceKeyid: "" }),
      makeBackupOp({ id: 1n, flowId: 1n, snapshotId: "snap-1" }),
      makeIndexOp({ id: 11n, flowId: 1n, snapshotId: "snap-1", originalInstanceKeyid: "key-a" }),
    ];
    const originalOrder = input.map((o) => o.id);

    const info = displayInfoForFlow(input);

    expect(input.map((o) => o.id)).toEqual(originalOrder);
    expect(info.type).toBe(DisplayType.BACKUP);
    expect(info.operations.map((o) => o.id)).toEqual([1n, 11n]);
  });

  it("deduplicates cross-flow snapshot entries and attaches unlinked index snapshot to its backup flow", () => {
    const backupFlow = displayInfoForFlow([
      makeBackupOp({ id: 10n, flowId: 10n, snapshotId: "snap-1" }),
    ]);
    const unlinkedSnapFlow = displayInfoForFlow([
      makeIndexOp({ id: 20n, flowId: 20n, snapshotId: "snap-1" }),
    ]);
    const extraSnapFlow = displayInfoForFlow([
      makeIndexOp({ id: 30n, flowId: 30n, snapshotId: "snap-1", originalInstanceKeyid: "key-a" }),
    ]);
    const distinctFailed1 = displayInfoForFlow([
      makeBackupOp({ id: 40n, snapshotId: "", status: OperationStatus.STATUS_ERROR }),
    ]);
    const distinctFailed2 = displayInfoForFlow([
      makeBackupOp({ id: 41n, snapshotId: "", status: OperationStatus.STATUS_ERROR }),
    ]);
    const restore1 = displayInfoForFlow([makeRestoreOp({ id: 50n, snapshotId: "snap-1" })]);
    const restore2 = displayInfoForFlow([makeRestoreOp({ id: 51n, snapshotId: "snap-1" })]);

    const deduped = deduplicateFlowsForDisplay([
      backupFlow,
      unlinkedSnapFlow,
      extraSnapFlow,
      distinctFailed1,
      distinctFailed2,
      restore1,
      restore2,
    ]);

    expect(deduped).toHaveLength(5);
    const backupResult = deduped.find((f) => f.flowID === 10n);
    expect(backupResult).toBeDefined();
    expect(backupResult!.type).toBe(DisplayType.BACKUP);
    // Remote index op (id=30n) is attached to the backup flow so SnapshotBrowser & Forget work.
    expect(backupResult!.operations.map((o) => o.id)).toEqual([10n, 30n]);
    expect(deduped.some((f) => f.flowID === 20n || f.flowID === 30n)).toBe(false);
    expect(deduped.some((f) => f.flowID === 40n)).toBe(true);
    expect(deduped.some((f) => f.flowID === 41n)).toBe(true);
    expect(deduped.some((f) => f.flowID === 50n)).toBe(true);
    expect(deduped.some((f) => f.flowID === 51n)).toBe(true);
  });

  it("hides a forgotten snapshot even when a stale non-forgotten duplicate flow exists", () => {
    const forgottenFlow = displayInfoForFlow([
      makeBackupOp({ id: 10n, flowId: 10n, snapshotId: "snap-gone" }),
      makeIndexOp({ id: 11n, flowId: 10n, snapshotId: "snap-gone", forgot: true, modno: 5n }),
    ]);
    const staleDuplicateFlow = displayInfoForFlow([
      makeIndexOp({ id: 20n, flowId: 20n, snapshotId: "snap-gone", forgot: false, modno: 2n }),
    ]);
    const liveSnapshotFlow = displayInfoForFlow([
      makeIndexOp({ id: 30n, flowId: 30n, snapshotId: "snap-live", forgot: false }),
    ]);

    const deduped = deduplicateFlowsForDisplay([
      forgottenFlow,
      staleDuplicateFlow,
      liveSnapshotFlow,
    ]);

    expect(deduped.map((f) => f.snapshotID)).toEqual(["snap-live"]);
  });

  it("does not resurface a GC'd snapshotForgot backup flow alongside a stale un-marked duplicate", () => {
    const forgottenBackupOnly = displayInfoForFlow([
      create(OperationSchema, {
        id: 10n,
        flowId: 10n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "client-a",
        unixTimeStartMs: 1_700_000_000_000n,
        unixTimeEndMs: 1_700_000_002_000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId: "snap-gc-forgot",
        op: {
          case: "operationBackup",
          value: { snapshotForgot: true },
        },
      }),
    ]);
    const staleUnmarkedIndex = displayInfoForFlow([
      makeIndexOp({
        id: 20n,
        flowId: 20n,
        snapshotId: "snap-gc-forgot",
        forgot: false,
      }),
    ]);

    const deduped = deduplicateFlowsForDisplay([
      forgottenBackupOnly,
      staleUnmarkedIndex,
    ]);
    expect(deduped).toEqual([]);
  });

  it("recomputes flow status when replacing a stale operationIndexSnapshot on a backup flow", () => {
    const backupWithStaleErrorIndex = displayInfoForFlow([
      makeBackupOp({
        id: 10n,
        flowId: 10n,
        snapshotId: "snap-status",
        status: OperationStatus.STATUS_SUCCESS,
      }),
      create(OperationSchema, {
        ...makeIndexOp({
          id: 11n,
          flowId: 10n,
          snapshotId: "snap-status",
          originalInstanceKeyid: "",
        }),
        status: OperationStatus.STATUS_ERROR,
      }),
    ]);
    expect(backupWithStaleErrorIndex.status).toBe(OperationStatus.STATUS_ERROR);

    const healthyCanonicalIndex = displayInfoForFlow([
      makeIndexOp({
        id: 20n,
        flowId: 20n,
        snapshotId: "snap-status",
        originalInstanceKeyid: "key-a",
      }),
    ]);

    const deduped = deduplicateFlowsForDisplay([
      backupWithStaleErrorIndex,
      healthyCanonicalIndex,
    ]);
    expect(deduped).toHaveLength(1);
    expect(deduped[0].status).toBe(OperationStatus.STATUS_SUCCESS);
    expect(deduped[0].operations.map((o) => o.id)).toEqual([10n, 20n]);
  });

  it("prefers forgot=true even when it has a lower modno on the same instance", () => {
    const forgotLowModno = makeIndexOp({
      id: 1n,
      flowId: 1n,
      snapshotId: "snap-forgot",
      originalInstanceKeyid: "key-a",
      forgot: true,
      modno: 2n,
    });
    const unforgotHighModno = makeIndexOp({
      id: 2n,
      flowId: 2n,
      snapshotId: "snap-forgot",
      originalInstanceKeyid: "key-a",
      forgot: false,
      modno: 10n,
    });

    expect(shouldPreferIndexSnapshotOp(forgotLowModno, unforgotHighModno)).toBe(true);
    expect(shouldPreferIndexSnapshotOp(unforgotHighModno, forgotLowModno)).toBe(false);

    const dedupedA = deduplicateSnapshotOperations([forgotLowModno, unforgotHighModno]);
    const dedupedB = deduplicateSnapshotOperations([unforgotHighModno, forgotLowModno]);
    expect(dedupedA.map((o) => o.id)).toEqual([1n]);
    expect(dedupedB.map((o) => o.id)).toEqual([1n]);

    const flowDeduped = deduplicateFlowsForDisplay([
      displayInfoForFlow([unforgotHighModno]),
      displayInfoForFlow([forgotLowModno]),
    ]);
    expect(flowDeduped).toEqual([]);
  });

  it("is strictly transitive and order-independent across 3+ duplicates from different instances", () => {
    const opA = makeIndexOp({
      id: 1n,
      flowId: 1n,
      snapshotId: "snap-multi",
      instanceId: "client-a",
      originalInstanceKeyid: "key-a",
      modno: 5n,
      forgot: false,
    });
    const opB = makeIndexOp({
      id: 2n,
      flowId: 2n,
      snapshotId: "snap-multi",
      instanceId: "client-a",
      originalInstanceKeyid: "key-a",
      modno: 10n,
      forgot: false,
    });
    const opC = makeIndexOp({
      id: 3n,
      flowId: 3n,
      snapshotId: "snap-multi",
      instanceId: "client-b",
      originalInstanceKeyid: "key-b",
      modno: 1n,
      forgot: false,
    });
    const opD = makeIndexOp({
      id: 4n,
      flowId: 4n,
      snapshotId: "snap-multi",
      instanceId: "hub",
      originalInstanceKeyid: "",
      modno: 99n,
      forgot: false,
    });

    const all = [opA, opB, opC, opD];
    const permutations: Operation[][] = [
      [opA, opB, opC, opD],
      [opD, opC, opB, opA],
      [opB, opC, opA, opD],
      [opC, opD, opA, opB],
      [opA, opC, opD, opB],
      [opD, opA, opC, opB],
    ];

    // key-a < key-b, and within key-a modno 10n > 5n, so opB (id=2n) must win in every order.
    for (const perm of permutations) {
      expect(deduplicateSnapshotOperations(perm).map((o) => o.id)).toEqual([2n]);
      const flowWinner = deduplicateFlowsForDisplay(
        perm.map((op) => displayInfoForFlow([op])),
      );
      expect(flowWinner.map((f) => f.flowID)).toEqual([2n]);
    }

    // Verify strict irreflexivity and antisymmetry across all pairs.
    for (const x of all) {
      expect(shouldPreferIndexSnapshotOp(x, x)).toBe(false);
      for (const y of all) {
        if (x.id !== y.id) {
          expect(
            shouldPreferIndexSnapshotOp(x, y) !== shouldPreferIndexSnapshotOp(y, x),
          ).toBe(true);
        }
      }
    }
  });
});
