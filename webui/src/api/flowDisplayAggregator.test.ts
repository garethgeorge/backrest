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
  const makeBackupOp = (snapshotForgot = false) =>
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

  const makeIndexOp = (forgot: boolean) =>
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
    const info = displayInfoForFlow([makeBackupOp(false), makeIndexOp(false)]);
    expect(info.hidden).toBe(false);
    expect(info.type).toBe(DisplayType.BACKUP);
  });

  it("hides flow when index snapshot is marked forgot", () => {
    const info = displayInfoForFlow([makeBackupOp(false), makeIndexOp(true)]);
    expect(info.hidden).toBe(true);
  });

  it("keeps flow hidden after GC deletes index snapshot when backup has snapshotForgot=true", () => {
    const info = displayInfoForFlow([makeBackupOp(true)]);
    expect(info.hidden).toBe(true);
  });

  it("keeps unindexed backup visible when snapshotForgot=false", () => {
    const info = displayInfoForFlow([makeBackupOp(false)]);
    expect(info.hidden).toBe(false);
    expect(info.type).toBe(DisplayType.BACKUP);
  });
});
