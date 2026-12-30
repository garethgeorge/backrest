// @vitest-environment node
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  OperationBackupSchema,
  OperationIndexSnapshotSchema,
  OperationInitialize_Action,
  OperationInitializeSchema,
  OperationSchema,
  OperationStatus,
  OperationUnlockSchema,
} from "../../gen/ts/v1/operations_pb";
import {
  DisplayType,
  displayInfoForFlow,
  displayTypeToString,
  getTypeForDisplay,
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
    const info = displayInfoForFlow([
      makeForgotBackupOp(false),
      makeForgotIndexOp(false),
    ]);
    expect(info.hidden).toBe(false);
    expect(info.type).toBe(DisplayType.BACKUP);
  });

  it("hides flow when index snapshot is marked forgot", () => {
    const info = displayInfoForFlow([
      makeForgotBackupOp(false),
      makeForgotIndexOp(true),
    ]);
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

  it("does not mutate input ops and resolves snapshotID from non-first ops", () => {
    const backupWithoutSnap = create(OperationSchema, {
      id: 1n,
      flowId: 1n,
      planId: "plan1",
      repoId: "repo1",
      instanceId: "inst1",
      snapshotId: "",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_060_000n,
      op: {
        case: "operationBackup",
        value: create(OperationBackupSchema, {}),
      },
    });
    const indexOp = makeForgotIndexOp(false);
    const input = [indexOp, backupWithoutSnap];
    const inputOrder = input.map((o) => o.id);

    const info = displayInfoForFlow(input);

    expect(input.map((o) => o.id)).toEqual(inputOrder);
    expect(info.operations.map((o) => o.id)).toEqual([1n, 2n]);
    expect(info.snapshotID).toBe("abcdef1234567890");
    expect(info.type).toBe(DisplayType.BACKUP);
  });

  it("prefers operationBackup as primary op even when an earlier index snapshot has a lower ID", () => {
    const earlierIndex = create(OperationSchema, {
      id: 1n,
      flowId: 2n,
      planId: "plan1",
      repoId: "repo1",
      instanceId: "inst1",
      snapshotId: "abcdef1234567890",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_061_000n,
      unixTimeEndMs: 1_700_000_062_000n,
      op: {
        case: "operationIndexSnapshot",
        value: create(OperationIndexSnapshotSchema, { forgot: false }),
      },
    });
    const laterBackup = create(OperationSchema, {
      id: 2n,
      flowId: 2n,
      planId: "plan1",
      repoId: "repo1",
      instanceId: "inst1",
      snapshotId: "abcdef1234567890",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_060_000n,
      op: {
        case: "operationBackup",
        value: create(OperationBackupSchema, { snapshotForgot: false }),
      },
    });

    const info = displayInfoForFlow([earlierIndex, laterBackup]);

    expect(info.type).toBe(DisplayType.BACKUP);
    expect(info.displayTime).toBe(1_700_000_000_000);
    expect(info.operations.map((o) => o.id)).toEqual([1n, 2n]);
  });

  it("maps operationUnlock and operationInitialize display types and strings", () => {
    const unlockOp = create(OperationSchema, {
      id: 10n,
      flowId: 10n,
      planId: "_system_",
      repoId: "repo1",
      instanceId: "inst1",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_002_000n,
      op: {
        case: "operationUnlock",
        value: create(OperationUnlockSchema, { outputLogref: "u-1" }),
      },
    });
    const initOp = create(OperationSchema, {
      id: 11n,
      flowId: 11n,
      planId: "_system_",
      repoId: "repo1",
      instanceId: "inst1",
      status: OperationStatus.STATUS_SUCCESS,
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_002_000n,
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          action: OperationInitialize_Action.INITIALIZED,
          repositoryId: "abcdef1234567890",
          repositoryUri: "/srv/repo1",
          outputLogref: "i-1",
        }),
      },
    });

    expect(getTypeForDisplay(unlockOp)).toBe(DisplayType.UNLOCK);
    expect(displayTypeToString(DisplayType.UNLOCK)).toBe("Unlock");
    expect(displayInfoForFlow([unlockOp]).type).toBe(DisplayType.UNLOCK);

    expect(getTypeForDisplay(initOp)).toBe(DisplayType.INITIALIZE);
    expect(displayTypeToString(DisplayType.INITIALIZE)).toBe("Initialize");
    expect(displayInfoForFlow([initOp]).type).toBe(DisplayType.INITIALIZE);
  });

  it("enforces status precedence (INPROGRESS > ERROR > WARNING)", () => {
    const err = create(OperationSchema, { ...makeForgotBackupOp(false), id: 1n, status: OperationStatus.STATUS_ERROR });
    const warn = create(OperationSchema, { ...makeForgotIndexOp(false), id: 2n, status: OperationStatus.STATUS_WARNING });
    const prog = create(OperationSchema, { ...makeForgotIndexOp(false), id: 3n, status: OperationStatus.STATUS_INPROGRESS });
    expect(displayInfoForFlow([err, warn]).status).toBe(OperationStatus.STATUS_ERROR);
    expect(displayInfoForFlow([prog, err, warn]).status).toBe(OperationStatus.STATUS_INPROGRESS);
  });
});
