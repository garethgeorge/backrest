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
  OperationSchema,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import { BytesValueSchema } from "../../../gen/ts/types/value_pb";
import { backrestService } from "../../api/client";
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
});
