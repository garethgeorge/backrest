import { create } from "@bufbuild/protobuf";
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  OperationEvent,
  OperationEventSchema,
  OperationListSchema,
  OperationSchema,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import { GetOperationsRequestSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { makeEventStream } from "../../test/mocks/client";
import { makeConfig, makePlan, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { OperationListView } from "./OperationListView";

const config = makeConfig({
  repos: [makeRepo({ id: "repo1", guid: "guid1" })],
  plans: [makePlan({ id: "plan1", repo: "repo1" })],
});

const makeIndexOp = (
  id: bigint,
  flowId: bigint,
  snapshotId: string,
  originalInstanceKeyid = "",
) =>
  create(OperationSchema, {
    id,
    flowId,
    repoId: "repo1",
    repoGuid: "guid1",
    planId: "plan1",
    instanceId: "client-a",
    originalInstanceKeyid,
    unixTimeStartMs: 1_700_000_000_000n,
    unixTimeEndMs: 1_700_000_001_000n,
    status: OperationStatus.STATUS_SUCCESS,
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

const makeBackupOp = (id: bigint, flowId: bigint, snapshotId: string) =>
  create(OperationSchema, {
    id,
    flowId,
    repoId: "repo1",
    repoGuid: "guid1",
    planId: "plan1",
    instanceId: "client-a",
    unixTimeStartMs: 1_700_000_000_000n,
    unixTimeEndMs: 1_700_000_002_000n,
    status: OperationStatus.STATUS_SUCCESS,
    snapshotId,
    op: {
      case: "operationBackup",
      value: {
        dryRun: false,
      },
    },
  });

describe("OperationListView", () => {
  it("displays duplicate operationIndexSnapshot ops for the same snapshot ID only once while preserving backup rows and distinct snapshots", async () => {
    const snap1 =
      "1111111111111111111111111111111111111111111111111111111111111111";
    const snap2 =
      "2222222222222222222222222222222222222222222222222222222222222222";

    const ops = [
      makeBackupOp(1n, 1n, snap1),
      makeIndexOp(2n, 1n, snap1, "key-a"),
      makeIndexOp(3n, 3n, snap1, ""),
      makeIndexOp(4n, 4n, snap2, "key-a"),
    ];

    const stream = makeEventStream<OperationEvent>();
    vi.mocked(backrestService.getOperationEvents).mockReturnValue(stream.stream);
    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    const { container } = renderWithProviders(
      <OperationListView
        req={create(GetOperationsRequestSchema, {
          selector: { repoGuid: "guid1" },
          lastN: 100n,
        })}
      />,
      { config },
    );

    await waitFor(() => {
      const snapRows = container.querySelectorAll(
        '[data-testid="operation-row"][data-op-type="Snapshot"]',
      );
      expect(snapRows).toHaveLength(2);
    });

    const backupRows = container.querySelectorAll(
      '[data-testid="operation-row"][data-op-type="Backup"]',
    );
    expect(backupRows).toHaveLength(1);
    expect(screen.getAllByText("11111111")).toHaveLength(1);
    expect(screen.getAllByText("22222222")).toHaveLength(1);

    // Deleting the canonical duplicate over the live stream leaves the remaining
    // sibling visible instead of dropping the snapshot row.
    stream.emit(
      create(OperationEventSchema, {
        event: {
          case: "deletedOperations",
          value: { values: [2n] },
        },
      }),
    );

    await waitFor(() => {
      expect(screen.getAllByText("11111111")).toHaveLength(1);
    });
    expect(
      container.querySelectorAll(
        '[data-testid="operation-row"][data-op-type="Snapshot"]',
      ),
    ).toHaveLength(2);

    stream.end();
  });
});
