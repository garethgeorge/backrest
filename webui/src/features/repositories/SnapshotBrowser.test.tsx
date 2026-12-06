import { create } from "@bufbuild/protobuf";
import { screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { StringListSchema } from "../../../gen/ts/types/value_pb";
import {
  ListSnapshotFilesResponseSchema,
  LsEntrySchema,
  ScheduleTaskResponseSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import * as m from "../../paraglide/messages";
import { renderWithProviders } from "../../test/render";
import { RestoreModal, SnapshotBrowser } from "./SnapshotBrowser";

const mockBuildCfg = vi.hoisted(() => ({ isWindows: false }));

vi.mock("../../state/buildcfg", async (importOriginal) => {
  const orig = await importOriginal<typeof import("../../state/buildcfg")>();
  return {
    ...orig,
    get isWindows() {
      return mockBuildCfg.isWindows;
    },
    get pathSeparator() {
      return mockBuildCfg.isWindows ? "\\" : "/";
    },
  };
});

const getTargetInput = (dialog: HTMLElement): HTMLInputElement =>
  within(dialog).getByPlaceholderText(
    m.snapshot_browser_restoring_to_downloads(),
  ) as HTMLInputElement;

describe("RestoreModal & SnapshotBrowser", () => {
  beforeEach(() => {
    mockBuildCfg.isWindows = false;
    vi.mocked(backrestService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, { values: [] }),
    );
    vi.mocked(backrestService.restore).mockResolvedValue(
      create(ScheduleTaskResponseSchema, { operationId: 42n }),
    );
  });

  it("denormalizes Windows drive paths in RestoreModal when UI_OS is windows", async () => {
    mockBuildCfg.isWindows = true;
    const { user } = renderWithProviders(
      <RestoreModal
        repoId="repo1"
        planId="plan1"
        snapshotId="abcdef1234567890"
        path="/A/[portable]/[Internet]/Firefox/Data/profile"
      />,
    );

    const dialog = await screen.findByRole("dialog");
    const input = getTargetInput(dialog);
    expect(input.value).toBe(
      "A:\\[portable]\\[Internet]\\Firefox\\Data\\profile-backrest-restore-abcdef12",
    );

    await user.click(
      within(dialog).getByRole("button", { name: m.op_type_restore() }),
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: m.snapshot_browser_confirm_restore(),
      }),
    );

    await waitFor(() => expect(backrestService.restore).toHaveBeenCalled());
    expect(backrestService.restore).toHaveBeenCalledWith(
      expect.objectContaining({
        repoId: "repo1",
        planId: "plan1",
        snapshotId: "abcdef1234567890",
        path: "/A/[portable]/[Internet]/Firefox/Data/profile",
        target:
          "A:\\[portable]\\[Internet]\\Firefox\\Data\\profile-backrest-restore-abcdef12",
      }),
    );
  });

  it("defaults root '/' and non-drive POSIX paths to empty (Downloads) on Windows", async () => {
    mockBuildCfg.isWindows = true;
    const { unmount } = renderWithProviders(
      <RestoreModal
        repoId="repo1"
        snapshotId="abcdef1234567890"
        path="/"
      />,
    );

    let dialog = await screen.findByRole("dialog");
    expect(getTargetInput(dialog).value).toBe("");
    unmount();

    renderWithProviders(
      <RestoreModal
        repoId="repo1"
        snapshotId="abcdef1234567890"
        path="/home/user/docs"
      />,
    );

    dialog = await screen.findByRole("dialog");
    expect(getTargetInput(dialog).value).toBe("");
  });

  it("suggests drive-root restore folder without leading hyphen on Windows", async () => {
    mockBuildCfg.isWindows = true;
    renderWithProviders(
      <RestoreModal
        repoId="repo1"
        snapshotId="abcdef1234567890"
        path="/A"
      />,
    );

    const dialog = await screen.findByRole("dialog");
    expect(getTargetInput(dialog).value).toBe("A:\\backrest-restore-abcdef12");
  });

  it("preserves POSIX paths without mangling when UI_OS is unix", async () => {
    mockBuildCfg.isWindows = false;
    const { unmount } = renderWithProviders(
      <RestoreModal
        repoId="repo1"
        snapshotId="abcdef1234567890"
        path="/A/[portable]/[Internet]/Firefox"
      />,
    );

    let dialog = await screen.findByRole("dialog");
    expect(getTargetInput(dialog).value).toBe(
      "/A/[portable]/[Internet]/Firefox-backrest-restore-abcdef12",
    );
    unmount();

    renderWithProviders(
      <RestoreModal
        repoId="repo1"
        snapshotId="abcdef1234567890"
        path="/"
      />,
    );

    dialog = await screen.findByRole("dialog");
    expect(getTargetInput(dialog).value).toBe("");
  });

  it("opens RestoreModal from SnapshotBrowser with denormalized Windows target", async () => {
    mockBuildCfg.isWindows = true;
    vi.mocked(backrestService.listSnapshotFiles).mockImplementation(
      async (req: any) => {
        if (req.path === "/") {
          return create(ListSnapshotFilesResponseSchema, {
            path: "/",
            entries: [
              create(LsEntrySchema, {
                name: "A",
                type: "dir",
                path: "/A",
              }),
            ],
          });
        }
        if (req.path === "/A/") {
          return create(ListSnapshotFilesResponseSchema, {
            path: "/A/",
            entries: [
              create(LsEntrySchema, {
                name: "[portable]",
                type: "dir",
                path: "/A/[portable]",
              }),
            ],
          });
        }
        return create(ListSnapshotFilesResponseSchema, {
          path: req.path,
          entries: [],
        });
      },
    );

    const { user } = renderWithProviders(
      <SnapshotBrowser
        repoId="repo1"
        planId="plan1"
        snapshotId="abcdef1234567890"
      />,
    );

    // Wait for "/A" entry to load and expand it to reveal "/A/[portable]".
    const driveLabel = await screen.findByText("A");
    await user.click(driveLabel);

    const portableLabel = await screen.findByText("[portable]");
    const portableRow = portableLabel.closest(
      '[data-testid="snapshot-browser-entry"]',
    ) as HTMLElement;
    expect(portableRow).toBeTruthy();

    const menuTrigger = within(portableRow).getByRole("button");
    await user.click(menuTrigger);

    const restoreMenuItem = await screen.findByTestId("snapshot-restore");
    await user.click(restoreMenuItem);

    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("/A/[portable]");
    expect(getTargetInput(dialog).value).toBe(
      "A:\\[portable]-backrest-restore-abcdef12",
    );

    await user.click(
      within(dialog).getByRole("button", { name: m.op_type_restore() }),
    );
    await user.click(
      within(dialog).getByRole("button", {
        name: m.snapshot_browser_confirm_restore(),
      }),
    );

    await waitFor(() => expect(backrestService.restore).toHaveBeenCalled());
    expect(backrestService.restore).toHaveBeenCalledWith(
      expect.objectContaining({
        repoId: "repo1",
        planId: "plan1",
        snapshotId: "abcdef1234567890",
        path: "/A/[portable]",
        target: "A:\\[portable]-backrest-restore-abcdef12",
      }),
    );
  });
});
