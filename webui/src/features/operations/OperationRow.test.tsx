import { create } from "@bufbuild/protobuf";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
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
});

describe("backup remaining time in operation details", () => {
  const makeBackupOperation = (
    status: OperationStatus,
    secondsElapsed: bigint,
    secondsRemaining: bigint,
  ) =>
    create(OperationSchema, {
      id: 101n,
      flowId: 101n,
      repoId: "repo1",
      repoGuid: "guid1",
      planId: "plan1",
      instanceId: "host1",
      unixTimeStartMs: 1_700_000_000_000n,
      unixTimeEndMs: 1_700_000_060_000n,
      status,
      op: {
        case: "operationBackup",
        value: {
          dryRun: false,
          lastStatus: {
            entry: {
              case: "status",
              value: {
                secondsElapsed,
                secondsRemaining,
                bytesDone: 1024n,
                totalBytes: 2048n,
              },
            },
          },
        },
      },
    });

  const providerOptions = {
    config: makeConfig({
      repos: [makeRepo({ id: "repo1", guid: "guid1" })],
    }),
  };

  it.each([
    OperationStatus.STATUS_ERROR,
    OperationStatus.STATUS_USER_CANCELLED,
    OperationStatus.STATUS_SYSTEM_CANCELLED,
  ])(
    "removes the estimate and switches label to Elapsed after transitioning to status %s",
    (terminalStatus) => {
      let setStatus!: (s: OperationStatus) => void;
      const StatefulRow = () => {
        const [status, _setStatus] = useState(
          OperationStatus.STATUS_INPROGRESS,
        );
        setStatus = _setStatus;
        return (
          <OperationRow
            operation={makeBackupOperation(status, 60n, 200n)}
            showDelete={false}
          />
        );
      };
      renderWithProviders(<StatefulRow />, providerOptions);
      const elapsedRemainingCell = screen.getByText(
        m.op_row_elapsed_remaining(),
      ).parentElement;
      expect(elapsedRemainingCell).not.toBeNull();
      expect(
        within(elapsedRemainingCell!).getByText("1m / ~3m20s"),
      ).toBeInTheDocument();

      act(() => setStatus(terminalStatus));
      const elapsedCell = screen.getByText(m.op_row_elapsed()).parentElement;
      expect(elapsedCell).not.toBeNull();
      expect(
        screen.queryByText(m.op_row_elapsed_remaining()),
      ).not.toBeInTheDocument();
      expect(screen.queryByText(/~3m20s/)).not.toBeInTheDocument();
      expect(within(elapsedCell!).getByText("1m")).toBeInTheDocument();
    },
  );

  it("renders em dash for stopped operations with zero recorded elapsed time", async () => {
    const { user } = renderWithProviders(
      <OperationRow
        operation={makeBackupOperation(OperationStatus.STATUS_ERROR, 0n, 0n)}
        showDelete={false}
      />,
      providerOptions,
    );
    await user.click(screen.getByText(m.op_row_backup_details()));
    const elapsedCell = screen.getByText(m.op_row_elapsed()).parentElement;
    expect(elapsedCell).not.toBeNull();
    expect(within(elapsedCell!).getByText("—")).toBeInTheDocument();
  });
});
