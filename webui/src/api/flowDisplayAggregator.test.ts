// @vitest-environment node
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  OperationBackupSchema,
  OperationIndexSnapshotSchema,
  OperationSchema,
  OperationStatus,
} from "../../gen/ts/v1/operations_pb";
import { DisplayType, displayInfoForFlow } from "./flowDisplayAggregator";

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
});

describe("backup remaining time in flow subtitles", () => {
  const backup = (status: OperationStatus) =>
    create(OperationSchema, {
      id: 1n,
      status,
      op: {
        case: "operationBackup",
        value: {
          lastStatus: {
            entry: {
              case: "status",
              value: {
                secondsElapsed: 60n,
                secondsRemaining: 200n,
                bytesDone: 1024n,
              },
            },
          },
        },
      },
    });

  it("shows restic's estimate while the backup is running", () => {
    expect(
      displayInfoForFlow([
        backup(OperationStatus.STATUS_INPROGRESS),
      ]).subtitleComponents.join(", "),
    ).toContain("~3m20s left");
  });

  it.each([
    OperationStatus.STATUS_ERROR,
    OperationStatus.STATUS_USER_CANCELLED,
    OperationStatus.STATUS_SYSTEM_CANCELLED,
    OperationStatus.STATUS_PENDING,
    OperationStatus.STATUS_SUCCESS,
  ])("hides the retained estimate for status %s", (status) => {
    const op = backup(OperationStatus.STATUS_INPROGRESS);
    expect(displayInfoForFlow([op]).subtitleComponents.join()).toContain(
      "left",
    );
    op.status = status;
    expect(displayInfoForFlow([op]).subtitleComponents.join()).not.toContain(
      "left",
    );
  });

  it("uses the backup's status even when a later hook is running", () => {
    const hook = create(OperationSchema, {
      id: 2n,
      status: OperationStatus.STATUS_INPROGRESS,
      op: { case: "operationRunHook", value: {} },
    });
    const info = displayInfoForFlow([
      backup(OperationStatus.STATUS_ERROR),
      hook,
    ]);
    expect(info.status).toBe(OperationStatus.STATUS_INPROGRESS);
    expect(info.subtitleComponents.join()).not.toContain("left");
  });
});
