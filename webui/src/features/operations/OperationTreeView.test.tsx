import { create } from "@bufbuild/protobuf";
import { act, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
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
import { alerts } from "../../components/common/Alerts";
import * as m from "../../paraglide/messages";
import { makeConfig, makePlan, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { OperationTreeView } from "./OperationTreeView";

const config = makeConfig({
  instance: "test-instance",
  repos: [makeRepo({ id: "repo1", guid: "guid1" })],
  plans: [makePlan({ id: "plan1", repo: "repo1" })],
});

const req = create(GetOperationsRequestSchema, {
  selector: { repoGuid: "guid1", planId: "plan1" },
  lastN: 100n,
});

describe("OperationTreeView", () => {
  it("renders empty state cleanly without crashing when no operations exist", async () => {
    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: [] }),
    );

    renderWithProviders(<OperationTreeView req={req} isPlanView />, { config });

    expect(
      await screen.findByText(m.operation_tree_view_no_operations_found()),
    ).toBeInTheDocument();
  });

  it("retains flows even when operationRunHook appears first and handles equal timestamps deterministically", async () => {
    const sameStartMs = 1_700_000_000_000n;
    const ops = [
      // Hook appears before backup op in API response
      create(OperationSchema, {
        id: 1n,
        flowId: 10n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: sameStartMs,
        unixTimeEndMs: sameStartMs + 500n,
        status: OperationStatus.STATUS_SUCCESS,
        op: { case: "operationRunHook", value: { parentOp: 2n } },
      }),
      create(OperationSchema, {
        id: 2n,
        flowId: 10n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: sameStartMs,
        unixTimeEndMs: sameStartMs + 2000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId: "snap-1",
        op: { case: "operationBackup", value: { dryRun: false } },
      }),
      // Equal displayTime on a second flow (tests strict 3-way comparator)
      create(OperationSchema, {
        id: 3n,
        flowId: 20n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: sameStartMs,
        unixTimeEndMs: sameStartMs + 2000n,
        status: OperationStatus.STATUS_ERROR,
        op: { case: "operationBackup", value: { dryRun: false } },
      }),
    ];

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    renderWithProviders(<OperationTreeView req={req} isPlanView />, { config });

    const treeNodes = await screen.findAllByTestId("tree-node");
    expect(treeNodes).toHaveLength(2);
  });

  it("uses getSnapshotIDForOp for Forget and formats forget errors without [object Object]", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    vi.mocked(backrestService.forget).mockRejectedValue(
      new Error("forget rpc failed"),
    );

    const ops = [
      create(OperationSchema, {
        id: 1n,
        flowId: 10n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: 1_700_000_000_000n,
        unixTimeEndMs: 1_700_000_002_000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId: "snap-from-op",
        op: { case: "operationBackup", value: { dryRun: false } },
      }),
      // operationIndexSnapshot has empty op.snapshotId but populated snapshot.id
      create(OperationSchema, {
        id: 2n,
        flowId: 10n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: 1_700_000_003_000n,
        unixTimeEndMs: 1_700_000_004_000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId: "",
        op: {
          case: "operationIndexSnapshot",
          value: {
            forgot: false,
            snapshot: { id: "snap-from-op", unixTimeMs: 1_700_000_000_000n },
          },
        },
      }),
    ];

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    const { user } = renderWithProviders(
      <OperationTreeView req={req} isPlanView />,
      { config },
    );

    const treeNode = await screen.findByTestId("tree-node");
    await user.click(treeNode);

    const forgetBtn = await screen.findByTestId("forget-snapshot");
    await user.click(forgetBtn);
    await user.click(
      await screen.findByRole("button", {
        name: m.operation_tree_view_confirm_forget(),
      }),
    );

    await waitFor(() => expect(backrestService.forget).toHaveBeenCalled());
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain("forget rpc failed");
    expect(String(content)).not.toContain("[object Object]");
  });

  it("awaits clearHistory and surfaces an error alert if deleting an event fails", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    vi.mocked(backrestService.clearHistory).mockRejectedValue(
      new Error("clear history boom"),
    );

    const ops = [
      create(OperationSchema, {
        id: 1n,
        flowId: 42n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: 1_700_000_000_000n,
        unixTimeEndMs: 1_700_000_002_000n,
        status: OperationStatus.STATUS_ERROR,
        op: { case: "operationBackup", value: { dryRun: false } },
      }),
    ];

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    const { user } = renderWithProviders(
      <OperationTreeView req={req} isPlanView />,
      { config },
    );

    const treeNode = await screen.findByTestId("tree-node");
    await user.click(treeNode);

    const deleteBtn = await screen.findByRole("button", {
      name: m.operation_tree_view_delete_event(),
    });
    await user.click(deleteBtn);
    await user.click(
      await screen.findByRole("button", {
        name: m.operation_tree_view_confirm_clear(),
      }),
    );

    await waitFor(() =>
      expect(backrestService.clearHistory).toHaveBeenCalledWith(
        expect.objectContaining({
          selector: expect.objectContaining({ flowId: 42n }),
        }),
      ),
    );
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain("clear history boom");
  });

  it("does not remount tree leaves when an unrelated parent re-renders", async () => {
    const ops = [0, 5, 60].map((dayOffset, idx) => {
      const id = idx + 1;
      return create(OperationSchema, {
        id: BigInt(id),
        flowId: BigInt(id),
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        snapshotId: `snap-${id}`,
        status: OperationStatus.STATUS_SUCCESS,
        // Spread the ops across days/months so they sit under separate tree
        // branches, like a real history.
        unixTimeStartMs: BigInt(1_700_000_000_000 + dayOffset * 86_400_000 + id),
        unixTimeEndMs: BigInt(1_700_000_500_000 + dayOffset * 86_400_000 + id),
        op: { case: "operationBackup", value: { dryRun: false } },
      });
    });

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    // Recreates the operations request on every render (the pattern RepoView
    // used before the fix): req identity churn must not remount the tree.
    const Harness = () => {
      const [tick, setTick] = useState(0);
      const harnessReq = create(GetOperationsRequestSchema, {
        selector: { repoGuid: "guid1" },
        lastN: 500n,
      });
      return (
        <>
          <button data-testid="tick" onClick={() => setTick(tick + 1)}>
            tick
          </button>
          <OperationTreeView req={harnessReq} />
        </>
      );
    };

    const { user } = renderWithProviders(<Harness />, { config });

    const leaves = () => screen.getAllByTestId("tree-node");
    await waitFor(() => expect(leaves()).toHaveLength(3));
    const before = leaves();

    // Two unrelated parent re-renders, each with a fresh req object.
    await user.click(screen.getByTestId("tick"));
    await user.click(screen.getByTestId("tick"));

    const after = leaves();
    expect(after).toHaveLength(3);
    // Same DOM nodes, i.e. the leaves were not remounted.
    for (let i = 0; i < before.length; i++) {
      expect(after[i]).toBe(before[i]);
    }
  });

  it("isolates Forget loading and confirmation state per snapshot", async () => {
    const pendingForgets = new Map<string, () => void>();
    vi.mocked(backrestService.forget).mockImplementation(
      (forgetReq) =>
        new Promise<any>((resolve) => {
          pendingForgets.set(forgetReq.snapshotId ?? "", () => resolve({}));
        }),
    );

    const makeSnapshotFlow = (
      baseId: number,
      flowId: bigint,
      snapshotId: string,
      startMs: bigint,
    ) => [
      create(OperationSchema, {
        id: BigInt(baseId),
        flowId,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: startMs,
        unixTimeEndMs: startMs + 2000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId,
        op: {
          case: "operationBackup",
          value: {
            dryRun: false,
            lastStatus: {
              entry: {
                case: "summary",
                value: {
                  snapshotId,
                  totalBytesProcessed: 1024n,
                },
              },
            },
          },
        },
      }),
      create(OperationSchema, {
        id: BigInt(baseId + 1),
        flowId,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "test-instance",
        unixTimeStartMs: startMs + 3000n,
        unixTimeEndMs: startMs + 4000n,
        status: OperationStatus.STATUS_SUCCESS,
        snapshotId: "",
        op: {
          case: "operationIndexSnapshot",
          value: {
            forgot: false,
            snapshot: { id: snapshotId, unixTimeMs: startMs },
          },
        },
      }),
    ];

    const ops = [
      ...makeSnapshotFlow(1, 10n, "snap-aaa", 1_700_000_000_000n),
      ...makeSnapshotFlow(3, 20n, "snap-bbb", 1_700_000_120_000n),
    ];

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, { operations: ops }),
    );

    const { user } = renderWithProviders(
      <OperationTreeView req={req} isPlanView />,
      { config },
    );

    await waitFor(() =>
      expect(screen.getAllByTestId("tree-node")).toHaveLength(2),
    );
    const snapANode = screen.getByText(/snap-aaa/).closest("[data-testid='tree-node']")!;
    const snapBNode = screen.getByText(/snap-bbb/).closest("[data-testid='tree-node']")!;

    // Start forgetting Snapshot A, leaving the RPC unresolved.
    await user.click(snapANode);
    await user.click(await screen.findByTestId("forget-snapshot"));
    await user.click(
      await screen.findByRole("button", {
        name: m.operation_tree_view_confirm_forget(),
      }),
    );

    await waitFor(() =>
      expect(backrestService.forget).toHaveBeenCalledTimes(1),
    );
    expect(backrestService.forget).toHaveBeenLastCalledWith(
      expect.objectContaining({ snapshotId: "snap-aaa" }),
    );
    expect(screen.getByTestId("forget-snapshot")).toBeDisabled();

    // Switching to Snapshot B keeps B's Forget button enabled and resets confirmation state.
    await user.click(snapBNode);
    const forgetBtnB = await screen.findByTestId("forget-snapshot");
    expect(forgetBtnB).toBeEnabled();
    expect(forgetBtnB).toHaveTextContent(
      m.operation_tree_view_forget_destructive(),
    );
    expect(forgetBtnB).not.toHaveAttribute("aria-busy");

    // Snapshot B can queue a concurrent forget RPC while A is still pending.
    await user.click(forgetBtnB);
    await user.click(
      await screen.findByRole("button", {
        name: m.operation_tree_view_confirm_forget(),
      }),
    );
    await waitFor(() =>
      expect(backrestService.forget).toHaveBeenCalledTimes(2),
    );
    expect(backrestService.forget).toHaveBeenLastCalledWith(
      expect.objectContaining({ snapshotId: "snap-bbb" }),
    );
    expect(pendingForgets.has("snap-aaa")).toBe(true);
    expect(pendingForgets.has("snap-bbb")).toBe(true);

    // Returning to Snapshot A still shows it busy and disabled while A's RPC is pending.
    await user.click(snapANode);
    const forgetBtnA = await screen.findByTestId("forget-snapshot");
    expect(forgetBtnA).toBeDisabled();
    expect(forgetBtnA).toHaveAttribute("aria-busy", "true");

    // Resolving Snapshot A re-enables A while B remains in flight.
    await act(async () => {
      pendingForgets.get("snap-aaa")!();
    });
    await waitFor(() =>
      expect(screen.getByTestId("forget-snapshot")).toBeEnabled(),
    );
    expect(screen.getByTestId("forget-snapshot")).not.toHaveAttribute(
      "aria-busy",
    );

    // Switching back to B shows B is still in progress until B resolves.
    await user.click(snapBNode);
    expect(await screen.findByTestId("forget-snapshot")).toBeDisabled();
    expect(screen.getByTestId("forget-snapshot")).toHaveAttribute(
      "aria-busy",
      "true",
    );

    await act(async () => {
      pendingForgets.get("snap-bbb")!();
    });
    await waitFor(() =>
      expect(screen.getByTestId("forget-snapshot")).toBeEnabled(),
    );
  });

  it("keeps user-collapsed branches collapsed across live stream updates and avoids stray nested branch-content", async () => {
    const makeOp = (id: bigint) =>
      create(OperationSchema, { id, flowId: id * 10n, repoId: "repo1", repoGuid: "guid1", planId: "plan1", instanceId: "test-instance", unixTimeStartMs: 1_700_000_000_000n + id, status: OperationStatus.STATUS_INPROGRESS, op: { case: "operationBackup", value: { dryRun: false } } });
    const stream = makeEventStream<OperationEvent>();
    vi.mocked(backrestService.getOperationEvents).mockReturnValue(stream.stream);
    vi.mocked(backrestService.getOperations).mockResolvedValue(create(OperationListSchema, { operations: [makeOp(1n)] }));

    const { user, container } = renderWithProviders(<OperationTreeView req={req} isPlanView />, { config });
    await screen.findByTestId("tree-node");
    const monthControl = container.querySelector('[data-part="branch-control"]') as HTMLElement;
    expect(container.querySelector('[data-part="branch-control"] [data-part="branch-content"]')).toBeNull();

    await user.click(monthControl);
    await waitFor(() => expect(monthControl).toHaveAttribute("data-state", "closed"));
    stream.emit(create(OperationEventSchema, { event: { case: "createdOperations", value: { operations: [makeOp(2n)] } } }));
    await waitFor(() => expect(monthControl).toHaveTextContent("(2)"));
    expect(monthControl).toHaveAttribute("data-state", "closed");
    await user.click(monthControl);
    await waitFor(() => expect(monthControl).toHaveAttribute("data-state", "open"));
    stream.end();
  });
});
