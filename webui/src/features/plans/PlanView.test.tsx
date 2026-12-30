import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { PlanView } from "./PlanView";
import { renderWithProviders } from "../../test/render";
import {
  makeConfig,
  makeCapabilities,
  makeRepo,
  makePlan,
  connectError,
  Code,
} from "../../test/proto";
import { backrestService, backrestUIService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import { DockerPlanConfigSchema } from "../../../gen/ts/v1/config_pb";
import {
  DoRepoTaskRequest_Task,
  RuntimeStateSchema,
} from "../../../gen/ts/v1/service_pb";
import {
  DockerContainerSchema,
  DockerMount_AccessMode,
  ListDockerContainersResponseSchema,
} from "../../../gen/ts/v1/uiservice_pb";
import { formatTime } from "../../lib/formatting";
import { resetDockerContainersStore } from "../containers/useDockerContainers";
import { resetRuntimeStateStore } from "../../state/runtimeState";

// The tree/list views pull in Chakra TreeView/Splitter machinery that isn't
// relevant to the action-button behavior under test here, and jsdom lacks
// several of the DOM primitives Zag.js leans on for those widgets. Stub them
// to trivial placeholders per the harness's allowance for mocking modules
// from within the test file (source is not edited).
vi.mock("../operations/OperationListView", () => ({
  OperationListView: () => <div data-testid="operation-list-view-stub" />,
}));
vi.mock("../operations/OperationTreeView", () => ({
  OperationTreeView: () => <div data-testid="operation-tree-view-stub" />,
}));

const config = makeConfig({
  repos: [makeRepo({ id: "test-repo", guid: "test-repo-guid" })],
  plans: [makePlan({ id: "test-plan", repo: "test-repo" })],
});
const plan = config.plans[0];

const openMenu = async (
  user: ReturnType<typeof renderWithProviders>["user"],
) => {
  const trigger = await screen.findByRole("button", { name: "More actions" });
  await user.click(trigger);
};

describe("PlanView", () => {
  beforeEach(() => {
    resetDockerContainersStore();
    resetRuntimeStateStore();
  });

  afterEach(() => {
    resetDockerContainersStore();
    resetRuntimeStateStore();
  });

  it("renders the plan heading, Edit Plan button, and backup button", async () => {
    renderWithProviders(<PlanView plan={plan} />, { config });

    expect(await screen.findByText("test-plan")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: m.app_menu_edit_plan() }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: m.plan_button_backup() }),
    ).toBeInTheDocument();
  });

  it("opens AddPlanModal in edit mode when Edit Plan is clicked", async () => {
    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    const editButton = await screen.findByRole("button", {
      name: m.app_menu_edit_plan(),
    });
    await user.click(editButton);

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(m.add_plan_modal_title_update()),
    ).toBeInTheDocument();
    const nameInput = within(dialog).getByTestId("add-plan-name");
    expect(nameInput).toHaveValue("test-plan");
    expect(nameInput).toBeDisabled();
  });

  it("allows editing the plan even if its target repo is missing", async () => {
    const orphanPlan = makePlan({ id: "orphan-plan", repo: "deleted-repo" });
    const { user } = renderWithProviders(<PlanView plan={orphanPlan} />, {
      config,
    });

    expect(
      await screen.findByText(
        m.plan_repo_not_found({ repo: "deleted-repo", planId: "orphan-plan" }),
      ),
    ).toBeInTheDocument();

    const editButton = screen.getByRole("button", {
      name: m.app_menu_edit_plan(),
    });
    await user.click(editButton);

    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(m.add_plan_modal_title_update()),
    ).toBeInTheDocument();
    expect(within(dialog).getByTestId("add-plan-name")).toHaveValue(
      "orphan-plan",
    );
  });

  it("triggers a backup and shows a success toast when Backup Now is clicked", async () => {
    vi.mocked(backrestService.backup).mockResolvedValue({} as any);
    const successSpy = vi.spyOn(alerts, "success");

    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    const backupButton = await screen.findByRole("button", {
      name: m.plan_button_backup(),
    });
    await user.click(backupButton);

    await waitFor(() => {
      expect(backrestService.backup).toHaveBeenCalledWith(
        expect.objectContaining({ value: "test-plan" }),
      );
    });
    expect(successSpy).toHaveBeenCalledWith(m.plan_backup_scheduled());
  });

  it("shows an error toast when the backup call is rejected", async () => {
    vi.mocked(backrestService.backup).mockRejectedValue(
      connectError(Code.Internal, "boom"),
    );
    const errorSpy = vi.spyOn(alerts, "error");

    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    const backupButton = await screen.findByRole("button", {
      name: m.plan_button_backup(),
    });
    await user.click(backupButton);

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(m.plan_error_backup());
  });

  it("triggers a dry-run backup from the menu with dryRun set", async () => {
    vi.mocked(backrestService.backup).mockResolvedValue({} as any);
    const successSpy = vi.spyOn(alerts, "success");

    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    await openMenu(user);
    const dryRunItem = await screen.findByText(m.op_type_dry_run_backup());
    await user.click(dryRunItem);

    await waitFor(() => {
      expect(backrestService.backup).toHaveBeenCalledWith(
        expect.objectContaining({ value: "test-plan", dryRun: true }),
      );
    });
    expect(successSpy).toHaveBeenCalledWith(m.plan_dry_run_scheduled());
  });

  it("unlocks the repo via the menu and calls doRepoTask with UNLOCK", async () => {
    vi.mocked(backrestService.doRepoTask).mockResolvedValue({} as any);
    const successSpy = vi.spyOn(alerts, "success");

    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    await openMenu(user);
    const unlockItem = await screen.findByText(m.repo_button_unlock());
    await user.click(unlockItem);

    await waitFor(() => {
      expect(backrestService.doRepoTask).toHaveBeenCalledWith(
        expect.objectContaining({
          repoId: "test-repo",
          task: DoRepoTaskRequest_Task.UNLOCK,
        }),
      );
    });
    expect(successSpy).toHaveBeenCalledWith(m.repo_unlock_scheduled());
  });

  it("clears error history via the menu with the plan/repo selector", async () => {
    vi.mocked(backrestService.clearHistory).mockResolvedValue({} as any);
    const successSpy = vi.spyOn(alerts, "success");

    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    await openMenu(user);
    const clearHistoryItem = await screen.findByText(
      m.plan_button_clear_history(),
    );
    await user.click(clearHistoryItem);

    await waitFor(() => {
      expect(backrestService.clearHistory).toHaveBeenCalledWith(
        expect.objectContaining({
          selector: expect.objectContaining({
            planId: "test-plan",
            repoGuid: "test-repo-guid",
          }),
          onlyFailed: true,
        }),
      );
    });
    expect(successSpy).toHaveBeenCalledWith(m.plan_history_cleared());
  });

  it("renders DockerContainerBanner with container details and mounts when viewing a Docker plan", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "cid-pg",
            name: "pg",
            image: "postgres:16",
            state: "running",
            mounts: [
              {
                type: "bind",
                source: "/srv/pg",
                destination: "/var/lib/postgresql/data",
                rw: true,
                accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
                resolvedPath: "/srv/pg",
                recommended: true,
              },
            ],
          }),
        ],
      }),
    );

    const dockerPlan = makePlan({
      id: "docker-pg",
      repo: "test-repo",
      paths: ["/srv/pg"],
      docker: create(DockerPlanConfigSchema, {
        containers: [{ containerName: "pg", autoSyncMounts: true }],
      }),
    });

    renderWithProviders(<PlanView plan={dockerPlan} />, {
      config: makeConfig({
        repos: config.repos,
        plans: [dockerPlan],
      }),
    });

    const banner = await screen.findByTestId("docker-container-banner");
    expect(within(banner).getByTestId("docker-banner-container-pg")).toBeInTheDocument();
    expect(
      await within(banner).findByText("/var/lib/postgresql/data"),
    ).toBeInTheDocument();
  });

  it("renders skipped ACCESS_NEEDS_MOUNT mounts in DockerContainerBanner while omitting read-only system paths", async () => {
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
                accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
                mountHint:
                  "Path /var/lib/docker/volumes/backrest-demo-vol/_data is not readable",
              },
              {
                type: "bind",
                source: "/etc/localtime",
                destination: "/etc/localtime",
                rw: false,
                accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
                skipReason: "system path",
                mountHint: "Path /etc/localtime is not readable",
              },
            ],
          }),
          create(DockerContainerSchema, {
            id: "cid-vol",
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

    const dockerPlan = makePlan({
      id: "docker-demo-stack",
      repo: "test-repo",
      paths: ["/tmp/backrest-demo/web-data"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          { containerName: "demo-web", autoSyncMounts: true },
          { containerName: "demo-vol-only", autoSyncMounts: true },
        ],
      }),
    });

    renderWithProviders(<PlanView plan={dockerPlan} />, {
      config: makeConfig({
        repos: config.repos,
        plans: [dockerPlan],
      }),
    });

    const skippedWebVol = await screen.findByTestId(
      "docker-banner-skipped-mount-demo-web-/var/lib/demo",
    );
    expect(skippedWebVol).toHaveTextContent("backrest-demo-vol");
    expect(skippedWebVol).toHaveTextContent(m.containers_banner_mount_skipped());
    expect(skippedWebVol).toHaveTextContent(
      "Path /var/lib/docker/volumes/backrest-demo-vol/_data is not readable",
    );

    const skippedVolOnly = screen.getByTestId(
      "docker-banner-skipped-mount-demo-vol-only-/data",
    );
    expect(skippedVolOnly).toHaveTextContent("backrest-demo-vol-only");
    expect(skippedVolOnly).toHaveTextContent(m.containers_banner_mount_skipped());

    expect(
      screen.queryByTestId(
        "docker-banner-skipped-mount-demo-web-/etc/localtime",
      ),
    ).not.toBeInTheDocument();
  });

  it("hides Pause menu items when a plan has no active schedule", async () => {
    const { user } = renderWithProviders(<PlanView plan={plan} />, { config });

    await openMenu(user);
    expect(
      screen.queryByRole("menuitem", { name: m.plan_action_pause_1h() }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("menuitem", { name: m.plan_action_resume() }),
    ).not.toBeInTheDocument();
  });

  it("allows pausing and resuming a scheduled plan in read-only external config mode", async () => {
    const scheduledPlan = makePlan({
      id: "scheduled-plan",
      repo: "test-repo",
      schedule: {
        schedule: { case: "cron", value: "0 * * * *" },
      },
    });
    const scheduledConfig = makeConfig({
      repos: config.repos,
      plans: [scheduledPlan],
    });
    const pausedUntilMs = Date.now() + 3600 * 1000;
    vi.mocked(backrestService.pausePlan)
      .mockResolvedValueOnce(
        create(RuntimeStateSchema, {
          pausedPlansUntilMs: { "scheduled-plan": BigInt(pausedUntilMs) },
          serverTimeMs: BigInt(Date.now()),
          serverTimezone: "UTC",
          serverTimezoneOffsetSeconds: 0,
        }),
      )
      .mockResolvedValueOnce(create(RuntimeStateSchema, {}));

    const { user } = renderWithProviders(<PlanView plan={scheduledPlan} />, {
      config: scheduledConfig,
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    expect(
      await screen.findByRole("button", { name: m.app_menu_view_plan() }),
    ).toBeInTheDocument();

    await openMenu(user);
    const pauseItem = await screen.findByRole("menuitem", {
      name: m.plan_action_pause_1h(),
    });
    await user.click(pauseItem);

    await waitFor(() => {
      expect(backrestService.pausePlan).toHaveBeenCalledWith(
        expect.objectContaining({
          planId: "scheduled-plan",
          durationSeconds: 3600n,
        }),
      );
    });

    const expectedLabel = m.plan_paused_until({
      time: formatTime(pausedUntilMs),
    });
    expect(await screen.findByText(expectedLabel)).toBeInTheDocument();
    const resumeButton = screen.getByTestId("plan-resume");
    expect(resumeButton).toHaveTextContent(m.plan_action_resume());

    await user.click(resumeButton);

    await waitFor(() => {
      expect(backrestService.pausePlan).toHaveBeenLastCalledWith(
        expect.objectContaining({
          planId: "scheduled-plan",
          durationSeconds: 0n,
        }),
      );
    });
    await waitFor(() => {
      expect(screen.queryByText(expectedLabel)).not.toBeInTheDocument();
      expect(screen.queryByTestId("plan-resume")).not.toBeInTheDocument();
    });
  });

  it("renders the plan description under the header when set", async () => {
    const describedPlan = makePlan({
      id: "described-plan",
      repo: "test-repo",
      description: "Daily backup of photos",
    });
    renderWithProviders(<PlanView plan={describedPlan} />, {
      config: makeConfig({ repos: config.repos, plans: [describedPlan] }),
    });

    expect(
      await screen.findByText("Daily backup of photos"),
    ).toBeInTheDocument();
  });

  it("shows pending repo banner linking to /repo/:id and disables Backup Now, Dry Run, Unlock, Run Command, and Pause when target repo is pending", async () => {
    const pendingRepo = makeRepo({
      id: "pending-repo",
      guid: "",
      uri: "sftp:nas:/backups",
    });
    const pendingPlan = makePlan({
      id: "pending-plan",
      repo: "pending-repo",
      schedule: {
        schedule: { case: "cron", value: "0 * * * *" },
      },
    });
    const pendingConfig = makeConfig({
      repos: [pendingRepo],
      plans: [pendingPlan],
    });

    const { user } = renderWithProviders(<PlanView plan={pendingPlan} />, {
      config: pendingConfig,
    });

    const banner = await screen.findByTestId("plan-repo-pending-banner");
    expect(banner).toHaveTextContent(
      m.plan_repo_pending_banner({ repo: "pending-repo" }),
    );
    const repoLink = screen.getByTestId("plan-repo-pending-link");
    expect(repoLink).toHaveAttribute("href", "#/repo/pending-repo");
    expect(
      screen.getByText(m.repo_badge_pending_initialization()),
    ).toBeInTheDocument();

    // Primary Backup Now button is disabled.
    const backupButton = screen.getByTestId("plan-backup-now");
    expect(backupButton).toBeDisabled();

    // Edit Plan remains usable.
    expect(screen.getByTestId("plan-edit")).toBeEnabled();

    // Menu items for Dry Run, Run Command, Unlock, and Pause are disabled.
    await openMenu(user);
    for (const label of [
      m.op_type_dry_run_backup(),
      m.op_type_run_command(),
      m.repo_button_unlock(),
      m.plan_action_pause_1h(),
      m.plan_action_pause_6h(),
      m.plan_action_pause_24h(),
      m.plan_action_pause_7d(),
    ]) {
      const item = await screen.findByRole("menuitem", { name: label });
      expect(item).toHaveAttribute("aria-disabled", "true");
    }
  });
});
