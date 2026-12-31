import React, { useEffect } from "react";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { AddPlanModal } from "../plans/AddPlanModal";
import {
  DockerContainerBanner,
  DockerHookPresets,
  DockerMountScopeSection,
  hasDockerLifecycleMode,
  setAutoSyncInTarget,
} from "./DockerPlanControls";
import { useShowModal } from "../../components/common/ModalManager";
import { renderWithProviders } from "../../test/render";
import { makeConfig, makePlan, makeRepo } from "../../test/proto";
import { backrestService, backrestUIService } from "../../api/client";
import {
  DockerContainerSchema,
  DockerMount_AccessMode,
  ListDockerContainersResponseSchema,
  type DockerContainer,
} from "../../../gen/ts/v1/uiservice_pb";
import {
  ConfigSchema,
  DockerPlanConfigSchema,
  Hook_DockerLifecycle_Mode,
  Hook_OnError,
  Hook_Scope,
  type Config,
  type Plan,
} from "../../../gen/ts/v1/config_pb";
import { resetDockerContainersStore } from "./useDockerContainers";

const CreateModalHarness = ({
  initialContainers,
}: {
  initialContainers: DockerContainer[];
}) => {
  const showModal = useShowModal();
  useEffect(() => {
    showModal(
      <AddPlanModal
        template={null}
        dockerMode
        initialContainers={initialContainers}
      />,
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return null;
};

const EditModalHarness = ({
  template,
  onSaveOverride,
}: {
  template: Plan;
  onSaveOverride?: (plan: Plan) => Promise<void>;
}) => {
  const showModal = useShowModal();
  useEffect(() => {
    showModal(
      <AddPlanModal
        template={template}
        dockerMode
        onSaveOverride={onSaveOverride}
      />,
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return null;
};

const makePgContainer = () =>
  create(DockerContainerSchema, {
    id: "cid-pg",
    name: "pg-main",
    image: "postgres:16",
    state: "running",
    composeProject: "stack",
    composeService: "db",
    isDatabase: true,
    mounts: [
      {
        type: "bind",
        source: "/srv/pg/data",
        destination: "/var/lib/postgresql/data",
        rw: true,
        accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
        resolvedPath: "/userdata/pg/data",
        recommended: true,
      },
      {
        type: "bind",
        source: "/srv/pg/extra",
        destination: "/var/lib/postgresql/extra",
        rw: true,
        accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
        resolvedPath: "/userdata/pg/extra",
        recommended: true,
      },
      {
        type: "volume",
        name: "pg_wal",
        source: "/var/lib/docker/volumes/pg_wal/_data",
        destination: "/var/lib/postgresql/wal",
        rw: true,
        accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
        recommended: false,
        skipReason: "not readable",
        mountHint:
          "Mount /var/lib/docker/volumes:/var/lib/docker/volumes:ro into the Backrest container",
      },
      {
        type: "tmpfs",
        destination: "/run/postgresql",
        accessMode: DockerMount_AccessMode.ACCESS_UNAVAILABLE,
        recommended: false,
        skipReason: "tmpfs",
      },
    ],
  });

describe("AddPlanModal multi-container Docker integration", () => {
  beforeEach(() => {
    resetDockerContainersStore();
  });

  afterEach(() => {
    resetDockerContainersStore();
  });

  it("badges containers in other plans, renders mount hints for unreadable volumes, configures ActionDocker hooks, and saves", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const pgContainer = makePgContainer();

    const redisContainer = create(DockerContainerSchema, {
      id: "cid-redis",
      name: "redis",
      image: "redis:7",
      state: "running",
      composeProject: "stack",
      composeService: "cache",
      isDatabase: true,
      mounts: [
        {
          type: "bind",
          source: "/srv/redis/data",
          destination: "/data",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/userdata/redis/data",
          recommended: true,
        },
      ],
    });

    const workerContainer = create(DockerContainerSchema, {
      id: "cid-worker",
      name: "worker",
      image: "worker:1",
      state: "running",
      composeProject: "stack",
      composeService: "worker",
      mounts: [
        {
          type: "bind",
          source: "/srv/worker/data",
          destination: "/work",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/userdata/worker/data",
          recommended: true,
        },
      ],
    });

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [pgContainer, redisContainer, workerContainer],
      }),
    );

    const dailyPlan = makePlan({
      id: "docker-daily",
      repo: "r1",
      paths: ["/userdata/redis/data"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          {
            containerName: "redis",
            composeProject: "stack",
            composeService: "cache",
            autoSyncMounts: true,
            cachedDirectPaths: ["/userdata/redis/data"],
          },
        ],
      }),
    });

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [dailyPlan],
    });

    let savedConfig: Config | null = null;
    vi.mocked(backrestService.setConfig).mockImplementation(async (cfg) => {
      const created = create(ConfigSchema, cfg);
      savedConfig = created;
      return created;
    });

    renderWithProviders(
      <CreateModalHarness initialContainers={[pgContainer]} />,
      { config },
    );

    expect(
      await screen.findByText(m.containers_modal_title_create()),
    ).toBeInTheDocument();
    expect(screen.getByTestId("add-plan-name")).toHaveValue("docker-pg-main");
    expect(screen.getByTestId("docker-db-hint")).toBeInTheDocument();

    // Unreadable volume shows 3-state rule control with Include disabled, Auto & Exclude enabled, and mount hint.
    const walRow = screen.getByTestId(
      "docker-mount-row-pg-main-/var/lib/postgresql/wal",
    );
    expect(
      within(walRow).getByRole("button", {
        name: m.containers_mount_rule_include(),
      }),
    ).toBeDisabled();
    expect(
      within(walRow).getByRole("button", {
        name: m.containers_mount_rule_exclude(),
      }),
    ).not.toBeDisabled();
    expect(
      screen.getByTestId("docker-mount-hint-pg-main-/var/lib/postgresql/wal"),
    ).toHaveTextContent("/var/lib/docker/volumes:/var/lib/docker/volumes:ro");

    // Defaults to zero hooks (safe for read-only Docker sockets).
    expect(
      screen.queryByTestId("hook-docker-lifecycle-fields"),
    ).not.toBeInTheDocument();

    // Container already protected in another plan is badged in the picker, yet remains selectable.
    const redisBadge = await screen.findByTestId("docker-picker-badge-redis");
    expect(redisBadge).toHaveTextContent(
      m.containers_in_plan_badge({ plans: "docker-daily" }),
    );
    const redisPickerRow = screen.getByTestId("docker-picker-row-redis");
    expect(within(redisPickerRow).getByRole("checkbox")).not.toBeDisabled();

    // Quick-add the remaining containers from Compose project "stack" (redis + worker).
    await user.click(screen.getByTestId("docker-add-stack-stack"));
    expect(
      await screen.findByTestId("docker-selected-container-redis"),
    ).toBeInTheDocument();
    expect(
      screen.getByTestId("docker-selected-container-worker"),
    ).toBeInTheDocument();

    // Select target repository.
    const repoSelect = screen.getByRole("combobox", {
      name: m.add_plan_modal_field_repository(),
    });
    await user.click(repoSelect);
    await user.click(await screen.findByRole("option", { name: "r1" }));

    // Exclude pg-main's /var/lib/postgresql/extra direct mount -> records an exclusion.
    const extraRow = screen.getByTestId(
      "docker-mount-row-pg-main-/var/lib/postgresql/extra",
    );
    const extraAutoBtn = within(extraRow).getByRole("button", {
      name: m.containers_mount_rule_auto(),
    });
    const extraExcludeBtn = within(extraRow).getByRole("button", {
      name: m.containers_mount_rule_exclude(),
    });
    expect(extraAutoBtn).toHaveAttribute("aria-pressed", "true");
    await user.click(extraExcludeBtn);
    expect(extraExcludeBtn).toHaveAttribute("aria-pressed", "true");

    // Add first-class paired DockerLifecycle hook; button disables to prevent duplicates.
    const stopStartBtn = screen.getByTestId("docker-add-stop-start-hooks");
    await user.click(stopStartBtn);
    const dockerHookCards = await screen.findAllByTestId(
      "hook-docker-lifecycle-fields",
    );
    expect(dockerHookCards).toHaveLength(1);
    expect(stopStartBtn).toBeDisabled();

    // Save the plan.
    await user.click(screen.getByTestId("add-plan-submit"));

    await waitFor(() => {
      expect(savedConfig).not.toBeNull();
    });
    const savedPlan = savedConfig!.plans.find((p) => p.id === "docker-pg-main");
    expect(savedPlan).toBeDefined();
    expect(savedPlan!.paths).toEqual([]);
    expect(savedPlan!.docker?.containers).toHaveLength(3);
    const savedPg = savedPlan!.docker?.containers.find(
      (c) => c.containerName === "pg-main",
    );
    expect(savedPg?.autoSyncMounts).toBe(true);
    expect(savedPg?.excludedMountDestinations).toEqual([
      "/var/lib/postgresql/extra",
    ]);
    expect(savedPg?.cachedDirectPaths).toEqual(["/userdata/pg/data"]);
    const savedRedis = savedPlan!.docker?.containers.find(
      (c) => c.containerName === "redis",
    );
    expect(savedRedis?.cachedDirectPaths).toEqual(["/userdata/redis/data"]);
    const savedWorker = savedPlan!.docker?.containers.find(
      (c) => c.containerName === "worker",
    );
    expect(savedWorker?.cachedDirectPaths).toEqual(["/userdata/worker/data"]);

    expect(savedPlan!.hooks).toHaveLength(1);
    expect(savedPlan!.hooks[0].triggers).toHaveLength(1);
    expect(savedPlan!.hooks[0].triggers[0].scope).toBe(Hook_Scope.TASK_BACKUP);
    expect(savedPlan!.hooks[0].triggers[0].edges).toEqual([]);
    expect(savedPlan!.hooks[0].onError).toBe(Hook_OnError.FATAL);
    expect(savedPlan!.hooks[0].action.case).toBe("actionDockerLifecycle");
    if (savedPlan!.hooks[0].action.case === "actionDockerLifecycle") {
      expect(savedPlan!.hooks[0].action.value.mode).toBe(
        Hook_DockerLifecycle_Mode.STOP_AND_RESTART,
      );
      expect(savedPlan!.hooks[0].action.value.stopTimeoutSeconds).toBe(10);
      expect(savedPlan!.hooks[0].action.value.onlyRestoreAffected).toBe(true);
    }
  });

  it("drops unchecked direct paths from online containers while preserving offline sibling cachedDirectPaths", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const pgContainer = makePgContainer();

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [pgContainer],
      }),
    );

    const mixedPlan = makePlan({
      id: "docker-mixed",
      repo: "r1",
      paths: ["/srv/offline", "/userdata/pg/data", "/userdata/pg/extra"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          {
            containerName: "pg-main",
            autoSyncMounts: true,
            cachedDirectPaths: ["/userdata/pg/data", "/userdata/pg/extra"],
          },
          {
            containerName: "offline-app",
            autoSyncMounts: true,
            cachedDirectPaths: ["/srv/offline"],
          },
        ],
      }),
    });

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [mixedPlan],
    });

    let savedConfig: Config | null = null;
    vi.mocked(backrestService.setConfig).mockImplementation(async (cfg) => {
      const created = create(ConfigSchema, cfg);
      savedConfig = created;
      return created;
    });

    renderWithProviders(<EditModalHarness template={mixedPlan} />, { config });

    // Exclude /var/lib/postgresql/extra on online pg-main while offline-app is missing.
    const extraRow = await screen.findByTestId(
      "docker-mount-row-pg-main-/var/lib/postgresql/extra",
    );
    await user.click(
      within(extraRow).getByRole("button", {
        name: m.containers_mount_rule_exclude(),
      }),
    );

    await user.click(screen.getByTestId("add-plan-submit"));

    await waitFor(() => {
      expect(savedConfig).not.toBeNull();
    });
    const updated = savedConfig!.plans.find((p) => p.id === "docker-mixed")!;
    const updatedPg = updated.docker?.containers.find(
      (c) => c.containerName === "pg-main",
    );
    expect(updatedPg?.cachedDirectPaths).toEqual(["/userdata/pg/data"]);
    const updatedOffline = updated.docker?.containers.find(
      (c) => c.containerName === "offline-app",
    );
    expect(updatedOffline?.cachedDirectPaths).toEqual(["/srv/offline"]);
  });

  it("does not query local Docker or overwrite paths during remote multihost plan edits", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const listMock = vi.mocked(backrestUIService.listDockerContainers);
    listMock.mockClear();

    const remotePlan = makePlan({
      id: "remote-pg",
      repo: "remote-repo",
      paths: ["/remote/pg/data"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          {
            containerName: "pg-main",
            autoSyncMounts: true,
            cachedDirectPaths: ["/remote/pg/data"],
          },
        ],
      }),
    });

    const config = makeConfig({
      repos: [makeRepo({ id: "remote-repo", guid: "g-remote" })],
      plans: [],
    });

    let capturedRemotePlan: Plan | undefined;
    const onSaveOverride = vi.fn(async (plan: Plan) => {
      capturedRemotePlan = plan;
    });

    renderWithProviders(
      <EditModalHarness
        template={remotePlan}
        onSaveOverride={onSaveOverride}
      />,
      { config },
    );

    expect(
      await screen.findByTestId("docker-selected-container-pg-main"),
    ).toBeInTheDocument();
    expect(screen.queryByTestId("docker-picker-filter")).not.toBeInTheDocument();
    expect(listMock).not.toHaveBeenCalled();

    await user.click(screen.getByTestId("add-plan-submit"));

    await waitFor(() => {
      expect(onSaveOverride).toHaveBeenCalledTimes(1);
    });
    expect(onSaveOverride).toHaveBeenCalledWith(
      expect.objectContaining({ paths: ["/remote/pg/data"] }),
    );
    expect(capturedRemotePlan).toBeDefined();
  });

  it("shows a 0-direct-mounts warning banner with deduplicated mount hints and updates as mounts are toggled", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const volumeHint =
      "Mount /var/lib/docker/volumes:/var/lib/docker/volumes:ro into the Backrest container";
    const bindHint =
      "Mount /srv/app/config:/srv/app/config:ro into the Backrest container";

    const needsMountOnly = create(DockerContainerSchema, {
      id: "cid-unreadable",
      name: "app-unreadable",
      image: "nginx:alpine",
      state: "running",
      mounts: [
        {
          type: "volume",
          name: "vol_a",
          source: "/var/lib/docker/volumes/vol_a/_data",
          destination: "/data/a",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
          mountHint: volumeHint,
        },
        {
          type: "volume",
          name: "vol_b",
          source: "/var/lib/docker/volumes/vol_b/_data",
          destination: "/data/b",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
          mountHint: volumeHint,
        },
        {
          type: "bind",
          source: "/srv/app/config",
          destination: "/etc/app",
          rw: false,
          accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
          mountHint: bindHint,
        },
      ],
    });

    const oneDirectMount = create(DockerContainerSchema, {
      id: "cid-direct",
      name: "app-direct",
      image: "nginx:alpine",
      state: "running",
      mounts: [
        {
          type: "bind",
          source: "/srv/direct",
          destination: "/data",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/userdata/direct",
          recommended: true,
        },
        {
          type: "volume",
          name: "vol_c",
          source: "/var/lib/docker/volumes/vol_c/_data",
          destination: "/vol",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
          mountHint: volumeHint,
        },
      ],
    });

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [needsMountOnly, oneDirectMount],
      }),
    );

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [],
    });

    const firstRender = renderWithProviders(
      <CreateModalHarness initialContainers={[needsMountOnly]} />,
      { config },
    );

    const warningBanner = await screen.findByTestId(
      "docker-no-direct-mounts-warning",
    );
    expect(warningBanner).toHaveTextContent(
      m.containers_no_direct_mounts_title(),
    );
    expect(warningBanner).toHaveTextContent("app-unreadable");
    const hintsContainer = within(warningBanner).getByTestId(
      "docker-no-direct-mounts-hints",
    );
    expect(hintsContainer).toHaveTextContent(volumeHint);
    expect(hintsContainer).toHaveTextContent(bindHint);
    expect(within(hintsContainer).getAllByText(/Mount \//)).toHaveLength(2);

    firstRender.unmount();
    resetDockerContainersStore();

    renderWithProviders(
      <CreateModalHarness initialContainers={[oneDirectMount]} />,
      { config },
    );

    const dataRow = await screen.findByTestId(
      "docker-mount-row-app-direct-/data",
    );
    expect(
      screen.queryByTestId("docker-no-direct-mounts-warning"),
    ).not.toBeInTheDocument();

    await user.click(
      within(dataRow).getByRole("button", {
        name: m.containers_mount_rule_exclude(),
      }),
    );
    expect(
      await screen.findByTestId("docker-no-direct-mounts-warning"),
    ).toHaveTextContent("app-direct");

    await user.click(
      within(dataRow).getByRole("button", {
        name: m.containers_mount_rule_auto(),
      }),
    );
    expect(
      screen.queryByTestId("docker-no-direct-mounts-warning"),
    ).not.toBeInTheDocument();
  });

  it("supports pinning Include and excluding ACCESS_NEEDS_MOUNT volumes under Auto-sync, and switches to checkboxes when Auto-sync is OFF", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const appContainer = create(DockerContainerSchema, {
      id: "cid-app",
      name: "app-3state",
      image: "alpine:latest",
      state: "running",
      mounts: [
        {
          type: "bind",
          source: "/srv/app/data",
          destination: "/data",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/srv/app/data",
          recommended: true,
        },
        {
          type: "volume",
          name: "scratch_vol",
          source: "/var/lib/docker/volumes/scratch_vol/_data",
          destination: "/scratch",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT,
          mountHint: "Path /var/lib/docker/volumes/scratch_vol/_data is not readable",
        },
      ],
    });

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [appContainer],
      }),
    );

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [],
    });

    let savedConfig: Config | null = null;
    vi.mocked(backrestService.setConfig).mockImplementation(async (cfg) => {
      const created = create(ConfigSchema, cfg);
      savedConfig = created;
      return created;
    });

    renderWithProviders(
      <CreateModalHarness initialContainers={[appContainer]} />,
      { config },
    );

    const dataRow = await screen.findByTestId(
      "docker-mount-row-app-3state-/data",
    );
    const scratchRow = screen.getByTestId(
      "docker-mount-row-app-3state-/scratch",
    );

    // Pin /data explicitly to Include -> saved in mountDestinations.
    await user.click(
      within(dataRow).getByRole("button", {
        name: m.containers_mount_rule_include(),
      }),
    );
    // Explicitly exclude unreadable /scratch -> saved in excludedMountDestinations.
    await user.click(
      within(scratchRow).getByRole("button", {
        name: m.containers_mount_rule_exclude(),
      }),
    );

    // Turn Auto-sync OFF -> switches from 3-state control to 2-state checkboxes, preserving /data.
    await user.click(screen.getByTestId("docker-auto-sync-toggle-app-3state"));
    expect(
      screen.queryByTestId("docker-mount-rule-app-3state-/data"),
    ).not.toBeInTheDocument();
    expect(within(dataRow).getByRole("checkbox")).toBeChecked();
    expect(within(scratchRow).getByRole("checkbox")).toBeDisabled();

    // Turn Auto-sync back ON, re-pin /data to Include and exclude /scratch, then save.
    await user.click(screen.getByTestId("docker-auto-sync-toggle-app-3state"));
    expect(
      await screen.findByTestId("docker-mount-rule-app-3state-/data"),
    ).toBeInTheDocument();
    await user.click(
      within(dataRow).getByRole("button", {
        name: m.containers_mount_rule_include(),
      }),
    );
    await user.click(
      within(scratchRow).getByRole("button", {
        name: m.containers_mount_rule_exclude(),
      }),
    );

    // Select repository and save.
    const repoSelect = screen.getByRole("combobox", {
      name: m.add_plan_modal_field_repository(),
    });
    await user.click(repoSelect);
    await user.click(await screen.findByRole("option", { name: "r1" }));
    await user.click(screen.getByTestId("add-plan-submit"));

    await waitFor(() => {
      expect(savedConfig).not.toBeNull();
    });
    const savedPlan = savedConfig!.plans.find(
      (p) => p.id === "docker-app-3state",
    )!;
    const savedTarget = savedPlan.docker!.containers[0];
    expect(savedTarget.mountDestinations).toEqual(["/data"]);
    expect(savedTarget.excludedMountDestinations).toEqual(["/scratch"]);
  });

  it("toggles container picker checkboxes when clicking visible checkmark controls or container labels", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const pgContainer = makePgContainer();
    const redisContainer = create(DockerContainerSchema, {
      id: "cid-redis",
      name: "redis",
      image: "redis:7",
      state: "running",
      mounts: [
        {
          type: "bind",
          source: "/srv/redis/data",
          destination: "/data",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/userdata/redis/data",
          recommended: true,
        },
      ],
    });
    const workerContainer = create(DockerContainerSchema, {
      id: "cid-worker",
      name: "worker",
      image: "worker:1",
      state: "running",
      mounts: [
        {
          type: "bind",
          source: "/srv/worker/data",
          destination: "/work",
          rw: true,
          accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
          resolvedPath: "/userdata/worker/data",
          recommended: true,
        },
      ],
    });

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [pgContainer, redisContainer, workerContainer],
      }),
    );

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [],
    });

    renderWithProviders(
      <CreateModalHarness initialContainers={[pgContainer]} />,
      { config },
    );

    const filterInput = await screen.findByTestId("docker-picker-filter");
    const redisRow = await screen.findByTestId("docker-picker-row-redis");
    const workerRow = await screen.findByTestId("docker-picker-row-worker");
    const pgRow = screen.getByTestId("docker-picker-row-pg-main");

    // Ensure FieldContext does not bind checkboxes to the filter input or share one id.
    const checkboxInputs = [pgRow, redisRow, workerRow].map((row) =>
      within(row).getByRole("checkbox"),
    );
    const checkboxLabels = [pgRow, redisRow, workerRow].map(
      (row) => row.querySelector("label")!,
    );
    const ids = checkboxInputs.map((input) => input.id);
    expect(new Set(ids).size).toBe(3);
    for (let i = 0; i < checkboxInputs.length; i++) {
      expect(checkboxInputs[i].id).toBeTruthy();
      expect(checkboxInputs[i].id).not.toBe(filterInput.id);
      expect(checkboxLabels[i]).toHaveAttribute("for", checkboxInputs[i].id);
    }

    // Click the visible checkmark control (not the hidden input) to select redis.
    const redisControl = redisRow.querySelector('[data-part="control"]')!;
    expect(redisControl).toBeTruthy();
    await user.click(redisControl);
    expect(
      await screen.findByTestId("docker-selected-container-redis"),
    ).toBeInTheDocument();
    expect(within(redisRow).getByRole("checkbox")).toBeChecked();

    // Click the visible container label text to select worker.
    await user.click(within(workerRow).getByText("worker"));
    expect(
      await screen.findByTestId("docker-selected-container-worker"),
    ).toBeInTheDocument();
    expect(within(workerRow).getByRole("checkbox")).toBeChecked();

    // Clicking the visible checkmark control again unselects redis.
    await user.click(redisControl);
    await waitFor(() => {
      expect(
        screen.queryByTestId("docker-selected-container-redis"),
      ).not.toBeInTheDocument();
    });
    expect(within(redisRow).getByRole("checkbox")).not.toBeChecked();
  });

  it("toggles individual manual-mode mount checkboxes via visible controls without id collision", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const pgContainer = makePgContainer();

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [pgContainer],
      }),
    );

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
      plans: [],
    });

    renderWithProviders(
      <CreateModalHarness initialContainers={[pgContainer]} />,
      { config },
    );

    const autoSyncToggle = await screen.findByTestId(
      "docker-auto-sync-toggle-pg-main",
    );
    await user.click(autoSyncToggle);

    const dataRow = await screen.findByTestId(
      "docker-mount-row-pg-main-/var/lib/postgresql/data",
    );
    const extraRow = screen.getByTestId(
      "docker-mount-row-pg-main-/var/lib/postgresql/extra",
    );

    const dataInput = within(dataRow).getByRole("checkbox");
    const extraInput = within(extraRow).getByRole("checkbox");
    expect(dataInput.id).toBeTruthy();
    expect(extraInput.id).toBeTruthy();
    expect(dataInput.id).not.toBe(extraInput.id);
    expect(dataRow.querySelector("label")).toHaveAttribute("for", dataInput.id);
    expect(extraRow.querySelector("label")).toHaveAttribute(
      "for",
      extraInput.id,
    );
    expect(dataInput).toBeChecked();
    expect(extraInput).toBeChecked();

    const extraControl = extraRow.querySelector('[data-part="control"]')!;
    await user.click(extraControl);

    expect(extraInput).not.toBeChecked();
    expect(dataInput).toBeChecked();
  });

  it("truncates long Docker image names gracefully while preserving full text and tooltip", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const longImage =
      "ghcr.io/organization/very-long-service-name/subpath:v1.2.3@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

    const container = create(DockerContainerSchema, {
      id: "cid-long-img",
      name: "app-long-img",
      image: longImage,
      state: "running",
      mounts: [],
    });

    renderWithProviders(
      <DockerContainerBanner
        dockerCfg={{ containers: [{ containerName: "app-long-img" }] }}
        containersByName={{ "app-long-img": container }}
      />,
    );

    const imageCode = screen.getByTestId("docker-banner-image-app-long-img");
    expect(imageCode).toHaveTextContent(longImage);

    const codeStyle = getComputedStyle(imageCode);
    expect(codeStyle.overflow).toBe("hidden");
    expect(codeStyle.maxWidth).toBe("100%");
    expect(codeStyle.minWidth === "0" || codeStyle.minWidth === "0px").toBe(
      true,
    );

    const innerSpan = imageCode.querySelector("span");
    expect(innerSpan).not.toBeNull();
    const spanStyle = getComputedStyle(innerSpan!);
    expect(spanStyle.display).toBe("block");
    expect(spanStyle.overflow).toBe("hidden");
    expect(spanStyle.textOverflow).toBe("ellipsis");
    expect(spanStyle.whiteSpace).toBe("nowrap");

    // Hovering reveals the full image name in the tooltip.
    await user.hover(imageCode);
    await waitFor(() => {
      const matches = screen.getAllByText(longImage);
      expect(matches.length).toBeGreaterThanOrEqual(2);
    });
  });

  it("deduplicates Docker lifecycle presets", () => {
    expect(
      hasDockerLifecycleMode(
        [
          {
            triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
            actionDockerLifecycle: { mode: "MODE_STOP_AND_RESTART" },
          },
        ],
        "MODE_STOP_AND_RESTART",
      ),
    ).toBe(true);
    expect(
      hasDockerLifecycleMode(
        [
          {
            triggers: [{ scope: "SCOPE_TASK_BACKUP" }],
            actionDockerLifecycle: { mode: "MODE_PAUSE_AND_UNPAUSE" },
          },
        ],
        "MODE_STOP_AND_RESTART",
      ),
    ).toBe(false);
  });

  it("preserves non-ACCESS_DIRECT rules, omits /etc/localtime hints, and disables duplicate lifecycle preset", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    const mounts = [
      { type: "bind", source: "/srv/data", destination: "/data", rw: true, accessMode: DockerMount_AccessMode.ACCESS_DIRECT, resolvedPath: "/srv/data", recommended: true },
      { type: "volume", name: "scratch", source: "/var/lib/docker/volumes/scratch/_data", destination: "/scratch", rw: true, accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT, mountHint: "Mount /scratch" },
      { type: "bind", source: "/etc/localtime", destination: "/etc/localtime", rw: false, accessMode: DockerMount_AccessMode.ACCESS_NEEDS_MOUNT, mountHint: "Mount /etc/localtime" },
    ];
    const container = create(DockerContainerSchema, { id: "cid-r", name: "app-r", state: "running", mounts });
    const manual = setAutoSyncInTarget({ containerName: "app-r", autoSyncMounts: true, mountDestinations: ["/pinned-offline"], excludedMountDestinations: ["/scratch"] }, container, false);
    expect(manual.mountDestinations).toEqual(["/data", "/pinned-offline"]);
    expect(manual.excludedMountDestinations).toEqual(["/scratch"]);
    const reEnabled = setAutoSyncInTarget(manual, container, true);
    expect(reEnabled.mountDestinations).toEqual(["/pinned-offline"]);
    expect(reEnabled.excludedMountDestinations).toEqual(["/scratch"]);

    const noDirect = create(DockerContainerSchema, { id: "cid-r", name: "app-r", state: "running", mounts: mounts.slice(1) });
    const onHooksChange = vi.fn();
    renderWithProviders(<>
      <DockerMountScopeSection dockerCfg={{ containers: [{ containerName: "app-r", autoSyncMounts: true }] }} availableContainers={[noDirect]} containersByName={{ "app-r": noDirect }} onChange={vi.fn()} />
      <DockerHookPresets containerNames={["app-r"]} hooks={[]} onChange={onHooksChange} />
    </>);
    expect(screen.getByTestId("docker-no-direct-mounts-hints")).toHaveTextContent("Mount /scratch");
    expect(screen.getByTestId("docker-no-direct-mounts-hints")).not.toHaveTextContent("Mount /etc/localtime");
    await user.click(screen.getByTestId("docker-add-stop-start-hooks"));
    expect(onHooksChange.mock.calls[0][0].map((h: any) => h.actionDockerLifecycle?.mode)).toEqual(["MODE_STOP_AND_RESTART"]);
  });
});
