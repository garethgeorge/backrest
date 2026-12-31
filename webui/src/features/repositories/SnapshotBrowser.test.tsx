import { create } from "@bufbuild/protobuf";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DockerPlanConfigSchema } from "../../../gen/ts/v1/config_pb";
import { StringListSchema } from "../../../gen/ts/types/value_pb";
import {
  ListSnapshotFilesResponseSchema,
  LsEntrySchema,
  ScheduleTaskResponseSchema,
} from "../../../gen/ts/v1/service_pb";
import {
  DockerContainerSchema,
  DockerMount_AccessMode,
  ListDockerContainersResponseSchema,
} from "../../../gen/ts/v1/uiservice_pb";
import { backrestService, backrestUIService } from "../../api/client";
import * as m from "../../paraglide/messages";
import { makeConfig, makePlan, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { resetDockerContainersStore } from "../containers/useDockerContainers";
import { RestoreModal, SnapshotBrowser } from "./SnapshotBrowser";
import { toResticSnapshotPath } from "./snapshotContainerTree";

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
    resetDockerContainersStore();
    mockBuildCfg.isWindows = false;
    vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, { values: [] }),
    );
    vi.mocked(backrestService.restore).mockResolvedValue(
      create(ScheduleTaskResponseSchema, { operationId: 42n }),
    );
  });

  afterEach(() => {
    resetDockerContainersStore();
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

  it("sends allowExistingTarget only when the checkbox is checked", async () => {
    const restoreTo = async (check: boolean) => {
      const { user, unmount } = renderWithProviders(
        <RestoreModal
          repoId="repo1"
          planId="plan1"
          snapshotId="abcdef1234567890"
          path="/data"
        />,
      );
      const dialog = await screen.findByRole("dialog");
      const checkbox = within(dialog).getByRole("checkbox", {
        name: m.snapshot_browser_allow_existing_target(),
      });
      expect(checkbox).not.toBeChecked();
      if (check) {
        await user.click(checkbox);
        expect(checkbox).toBeChecked();
      }
      await user.click(
        within(dialog).getByRole("button", { name: m.op_type_restore() }),
      );
      await user.click(
        within(dialog).getByRole("button", {
          name: m.snapshot_browser_confirm_restore(),
        }),
      );
      await waitFor(() => expect(backrestService.restore).toHaveBeenCalled());
      const request = vi.mocked(backrestService.restore).mock.calls[0][0];
      vi.mocked(backrestService.restore).mockClear();
      unmount();
      return request;
    };

    expect(await restoreTo(false)).toEqual(
      expect.objectContaining({ path: "/data", allowExistingTarget: false }),
    );
    expect(await restoreTo(true)).toEqual(
      expect.objectContaining({ path: "/data", allowExistingTarget: true }),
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

  it("does not show view toggle or fetch Docker containers for non-Docker plans", async () => {
    vi.mocked(backrestService.listSnapshotFiles).mockResolvedValue(
      create(ListSnapshotFilesResponseSchema, {
        path: "/",
        entries: [
          create(LsEntrySchema, {
            name: "data",
            type: "dir",
            path: "/data",
          }),
        ],
      }),
    );

    const cfg = makeConfig({
      repos: [makeRepo({ id: "repo1", guid: "g1" })],
      plans: [
        makePlan({
          id: "regular-plan",
          repo: "repo1",
          paths: ["/data"],
        }),
      ],
    });

    renderWithProviders(
      <SnapshotBrowser
        repoId="repo1"
        planId="regular-plan"
        snapshotId="snap123"
        snapshotPaths={["/data"]}
      />,
      { config: cfg },
    );

    expect(await screen.findByText("data")).toBeInTheDocument();
    expect(
      screen.queryByTestId("snapshot-browser-view-mode"),
    ).not.toBeInTheDocument();
    expect(backrestUIService.listDockerContainers).not.toHaveBeenCalled();
  });

  it("groups Docker snapshots by container, shows skipped unreadable mounts and Other paths, expands mounts directly, and toggles to Filesystem", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "cid-web",
            name: "demo-web",
            image: "nginx:alpine",
            state: "running",
            composeProject: "demo-stack",
            composeService: "web",
            mounts: [
              {
                type: "bind",
                source: "/tmp/backrest-demo/web-data",
                destination: "/var/www/data",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
                resolvedPath: "/tmp/backrest-demo/web-data",
                recommended: true,
              },
              {
                type: "volume",
                name: "backrest-demo-vol",
                source: "/var/lib/docker/volumes/backrest-demo-vol/_data",
                destination: "/var/lib/demo",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
                resolvedPath: "/volumes/backrest-demo-vol/_data",
                recommended: true,
              },
            ],
          }),
          create(DockerContainerSchema, {
            id: "cid-vol-only",
            name: "demo-vol-only",
            image: "alpine:latest",
            state: "running",
            mounts: [
              {
                type: "volume",
                name: "backrest-demo-vol-only",
                source:
                  "/var/lib/docker/volumes/backrest-demo-vol-only/_data",
                destination: "/data",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
                mountHint:
                  "Path /var/lib/docker/volumes/backrest-demo-vol-only/_data is not readable",
              },
            ],
          }),
        ],
      }),
    );

    vi.mocked(backrestService.listSnapshotFiles).mockImplementation(
      async (req: any) => {
        if (req.path === "/tmp/backrest-demo/web-data/") {
          return create(ListSnapshotFilesResponseSchema, {
            path: "/tmp/backrest-demo/web-data/",
            entries: [
              create(LsEntrySchema, {
                name: "web-data",
                type: "dir",
                path: "/tmp/backrest-demo/web-data",
              }),
              create(LsEntrySchema, {
                name: "index.html",
                type: "file",
                path: "/tmp/backrest-demo/web-data/index.html",
                size: 128n,
              }),
            ],
          });
        }
        if (req.path === "/") {
          return create(ListSnapshotFilesResponseSchema, {
            path: "/",
            entries: [
              create(LsEntrySchema, {
                name: "tmp",
                type: "dir",
                path: "/tmp",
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

    const dockerPlan = makePlan({
      id: "docker-demo-stack",
      repo: "repo1",
      paths: [
        "/tmp/backrest-demo/web-data",
        "/volumes/backrest-demo-vol/_data",
      ],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          { containerName: "demo-web", autoSyncMounts: true },
          { containerName: "demo-vol-only", autoSyncMounts: true },
        ],
      }),
    });

    const cfg = makeConfig({
      repos: [makeRepo({ id: "repo1", guid: "g1" })],
      plans: [dockerPlan],
    });

    const { user } = renderWithProviders(
      <SnapshotBrowser
        repoId="repo1"
        planId="docker-demo-stack"
        snapshotId="snap-docker-1"
        snapshotPaths={[
          "/tmp/backrest-demo/web-data",
          "/volumes/backrest-demo-vol/_data",
          "/extra/legacy-dir",
        ]}
      />,
      { config: cfg },
    );

    const viewToggle = await screen.findByTestId("snapshot-browser-view-mode");
    expect(
      within(viewToggle).getByRole("button", {
        name: m.snapshot_browser_view_by_container(),
      }),
    ).toHaveAttribute("aria-pressed", "true");

    // Mounts from live Docker discovery, skipped volume notice, and unmatched legacy path appear.
    expect(await screen.findByText("/var/www/data")).toBeInTheDocument();
    expect(
      screen.getByText("/tmp/backrest-demo/web-data"),
    ).toBeInTheDocument();
    expect(screen.getByText("/var/lib/demo")).toBeInTheDocument();
    expect(screen.getByText("backrest-demo-vol")).toBeInTheDocument();
    expect(screen.getByText("demo-vol-only")).toBeInTheDocument();
    const skippedRow = screen.getByTestId(
      "snapshot-skipped-mount-demo-vol-only-/data",
    );
    expect(skippedRow).toHaveTextContent("backrest-demo-vol-only");
    expect(skippedRow).toHaveTextContent(
      m.snapshot_browser_mount_not_backed_up(),
    );
    expect(screen.getByText(m.snapshot_browser_other_paths())).toBeInTheDocument();
    expect(screen.getByText("/extra/legacy-dir")).toBeInTheDocument();

    // Does not query "/" while in By Container mode.
    expect(backrestService.listSnapshotFiles).not.toHaveBeenCalledWith(
      expect.objectContaining({ path: "/" }),
    );

    // Expanding a mount queries its real snapshot path and displays nested files.
    await user.click(screen.getByText("/var/www/data"));
    await waitFor(() =>
      expect(backrestService.listSnapshotFiles).toHaveBeenCalledWith(
        expect.objectContaining({ path: "/tmp/backrest-demo/web-data/" }),
      ),
    );
    const indexLabel = await screen.findByText("index.html");

    // Trigger Restore on nested file -> RestoreModal targets real snapshot path.
    const indexRow = indexLabel.closest(
      '[data-testid="snapshot-browser-entry"]',
    ) as HTMLElement;
    await user.click(within(indexRow).getByRole("button"));
    await user.click(await screen.findByTestId("snapshot-restore"));
    let dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("/tmp/backrest-demo/web-data/index.html");
    await user.click(
      within(dialog).getByRole("button", { name: m.button_cancel() }),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    );

    // Trigger Restore directly on mount root -> RestoreModal targets real mount snapshot path.
    const mountRow = screen
      .getByText("/var/www/data")
      .closest('[data-testid="snapshot-browser-entry"]') as HTMLElement;
    await user.click(within(mountRow).getByRole("button"));
    await waitFor(() => {
      const openItem = screen
        .queryAllByTestId("snapshot-restore")
        .find((el) => !el.closest('[hidden], [data-state="closed"]'));
      expect(openItem).toBeDefined();
    });
    const openRestoreItem = screen
      .getAllByTestId("snapshot-restore")
      .find((el) => !el.closest('[hidden], [data-state="closed"]'))!;
    await user.click(openRestoreItem);
    dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("/tmp/backrest-demo/web-data");
    await user.click(
      within(dialog).getByRole("button", { name: m.button_cancel() }),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    );

    // Switching to Filesystem mode loads "/" and displays the filesystem root.
    await user.click(
      within(viewToggle).getByRole("button", {
        name: m.snapshot_browser_view_filesystem(),
      }),
    );
    await waitFor(() =>
      expect(backrestService.listSnapshotFiles).toHaveBeenCalledWith(
        expect.objectContaining({ path: "/" }),
      ),
    );
    expect(await screen.findByText("tmp")).toBeInTheDocument();

    // Switching back to By Container restores container groups cleanly.
    await user.click(
      within(viewToggle).getByRole("button", {
        name: m.snapshot_browser_view_by_container(),
      }),
    );
    expect(await screen.findByText("demo-web")).toBeInTheDocument();
    expect(screen.getByText("index.html")).toBeInTheDocument();
  });

  it("handles shared host bind mounts across two containers without TreeView key collisions", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "cid-web",
            name: "web",
            state: "running",
            mounts: [
              {
                type: "bind",
                source: "/srv/shared",
                destination: "/app/data",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
                resolvedPath: "/srv/shared",
                recommended: true,
              },
            ],
          }),
          create(DockerContainerSchema, {
            id: "cid-worker",
            name: "worker",
            state: "running",
            mounts: [
              {
                type: "bind",
                source: "/srv/shared",
                destination: "/worker/data",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
                resolvedPath: "/srv/shared",
                recommended: true,
              },
            ],
          }),
        ],
      }),
    );

    vi.mocked(backrestService.listSnapshotFiles).mockResolvedValue(
      create(ListSnapshotFilesResponseSchema, {
        path: "/srv/shared/",
        entries: [
          create(LsEntrySchema, {
            name: "shared.txt",
            type: "file",
            path: "/srv/shared/shared.txt",
            size: 64n,
          }),
        ],
      }),
    );

    const dockerPlan = makePlan({
      id: "docker-shared",
      repo: "repo1",
      paths: ["/srv/shared"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          { containerName: "web", autoSyncMounts: true },
          { containerName: "worker", autoSyncMounts: true },
        ],
      }),
    });

    const { user } = renderWithProviders(
      <SnapshotBrowser
        repoId="repo1"
        planId="docker-shared"
        snapshotId="snap-shared"
        snapshotPaths={["/srv/shared"]}
      />,
      {
        config: makeConfig({
          repos: [makeRepo({ id: "repo1", guid: "g1" })],
          plans: [dockerPlan],
        }),
      },
    );

    const appMountLabel = await screen.findByText("/app/data");
    const workerMountLabel = screen.getByText("/worker/data");

    const appBranch = document.querySelector(
      '[data-part="branch"][data-value="container:web::mount:/app/data::/srv/shared"]',
    ) as HTMLElement;
    const workerBranch = document.querySelector(
      '[data-part="branch"][data-value="container:worker::mount:/worker/data::/srv/shared"]',
    ) as HTMLElement;
    expect(appBranch).toBeTruthy();
    expect(workerBranch).toBeTruthy();

    await user.click(appMountLabel);
    await waitFor(() =>
      expect(appBranch).toHaveAttribute("data-state", "open"),
    );
    expect(workerBranch).toHaveAttribute("data-state", "closed");
    expect(await within(appBranch).findByText("shared.txt")).toBeVisible();

    await user.click(workerMountLabel);
    await waitFor(() =>
      expect(workerBranch).toHaveAttribute("data-state", "open"),
    );
    expect(await within(workerBranch).findByText("shared.txt")).toBeVisible();
    expect(screen.getAllByText("shared.txt")).toHaveLength(2);
  });

  it("falls back to target.cachedDirectPaths when Docker daemon is unavailable", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: false,
        containers: [],
      }),
    );

    const dockerPlan = makePlan({
      id: "docker-offline",
      repo: "repo1",
      paths: ["/srv/pg/data", "/srv/unmapped"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          {
            containerName: "pg-offline",
            autoSyncMounts: true,
            cachedDirectPaths: ["/srv/pg/data"],
          },
        ],
      }),
    });

    renderWithProviders(
      <SnapshotBrowser
        repoId="repo1"
        planId="docker-offline"
        snapshotId="snap-offline"
        snapshotPaths={["/srv/pg/data", "/srv/unmapped"]}
      />,
      {
        config: makeConfig({
          repos: [makeRepo({ id: "repo1", guid: "g1" })],
          plans: [dockerPlan],
        }),
      },
    );

    expect(await screen.findByText("pg-offline")).toBeInTheDocument();
    expect(screen.getByText("/srv/pg/data")).toBeInTheDocument();
    expect(screen.getByText(m.snapshot_browser_other_paths())).toBeInTheDocument();
    expect(screen.getByText("/srv/unmapped")).toBeInTheDocument();
  });

  const lsResp = (path: string, entries: Array<{ name: string; type: string; path: string; size?: bigint }> = []) =>
    create(ListSnapshotFilesResponseSchema, { path, entries: entries.map((e) => create(LsEntrySchema, e)) });

  it("treats symlinks and single-file mounts as leaves, caches folders, and collapses while loading", async () => {
    let resolveSlow!: (v: any) => void;
    vi.mocked(backrestService.listSnapshotFiles).mockImplementation(async (req: any) => {
      if (req.path === "/") return lsResp("/", [{ name: "dirA", type: "dir", path: "/dirA" }, { name: "slow", type: "dir", path: "/slow" }, { name: "linkA", type: "symlink", path: "/linkA" }]);
      if (req.path === "/dirA/") return lsResp("/dirA/", [{ name: "a.txt", type: "file", path: "/dirA/a.txt", size: 10n }]);
      if (req.path === "/slow/") return new Promise((res) => { resolveSlow = res; }) as any;
      return lsResp(req.path);
    });
    const { user, unmount } = renderWithProviders(<SnapshotBrowser repoId="repo1" snapshotId="snap-cache" />);
    const link = await screen.findByText("linkA");
    expect(link.closest('[data-part="branch-control"]')).toBeNull();
    await user.click(link);
    expect(backrestService.listSnapshotFiles).not.toHaveBeenCalledWith(expect.objectContaining({ path: "/linkA/" }));
    const dir = screen.getByText("dirA");
    await user.click(dir);
    expect(await screen.findByText("a.txt")).toBeInTheDocument();
    await user.click(dir);
    await user.click(dir);
    expect(vi.mocked(backrestService.listSnapshotFiles).mock.calls.filter((c) => c[0].path === "/dirA/")).toHaveLength(1);
    const slow = screen.getByText("slow");
    const slowBranch = slow.closest('[data-part="branch"]') as HTMLElement;
    await user.click(slow);
    await waitFor(() => expect(slowBranch).toHaveAttribute("data-state", "open"));
    await user.click(slow);
    await waitFor(() => expect(slowBranch).toHaveAttribute("data-state", "closed"));
    resolveSlow(lsResp("/slow/"));
    unmount();

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(create(ListDockerContainersResponseSchema, {
      available: true,
      containers: [create(DockerContainerSchema, { id: "c1", name: "app", state: "running", mounts: [{ type: "bind", source: "/srv/app.conf", destination: "/etc/app.conf", rw: true, accessMode: DockerMount_AccessMode.ACCESS_DIRECT, resolvedPath: "/srv/app.conf", recommended: true }] })],
    }));
    vi.mocked(backrestService.listSnapshotFiles).mockResolvedValue(lsResp("/srv/app.conf/", [{ name: "app.conf", type: "file", path: "/srv/app.conf", size: 42n }]));
    const dockerPlan = makePlan({ id: "df", repo: "repo1", paths: ["/srv/app.conf"], docker: create(DockerPlanConfigSchema, { containers: [{ containerName: "app", autoSyncMounts: true }] }) });
    const second = renderWithProviders(<SnapshotBrowser repoId="repo1" planId="df" snapshotId="snap-file" snapshotPaths={["/srv/app.conf"]} />, { config: makeConfig({ repos: [makeRepo({ id: "repo1", guid: "g1" })], plans: [dockerPlan] }) });
    await second.user.click(await screen.findByText("/etc/app.conf"));
    await waitFor(() => expect(screen.getByText("/etc/app.conf").closest('[data-part="branch-control"]')).toBeNull());
    expect(screen.queryByText("app.conf")).not.toBeInTheDocument();
  });
});

describe("toResticSnapshotPath", () => {
  it("preserves spaces, POSIX backslashes, and UNC prefixes while normalizing Windows drive paths", () => {
    expect(toResticSnapshotPath("   ")).toBe("");
    expect(toResticSnapshotPath("/dir with space /")).toBe("/dir with space ");
    expect(toResticSnapshotPath("/linux/foo\\bar")).toBe("/linux/foo\\bar");
    expect(toResticSnapshotPath("\\\\server\\share\\dir\\")).toBe("//server/share/dir");
    expect(toResticSnapshotPath("//server/share/dir/")).toBe("//server/share/dir");
    expect(toResticSnapshotPath("c:\\Users\\Alice\\")).toBe("/C/Users/Alice");
  });
});
