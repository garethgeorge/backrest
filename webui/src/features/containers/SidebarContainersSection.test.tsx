import React from "react";
import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { AccordionRoot } from "../../components/ui/accordion";
import { renderWithProviders } from "../../test/render";
import { makeCapabilities, makeConfig, makePlan, makeRepo } from "../../test/proto";
import { backrestService, backrestUIService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import {
  DockerMount_AccessMode,
  DockerContainerSchema,
  ListDockerContainersResponseSchema,
} from "../../../gen/ts/v1/uiservice_pb";
import {
  ConfigSchema,
  DockerPlanConfigSchema,
} from "../../../gen/ts/v1/config_pb";
import * as m from "../../paraglide/messages";
import { SidebarContainersSection } from "./SidebarContainersSection";
import { resetDockerContainersStore } from "./useDockerContainers";

describe("SidebarContainersSection", () => {
  beforeEach(() => {
    resetDockerContainersStore();
  });

  afterEach(() => {
    resetDockerContainersStore();
  });

  it("renders nothing when Docker is unavailable and no container plans exist", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, { available: false }),
    );

    const config = makeConfig({
      repos: [makeRepo({ id: "r1", guid: "g1" })],
    });

    renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[]}
          reposById={{ r1: config.repos[0] }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config },
    );

    await waitFor(() => {
      expect(backrestUIService.listDockerContainers).toHaveBeenCalled();
    });
    expect(screen.queryByText(m.app_menu_containers())).not.toBeInTheDocument();
  });

  it("with 0 existing plans, shows Add Container Plan and opens create modal when clicking an unprotected container", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "c-pg",
            name: "postgres",
            image: "postgres:16",
            state: "running",
            composeProject: "immich",
            composeService: "database",
            isDatabase: true,
          }),
          create(DockerContainerSchema, {
            id: "c-redis",
            name: "redis",
            image: "redis:7",
            state: "running",
            composeProject: "immich",
            isDatabase: true,
          }),
        ],
      }),
    );

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const config = makeConfig({ repos: [repo], plans: [] });

    const { user } = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config },
    );

    const addBtn = await screen.findByTestId("sidebar-add-container-plan");
    expect(addBtn).toHaveTextContent(m.containers_add_plan());

    const toggle = await screen.findByTestId("sidebar-unprotected-toggle");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle).toHaveTextContent(
      m.containers_unprotected_count({ count: 2 }),
    );
    expect(
      screen.queryByTestId("sidebar-unprotected-container-redis"),
    ).not.toBeInTheDocument();

    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const redisRow = await screen.findByTestId(
      "sidebar-unprotected-container-redis",
    );

    // Direct open when 0 container plans exist.
    await user.click(redisRow);
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(m.containers_modal_title_create()),
    ).toBeInTheDocument();
    expect(within(dialog).getByTestId("add-plan-name")).toHaveValue(
      "docker-redis",
    );
    expect(
      within(dialog).getByTestId("docker-selected-container-redis"),
    ).toBeInTheDocument();
  });

  it("shows multi-container plans by default and offers Add-to-plan menu on unprotected click", async () => {
    const caddyDirectMount = {
      type: "bind",
      source: "/srv/caddy",
      destination: "/config",
      rw: true,
      accessMode: DockerMount_AccessMode.ACCESS_DIRECT,
      resolvedPath: "/srv/caddy",
      recommended: true,
    };

    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "c-pg",
            name: "postgres",
            image: "postgres:16",
            state: "running",
            composeProject: "immich",
            composeService: "database",
            isDatabase: true,
            planIds: ["docker-hourly"],
          }),
          create(DockerContainerSchema, {
            id: "c-redis",
            name: "redis",
            image: "redis:7",
            state: "running",
            composeProject: "immich",
            isDatabase: true,
            planIds: ["docker-hourly"],
          }),
          create(DockerContainerSchema, {
            id: "c-caddy",
            name: "caddy",
            image: "caddy:2",
            state: "exited",
            mounts: [caddyDirectMount],
          }),
        ],
      }),
    );

    let savedConfig = makeConfig({});
    vi.mocked(backrestService.setConfig).mockImplementation(async (cfg) => {
      savedConfig = create(ConfigSchema, cfg);
      return savedConfig;
    });
    const successSpy = vi.spyOn(alerts, "success");

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const hourlyPlan = makePlan({
      id: "docker-hourly",
      repo: "r1",
      paths: ["/srv/postgres"],
      docker: create(DockerPlanConfigSchema, {
        containers: [
          {
            containerName: "postgres",
            composeProject: "immich",
            composeService: "database",
            autoSyncMounts: true,
          },
          {
            containerName: "redis",
            composeProject: "immich",
            autoSyncMounts: true,
          },
        ],
      }),
    });
    const config = makeConfig({
      repos: [repo],
      plans: [hourlyPlan],
    });

    const { user } = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[hourlyPlan]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config, statefulConfig: true },
    );

    // Configured plan appears with plan ID and container count subtitle.
    const planRow = await screen.findByTestId(
      "sidebar-item-container-docker-hourly",
    );
    expect(within(planRow).getByText("docker-hourly")).toBeInTheDocument();
    expect(
      within(planRow).getByText(m.containers_count_other({ count: 2 })),
    ).toBeInTheDocument();

    // Only caddy is unprotected -> count is 1.
    const toggle = await screen.findByTestId("sidebar-unprotected-toggle");
    expect(toggle).toHaveTextContent(
      m.containers_unprotected_count({ count: 1 }),
    );
    await user.click(toggle);

    const caddyRow = await screen.findByTestId(
      "sidebar-unprotected-container-caddy",
    );
    await user.click(caddyRow);

    // Menu shows existing plan option and "New container plan...".
    const addToHourlyItem = await screen.findByTestId(
      "sidebar-add-to-plan-caddy-docker-hourly",
    );
    expect(addToHourlyItem).toHaveTextContent(
      m.containers_add_to_plan({ plan: "docker-hourly" }),
    );
    expect(
      screen.getByTestId("sidebar-new-plan-for-caddy"),
    ).toHaveTextContent(m.containers_new_plan());

    // 1-click "Add to docker-hourly" updates config and notifies user.
    await user.click(addToHourlyItem);
    await waitFor(() => {
      expect(backrestService.setConfig).toHaveBeenCalledTimes(1);
    });
    const updatedHourly = savedConfig.plans.find(
      (p) => p.id === "docker-hourly",
    );
    expect(updatedHourly?.docker?.containers.map((c) => c.containerName)).toEqual([
      "postgres",
      "redis",
      "caddy",
    ]);
    const updatedCaddy = updatedHourly?.docker?.containers.find(
      (c) => c.containerName === "caddy",
    );
    expect(updatedCaddy?.cachedDirectPaths).toEqual(["/srv/caddy"]);
    expect(updatedHourly?.paths).toEqual(["/srv/postgres"]);
    expect(successSpy).toHaveBeenCalledWith(
      m.containers_added_to_plan_success({
        container: "caddy",
        plan: "docker-hourly",
      }),
    );

    // Re-open menu and choose "New container plan..." -> opens AddPlanModal seeded with caddy.
    await user.click(caddyRow);
    const newPlanItem = await screen.findByTestId("sidebar-new-plan-for-caddy");
    await user.click(newPlanItem);

    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByTestId("add-plan-name")).toHaveValue(
      "docker-caddy",
    );
    expect(
      within(dialog).getByTestId("docker-selected-container-caddy"),
    ).toBeInTheDocument();
  });

  it("displays daemon error message when Docker is unavailable with existing container plans", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: false,
        error: "permission denied",
      }),
    );

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const hourlyPlan = makePlan({
      id: "docker-hourly",
      repo: "r1",
      docker: create(DockerPlanConfigSchema, {
        containers: [{ containerName: "postgres", autoSyncMounts: true }],
      }),
    });

    renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[hourlyPlan]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config: makeConfig({ repos: [repo], plans: [hourlyPlan] }) },
    );

    expect(
      await screen.findByTestId("sidebar-docker-unavailable"),
    ).toHaveTextContent(
      m.containers_daemon_error({ error: "permission denied" }),
    );
  });

  it("forces a Docker container refresh when clicking the manual refresh button (available and unavailable)", async () => {
    const listMock = vi.mocked(backrestUIService.listDockerContainers);
    listMock.mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [],
      }),
    );

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const hourlyPlan = makePlan({
      id: "docker-hourly",
      repo: "r1",
      docker: create(DockerPlanConfigSchema, {
        containers: [{ containerName: "postgres", autoSyncMounts: true }],
      }),
    });
    const config = makeConfig({ repos: [repo], plans: [hourlyPlan] });

    const firstRender = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[hourlyPlan]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config },
    );

    await screen.findByTestId("sidebar-add-container-plan");
    await waitFor(() => {
      expect(
        screen.getByTestId("sidebar-containers-refresh"),
      ).not.toBeDisabled();
    });
    const refreshBtn = screen.getByTestId("sidebar-containers-refresh");
    listMock.mockClear();

    await firstRender.user.click(refreshBtn);
    await waitFor(() => {
      expect(listMock).toHaveBeenCalledWith(
        expect.objectContaining({ forceRefresh: true }),
      );
    });

    firstRender.unmount();
    resetDockerContainersStore();
    listMock.mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: false,
        error: "socket unreachable",
      }),
    );

    const secondRender = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[hourlyPlan]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      { config },
    );

    await screen.findByTestId("sidebar-docker-unavailable");
    await waitFor(() => {
      expect(
        screen.getByTestId("sidebar-containers-refresh"),
      ).not.toBeDisabled();
    });
    const unavailableRefreshBtn = screen.getByTestId(
      "sidebar-containers-refresh",
    );
    listMock.mockClear();

    await secondRender.user.click(unavailableRefreshBtn);
    await waitFor(() => {
      expect(listMock).toHaveBeenCalledWith(
        expect.objectContaining({ forceRefresh: true }),
      );
    });
  });

  it("hides add container plan button and disables unprotected containers when configReadOnly is true", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "c-pg",
            name: "postgres",
            image: "postgres:16",
            state: "running",
            planIds: ["docker-hourly"],
          }),
          create(DockerContainerSchema, {
            id: "c-caddy",
            name: "caddy",
            image: "caddy:2",
            state: "running",
          }),
        ],
      }),
    );

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const hourlyPlan = makePlan({
      id: "docker-hourly",
      repo: "r1",
      docker: create(DockerPlanConfigSchema, {
        containers: [{ containerName: "postgres", autoSyncMounts: true }],
      }),
    });
    const config = makeConfig({ repos: [repo], plans: [hourlyPlan] });

    const { user } = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[hourlyPlan]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      {
        config,
        capabilities: makeCapabilities({ configReadOnly: true }),
      },
    );

    const planRow = await screen.findByTestId(
      "sidebar-item-container-docker-hourly",
    );
    expect(
      within(planRow).getByRole("button", { name: m.app_menu_view_plan() }),
    ).toBeInTheDocument();
    expect(
      screen.queryByTestId("sidebar-add-container-plan"),
    ).not.toBeInTheDocument();

    await user.click(screen.getByTestId("sidebar-unprotected-toggle"));
    const caddyBtn = await screen.findByTestId(
      "sidebar-unprotected-container-caddy",
    );
    expect(caddyBtn).toBeDisabled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    const toggle = screen.getByTestId("sidebar-unprotected-toggle");
    const refreshBtn = screen.getByTestId("sidebar-containers-refresh");
    expect(toggle.parentElement).toBe(refreshBtn.parentElement);
    vi.mocked(backrestUIService.listDockerContainers).mockClear();
    await user.click(refreshBtn);
    await waitFor(() => {
      expect(backrestUIService.listDockerContainers).toHaveBeenCalledWith(
        expect.objectContaining({ forceRefresh: true }),
      );
    });
  });

  it("places refresh inline with unprotected toggle when containerPlans is empty in read-only mode and hides when 0 containers", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [
          create(DockerContainerSchema, {
            id: "c-web",
            name: "demo-web",
            image: "nginx:alpine",
            state: "running",
          }),
        ],
      }),
    );

    const repo = makeRepo({ id: "r1", guid: "g1" });
    const config = makeConfig({ repos: [repo], plans: [] });

    const { user, unmount } = renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      {
        config,
        capabilities: makeCapabilities({ configReadOnly: true }),
      },
    );

    const toggle = await screen.findByTestId("sidebar-unprotected-toggle");
    const refreshBtn = screen.getByTestId("sidebar-containers-refresh");
    expect(
      screen.queryByTestId("sidebar-add-container-plan"),
    ).not.toBeInTheDocument();
    expect(toggle.parentElement).toBe(refreshBtn.parentElement);

    vi.mocked(backrestUIService.listDockerContainers).mockClear();
    await user.click(refreshBtn);
    await waitFor(() => {
      expect(backrestUIService.listDockerContainers).toHaveBeenCalledWith(
        expect.objectContaining({ forceRefresh: true }),
      );
    });

    unmount();
    resetDockerContainersStore();
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [],
      }),
    );

    renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[]}
          reposById={{ r1: repo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      {
        config,
        capabilities: makeCapabilities({ configReadOnly: true }),
      },
    );

    await waitFor(() => {
      expect(backrestUIService.listDockerContainers).toHaveBeenCalled();
    });
    expect(screen.queryByText(m.app_menu_containers())).not.toBeInTheDocument();
  });

  it("renders a pending status icon for container plans targeting a pending repo", async () => {
    vi.mocked(backrestUIService.listDockerContainers).mockResolvedValue(
      create(ListDockerContainersResponseSchema, {
        available: true,
        serverVersion: "29.0.0",
        containers: [],
      }),
    );

    const pendingRepo = makeRepo({ id: "pending-repo", guid: "" });
    const containerPlan = makePlan({
      id: "docker-pending",
      repo: "pending-repo",
      docker: create(DockerPlanConfigSchema, {
        containers: [{ containerName: "postgres", autoSyncMounts: true }],
      }),
    });

    renderWithProviders(
      <AccordionRoot multiple defaultValue={["containers"]}>
        <SidebarContainersSection
          containerPlans={[containerPlan]}
          reposById={{ "pending-repo": pendingRepo }}
          isActive={() => false}
          onNav={vi.fn()}
        />
      </AccordionRoot>,
      {
        config: makeConfig({ repos: [pendingRepo], plans: [containerPlan] }),
      },
    );

    const planRow = await screen.findByTestId(
      "sidebar-item-container-docker-pending",
    );
    expect(
      within(planRow).getByTestId("resource-status-pending"),
    ).toBeInTheDocument();
  });
});
