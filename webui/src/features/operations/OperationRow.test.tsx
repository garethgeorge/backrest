import { create } from "@bufbuild/protobuf";
import {
  act,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  OperationInitialize_Action,
  OperationInitializeSchema,
  OperationSchema,
  OperationStatus,
  OperationUnlockSchema,
} from "../../../gen/ts/v1/operations_pb";
import { BytesValueSchema } from "../../../gen/ts/types/value_pb";
import { backrestService, backrestUIService } from "../../api/client";
import { useReposByGuid } from "../../app/provider";
import * as m from "../../paraglide/messages";
import { makeConfig, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { OperationRow } from "./OperationRow";

const waitForInteractOutsideReady = () =>
  act(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() =>
          requestAnimationFrame(() => setTimeout(resolve, 20)),
        ),
      ),
  );

describe("OperationRow", () => {
  it("allows horizontal scrolling of long file paths during a backup", async () => {
    const directory = `/${"subdirectory/".repeat(12)}`;
    const currentFile = [`${directory}first.txt`, `${directory}second.txt`];
    const operation = create(OperationSchema, {
      status: OperationStatus.STATUS_INPROGRESS,
      op: {
        case: "operationBackup",
        value: {
          lastStatus: { entry: { case: "status", value: { currentFile } } },
        },
      },
    });

    renderWithProviders(<OperationRow operation={operation} />);

    const code = await screen.findByText(/first\.txt/);
    expect(code.textContent).toBe(currentFile.join("\n"));
    const style = getComputedStyle(code);
    expect(style.whiteSpace).toBe("pre");
    expect(style.overflowX).toBe("auto");
  });

  it("opens View Logs modal with closeOnInteractOutside enabled and closes cleanly on outside click", async () => {
    vi.mocked(backrestService.getLogs).mockImplementation(async function* () {
      yield create(BytesValueSchema, {
        value: new TextEncoder().encode("backup log output line 1\n"),
      });
    });

    const operation = create(OperationSchema, {
      id: 42n,
      flowId: 42n,
      repoId: "repo1",
      repoGuid: "guid1",
      planId: "plan1",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_005_000n,
      status: OperationStatus.STATUS_SUCCESS,
      logref: "log-42",
      op: {
        case: "operationBackup",
        value: { dryRun: false },
      },
    });

    const { user } = renderWithProviders(
      <OperationRow operation={operation} showDelete={true} />,
      {
        config: makeConfig({
          repos: [makeRepo({ id: "repo1", guid: "guid1" })],
        }),
      },
    );

    await user.click(screen.getByTestId("operation-row-actions"));
    await user.click(await screen.findByText(m.op_row_view_logs()));

    const dialog = await screen.findByRole("dialog");
    expect(dialog).toBeInTheDocument();
    expect(
      await screen.findByText("backup log output line 1"),
    ).toBeInTheDocument();

    await waitForInteractOutsideReady();
    const backdrop = document.querySelector(
      '[data-part="backdrop"]',
    ) as HTMLElement;
    expect(backdrop).toBeInTheDocument();
    fireEvent.pointerDown(backdrop);

    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    );
  });

  it("renders localized Delete and Confirm Delete? labels for operation deletion", async () => {
    vi.mocked(backrestService.clearHistory).mockResolvedValue({} as any);

    const operation = create(OperationSchema, {
      id: 99n,
      flowId: 99n,
      repoId: "repo1",
      repoGuid: "guid1",
      planId: "plan1",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_005_000n,
      status: OperationStatus.STATUS_SUCCESS,
      op: {
        case: "operationBackup",
        value: { dryRun: false },
      },
    });

    const { user } = renderWithProviders(
      <OperationRow operation={operation} showDelete={true} />,
      {
        config: makeConfig({
          repos: [makeRepo({ id: "repo1", guid: "guid1" })],
        }),
      },
    );

    await user.click(screen.getByTestId("operation-row-actions"));
    const deleteItem = await screen.findByText("Delete");
    expect(deleteItem).toBeInTheDocument();
    expect(screen.queryByText("op_row_delete")).not.toBeInTheDocument();

    await user.click(deleteItem);
    const confirmItem = await screen.findByText("Confirm Delete?");
    expect(confirmItem).toBeInTheDocument();
    expect(screen.queryByText("op_row_confirm_delete")).not.toBeInTheDocument();

    await user.click(confirmItem);
    await waitFor(() =>
      expect(backrestService.clearHistory).toHaveBeenCalledWith(
        expect.objectContaining({
          selector: expect.objectContaining({ ids: [99n] }),
        }),
      ),
    );
  });

  describe("snapshot diff", () => {
    const makeSnapshotOp = () =>
      create(OperationSchema, {
        id: 7n,
        flowId: 7n,
        repoId: "repo1",
        repoGuid: "guid1",
        planId: "plan1",
        instanceId: "host1",
        unixTimeStartMs: 1_700_000_000_000n,
        unixTimeEndMs: 1_700_000_005_000n,
        status: OperationStatus.STATUS_SUCCESS,
        op: {
          case: "operationIndexSnapshot",
          value: {
            snapshot: {
              id: "cccc1111",
              parent: "bbbb1111",
              unixTimeMs: 1_700_000_000_000n,
              hostname: "host",
              username: "user",
            },
          },
        },
      });

    const renderSnapshot = () =>
      renderWithProviders(<OperationRow operation={makeSnapshotOp()} />, {
        config: makeConfig({
          repos: [makeRepo({ id: "repo1", guid: "guid1" })],
        }),
      });

    it("diffs against the parent snapshot by default", async () => {
      vi.mocked(backrestService.diffSnapshot).mockResolvedValue({
        entries: [],
      } as any);
      const { user } = renderSnapshot();

      await user.click(await screen.findByText(m.op_row_show_diff()));

      await waitFor(() =>
        expect(backrestService.diffSnapshot).toHaveBeenCalledWith(
          expect.objectContaining({
            repoId: "repo1",
            parentId: "bbbb1111",
            snapshotId: "cccc1111",
          }),
        ),
      );
    });

    it("diffs against an arbitrary snapshot chosen in the selector", async () => {
      vi.mocked(backrestService.listSnapshots).mockResolvedValue({
        snapshots: [
          { id: "cccc1111", unixTimeMs: 1_700_000_000_000n },
          { id: "aaaa1111", unixTimeMs: 1_600_000_000_000n },
        ],
      } as any);
      vi.mocked(backrestService.diffSnapshot).mockResolvedValue({
        entries: [],
      } as any);
      const { user } = renderSnapshot();

      const trigger = await screen.findByRole("combobox");
      await user.hover(trigger);
      await waitFor(() =>
        expect(backrestService.listSnapshots).toHaveBeenCalledWith({
          repoId: "repo1",
        }),
      );
      await user.click(trigger);
      // The snapshot being viewed is not offered as a comparison target.
      const listbox = await screen.findByRole("listbox");
      expect(within(listbox).queryByText(/cccc1111 —/)).not.toBeInTheDocument();
      await user.click(await within(listbox).findByText(/aaaa1111 —/));
      await user.click(screen.getByText(m.op_row_show_diff()));

      await waitFor(() =>
        expect(backrestService.diffSnapshot).toHaveBeenCalledWith(
          expect.objectContaining({
            parentId: "aaaa1111",
            snapshotId: "cccc1111",
          }),
        ),
      );
    });
  });

  it("renders Unlock and Initialize operation rows with output logref when present and omits empty output accordion when absent", async () => {
    vi.mocked(backrestService.getLogs).mockImplementation(async function* () {
      yield create(BytesValueSchema, {
        value: new TextEncoder().encode("task output line\n"),
      });
    });

    const unlockWithLog = create(OperationSchema, {
      id: 101n,
      flowId: 101n,
      repoId: "repo1",
      repoGuid: "guid1",
      planId: "_system_",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_002_000n,
      status: OperationStatus.STATUS_SUCCESS,
      op: {
        case: "operationUnlock",
        value: { outputLogref: "unlock-log-101" },
      },
    });

    const { unmount } = renderWithProviders(
      <OperationRow operation={unlockWithLog} />,
    );
    expect(screen.getByText(m.op_type_unlock())).toBeInTheDocument();
    expect(screen.getByText(m.op_row_unlock_output())).toBeInTheDocument();
    expect(await screen.findByText("task output line")).toBeInTheDocument();
    unmount();

    const unlockPending = create(OperationSchema, {
      ...unlockWithLog,
      id: 102n,
      status: OperationStatus.STATUS_PENDING,
      op: {
        case: "operationUnlock",
        value: create(OperationUnlockSchema, { outputLogref: "" }),
      },
    });
    const r2 = renderWithProviders(<OperationRow operation={unlockPending} />);
    expect(screen.getByText(m.op_type_unlock())).toBeInTheDocument();
    expect(
      screen.queryByText(m.op_row_unlock_output()),
    ).not.toBeInTheDocument();
    r2.unmount();

    const initWithLog = create(OperationSchema, {
      id: 103n,
      flowId: 103n,
      repoId: "repo1",
      repoGuid: "",
      planId: "_system_",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_002_000n,
      status: OperationStatus.STATUS_SUCCESS,
      op: {
        case: "operationInitialize",
        value: { outputLogref: "init-log-103" },
      },
    });
    const r3 = renderWithProviders(<OperationRow operation={initWithLog} />);
    expect(screen.getByText(m.op_type_initialize())).toBeInTheDocument();
    expect(screen.getByText(m.op_row_initialize_output())).toBeInTheDocument();
    expect(await screen.findByText("task output line")).toBeInTheDocument();
    r3.unmount();

    const initPending = create(OperationSchema, {
      ...initWithLog,
      id: 104n,
      status: OperationStatus.STATUS_PENDING,
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, { outputLogref: "" }),
      },
    });
    renderWithProviders(<OperationRow operation={initPending} />);
    expect(screen.getByText(m.op_type_initialize())).toBeInTheDocument();
    expect(
      screen.queryByText(m.op_row_initialize_output()),
    ).not.toBeInTheDocument();
  });

  it("renders structured Initialize Details for ACTION_INITIALIZED and ACTION_CONNECTED_EXISTING without raw Initialize Output when outputLogref is empty", () => {
    const initializedOp = create(OperationSchema, {
      id: 110n,
      flowId: 110n,
      repoId: "repo1",
      repoGuid: "guid-new-1234",
      planId: "_system_",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_002_000n,
      status: OperationStatus.STATUS_SUCCESS,
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          action: OperationInitialize_Action.INITIALIZED,
          repositoryId: "guid-new-1234",
          repositoryUri: "/mnt/backups/new-repo",
          outputLogref: "",
        }),
      },
    });

    const r1 = renderWithProviders(<OperationRow operation={initializedOp} />);
    expect(screen.getByText(m.op_row_initialize_details())).toBeInTheDocument();
    const details1 = screen.getByTestId("initialize-success-details");
    expect(details1).toHaveTextContent(
      m.op_row_initialize_action_initialized(),
    );
    expect(details1).toHaveTextContent("guid-new-1234");
    expect(details1).toHaveTextContent("/mnt/backups/new-repo");
    expect(
      screen.queryByText(m.op_row_initialize_output()),
    ).not.toBeInTheDocument();
    r1.unmount();

    const connectedOp = create(OperationSchema, {
      ...initializedOp,
      id: 111n,
      repoGuid: "guid-existing-5678",
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          action: OperationInitialize_Action.CONNECTED_EXISTING,
          repositoryId: "guid-existing-5678",
          repositoryUri: "sftp:nas:/backups/existing",
          outputLogref: "",
        }),
      },
    });

    renderWithProviders(<OperationRow operation={connectedOp} />);
    expect(screen.getByText(m.op_row_initialize_details())).toBeInTheDocument();
    const details2 = screen.getByTestId("initialize-success-details");
    expect(details2).toHaveTextContent(m.op_row_initialize_action_connected());
    expect(details2).toHaveTextContent("guid-existing-5678");
    expect(details2).toHaveTextContent("sftp:nas:/backups/existing");
    expect(
      screen.queryByText(m.op_row_initialize_output()),
    ).not.toBeInTheDocument();
  });

  it("renders structured Initialize error callout with exit code, URI, and retry/cancel metadata without duplicating displayMessage", () => {
    const retryingOp = create(OperationSchema, {
      id: 120n,
      flowId: 120n,
      repoId: "repo1",
      repoGuid: "",
      planId: "_system_",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      status: OperationStatus.STATUS_PENDING,
      displayMessage:
        'command "/usr/bin/restic cat config" failed: exit status 12\nOutput:\nFatal: wrong password or no key found\n\nwaiting for retry (attempt 2), next retry in 30s',
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          errorCode: 12,
          errorMessage: "wrong password or no key found",
          repositoryUri: "sftp:nas:/backups/repo",
          outputLogref: "",
        }),
      },
    });

    const r1 = renderWithProviders(<OperationRow operation={retryingOp} />);
    const callout = screen.getByTestId("initialize-error-details");
    expect(callout).toHaveTextContent("wrong password or no key found");
    expect(callout).toHaveTextContent("exit 12");
    expect(callout).toHaveTextContent("sftp:nas:/backups/repo");
    expect(callout).toHaveTextContent(
      "waiting for retry (attempt 2), next retry in 30s",
    );
    // Raw displayMessage command wrapper is suppressed; error is never shown twice.
    expect(
      screen.getAllByText(/wrong password or no key found/i),
    ).toHaveLength(1);
    expect(
      screen.queryByText(/command "\/usr\/bin\/restic cat config"/i),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.op_row_initialize_output()),
    ).not.toBeInTheDocument();
    r1.unmount();

    const cancelledOp = create(OperationSchema, {
      ...retryingOp,
      id: 121n,
      status: OperationStatus.STATUS_USER_CANCELLED,
      displayMessage:
        "context canceled\n\nnote: task was cancelled by user request",
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          errorCode: -1,
          errorMessage: "context canceled",
          repositoryUri: "sftp:nas:/backups/repo",
          outputLogref: "",
        }),
      },
    });
    const r2 = renderWithProviders(<OperationRow operation={cancelledOp} />);
    const cancelCallout = screen.getByTestId("initialize-error-details");
    expect(cancelCallout).toHaveTextContent("context canceled");
    expect(cancelCallout).toHaveTextContent(
      "note: task was cancelled by user request",
    );
    expect(cancelCallout).not.toHaveTextContent(/\bexit\b/);
    expect(screen.getAllByText(/context canceled/i)).toHaveLength(1);
    r2.unmount();

    // When errorMessage is empty (e.g. STATUS_INPROGRESS retry), OperationDisplayMessage renders normally.
    const inProgressRetryOp = create(OperationSchema, {
      ...retryingOp,
      id: 122n,
      status: OperationStatus.STATUS_INPROGRESS,
      displayMessage: "running after 2 retries",
      op: {
        case: "operationInitialize",
        value: create(OperationInitializeSchema, {
          repositoryUri: "sftp:nas:/backups/repo",
        }),
      },
    });
    renderWithProviders(<OperationRow operation={inProgressRetryOp} />);
    expect(
      screen.queryByTestId("initialize-error-details"),
    ).not.toBeInTheDocument();
    expect(screen.getByText("running after 2 retries")).toBeInTheDocument();
  });

  it("excludes empty-GUID pending repos from useReposByGuid so operations never misattribute across pending repos", async () => {
    const ReposByGuidProbe = () => {
      const byGuid = useReposByGuid();
      return (
        <div data-testid="repos-by-guid-probe">
          <span data-testid="has-empty">{String(byGuid.has(""))}</span>
          <span data-testid="size">{String(byGuid.size)}</span>
          <span data-testid="active-id">{byGuid.get("guid-active")?.id ?? ""}</span>
        </div>
      );
    };

    const config = makeConfig({
      repos: [
        makeRepo({ id: "pending-alpha", guid: "" }),
        makeRepo({ id: "pending-beta", guid: "" }),
        makeRepo({ id: "renamed-active", guid: "guid-active" }),
      ],
    });

    vi.mocked(backrestService.listSnapshotFiles).mockResolvedValue({
      path: "/",
      entries: [],
    } as any);

    const snapshotOp = create(OperationSchema, {
      id: 201n,
      flowId: 201n,
      repoId: "pending-alpha",
      repoGuid: "",
      planId: "plan-alpha",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_001_000n,
      status: OperationStatus.STATUS_SUCCESS,
      op: {
        case: "operationIndexSnapshot",
        value: {
          snapshot: {
            id: "abcdef1234567890",
            paths: ["/data"],
            hostname: "host1",
            username: "root",
          },
        },
      },
    });

    const { user } = renderWithProviders(
      <>
        <ReposByGuidProbe />
        <OperationRow operation={snapshotOp} />
      </>,
      { config },
    );

    // Empty-GUID pending repos are excluded from useReposByGuid map.
    expect(screen.getByTestId("has-empty")).toHaveTextContent("false");
    expect(screen.getByTestId("size")).toHaveTextContent("1");
    expect(screen.getByTestId("active-id")).toHaveTextContent("renamed-active");

    // Expanding SnapshotBrowser on the empty-GUID op targets "pending-alpha",
    // NOT "pending-beta" (which would have overwritten "" in an unfiltered map).
    await user.click(screen.getByText(m.op_row_snapshot_browser()));
    await waitFor(() =>
      expect(backrestService.listSnapshotFiles).toHaveBeenCalledWith(
        expect.objectContaining({
          repoId: "pending-alpha",
        }),
      ),
    );
  });

  it("guards missing snapshot, clamps zero-total progress, uses anchor download, and unmounts hook LogView", async () => {
    const r1 = renderWithProviders(<OperationRow operation={create(OperationSchema, { id: 301n, status: OperationStatus.STATUS_SUCCESS, displayMessage: "legacy snapshot", op: { case: "operationIndexSnapshot", value: {} } })} />);
    expect(screen.getByText("legacy snapshot")).toBeInTheDocument();
    r1.unmount();

    const r2 = renderWithProviders(<OperationRow operation={create(OperationSchema, { id: 302n, status: OperationStatus.STATUS_INPROGRESS, op: { case: "operationBackup", value: { lastStatus: { entry: { case: "status", value: { bytesDone: 500n, totalBytes: 0n } } } } } })} />);
    expect(r2.container.querySelector('[role="progressbar"]')).toHaveAttribute("aria-valuenow", "0");
    r2.unmount();

    const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    vi.mocked(backrestUIService.getDownloadURL).mockResolvedValue({ value: "https://example.com/restore.tar" } as any);
    const r3 = renderWithProviders(<OperationRow operation={create(OperationSchema, { id: 303n, status: OperationStatus.STATUS_SUCCESS, snapshotId: "abcdef123456", op: { case: "operationRestore", value: { path: "/a", target: "/b" } } })} />);
    await r3.user.click(screen.getByRole("button", { name: m.op_row_download_files() }));
    await waitFor(() => expect(clickSpy).toHaveBeenCalled());
    expect(openSpy).not.toHaveBeenCalled();
    openSpy.mockRestore(); clickSpy.mockRestore(); r3.unmount();

    vi.mocked(backrestService.getLogs).mockImplementation(async function* () { yield create(BytesValueSchema, { value: new TextEncoder().encode("hook stream line\n") }); });
    const { user, container } = renderWithProviders(
      <OperationRow operation={create(OperationSchema, { id: 401n, status: OperationStatus.STATUS_SUCCESS, op: { case: "operationBackup", value: { dryRun: false } } })} hookOperations={[create(OperationSchema, { id: 402n, status: OperationStatus.STATUS_ERROR, logref: "hook-log-402", op: { case: "operationRunHook", value: { parentOp: 401n, name: "plan/p1/hook/0" } } })]} />,
    );
    expect(await screen.findByText("hook stream line")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: m.op_row_hook_view_output() }));
    await waitFor(() => {
      const collapsible = container.querySelector('[data-scope="collapsible"][data-part="content"]');
      if (collapsible) fireEvent.animationEnd(collapsible);
      expect(screen.queryByText("hook stream line")).not.toBeInTheDocument();
    });
  });
});
