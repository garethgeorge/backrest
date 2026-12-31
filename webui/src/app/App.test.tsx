import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import { useLocation } from "react-router";
import * as m from "../paraglide/messages";
import { App, Sidebar, SidebarContent } from "./App";
import { MainContentAreaTemplate } from "../components/layout/MainContentArea";
import { renderWithProviders } from "../test/render";
import { makeCapabilities, makeConfig, makePlan, makeRepo } from "../test/proto";
import { backrestService } from "../api/client";
import * as peerStates from "../state/peerStates";
import { PeerStateSchema } from "../../gen/ts/v1sync/syncservice_pb";
import { Multihost_PeerSchema } from "../../gen/ts/v1/config_pb";

const LONG_PLAN_ID =
  "my_very_long_plan_identifier_with_underscores-and-hyphens-0123456789abcdef";
const LONG_REPO_ID =
  "my_very_long_repo_identifier_with_underscores-and-hyphens-0123456789abcdef";

const makeLongConfig = () =>
  makeConfig({
    repos: [
      makeRepo({
        id: LONG_REPO_ID,
        guid: "long-repo-guid",
        uri: "/tmp/very/long/repo/path",
      }),
    ],
    plans: [makePlan({ id: LONG_PLAN_ID, repo: LONG_REPO_ID })],
  });

const expectTruncatedSidebarRow = (
  row: HTMLElement,
  fullText: string,
  editLabel: string,
  options?: { hidden?: boolean },
) => {
  const textEl = within(row).getByText(fullText);
  const textStyle = getComputedStyle(textEl);
  expect(textStyle.overflow).toBe("hidden");
  expect(textStyle.textOverflow).toBe("ellipsis");
  expect(textStyle.whiteSpace).toBe("nowrap");

  const flexTextWrapper = textEl.parentElement as HTMLElement;
  expect(flexTextWrapper).toBeTruthy();
  const wrapperStyle = getComputedStyle(flexTextWrapper);
  expect(wrapperStyle.minWidth).toMatch(/^0(px)?$/);
  expect(wrapperStyle.overflow).toBe("hidden");

  const navButton = within(row).getByRole("button", {
    name: new RegExp(fullText),
    hidden: options?.hidden,
  });
  const editButton = within(row).getByRole("button", {
    name: editLabel,
    hidden: options?.hidden,
  });
  expect(navButton).toBeInTheDocument();
  expect(editButton).toBeInTheDocument();
  expect(navButton.contains(editButton)).toBe(false);
  const editWrapper = editButton.parentElement as HTMLElement;
  expect(getComputedStyle(editWrapper).flexShrink).toBe("0");

  return { textEl, editButton, navButton };
};

const LocationProbe = () => {
  const loc = useLocation();
  return <div data-testid="location-probe">{loc.pathname}</div>;
};

describe("Sidebar navigation items", () => {
  it("truncates long plan IDs while keeping edit button non-shrinking and opening AddPlanModal", async () => {
    const config = makeLongConfig();
    const { user } = renderWithProviders(
      <>
        <SidebarContent />
        <LocationProbe />
      </>,
      { config, route: "/" },
    );

    const planRow = await screen.findByTestId(
      `sidebar-item-plan-${LONG_PLAN_ID}`,
    );
    const { editButton: planEditButton } = expectTruncatedSidebarRow(
      planRow,
      LONG_PLAN_ID,
      m.app_menu_edit_plan(),
    );

    const repoRow = screen.getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`);
    expectTruncatedSidebarRow(repoRow, LONG_REPO_ID, m.app_menu_edit_repo());

    await user.click(planEditButton);
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(m.add_plan_modal_title_update()),
    ).toBeInTheDocument();
    const planNameInput = within(dialog).getByTestId("add-plan-name");
    expect(planNameInput).toHaveValue(LONG_PLAN_ID);
    expect(planNameInput).toBeDisabled();
    // Clicking the edit pencil must not trigger row navigation.
    expect(screen.getByTestId("location-probe")).toHaveTextContent("/");

    await user.click(within(dialog).getByRole("button", { name: m.button_cancel() }));
    await user.click(within(planRow).getByText(LONG_PLAN_ID));
    expect(screen.getByTestId("location-probe")).toHaveTextContent(
      `/plan/${LONG_PLAN_ID}`,
    );
  });

  it("opens AddRepoModal in edit mode from the long-named repo edit button", async () => {
    const config = makeLongConfig();
    const { user } = renderWithProviders(<SidebarContent />, { config });

    const repoRow = await screen.findByTestId(
      `sidebar-item-repo-${LONG_REPO_ID}`,
    );
    const repoEditButton = within(repoRow).getByRole("button", {
      name: m.app_menu_edit_repo(),
    });

    await user.click(repoEditButton);
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(m.add_repo_modal_title_edit()),
    ).toBeInTheDocument();
    const repoNameInput = within(dialog).getByTestId("add-repo-name");
    expect(repoNameInput).toHaveValue(LONG_REPO_ID);
    expect(repoNameInput).toBeDisabled();
  });

  it("constrains desktop Sidebar rail to 280px without locking SidebarContent width", async () => {
    const config = makeLongConfig();
    renderWithProviders(<Sidebar />, { config });

    const sidebar = await screen.findByTestId("sidebar");
    const sidebarStyle = getComputedStyle(sidebar);
    expect(sidebarStyle.minWidth).toBe("280px");
    expect(sidebarStyle.maxWidth).toBe("280px");
    expect(sidebarStyle.overflow).toBe("hidden");

    const contentRoot = within(sidebar).getByTestId("sidebar-content");
    const contentStyle = getComputedStyle(contentRoot);
    expect(contentStyle.width).toMatch(/^(100%|var\(--chakra-sizes-full\))$/);
    expect(contentStyle.minWidth).toMatch(/^0(px)?$/);
    expect(contentStyle.maxWidth).not.toBe("400px");
    expect(contentStyle.maxWidth).not.toBe("280px");
    expect(contentStyle.overflowX).toBe("hidden");

    const planRow = within(sidebar).getByTestId(
      `sidebar-item-plan-${LONG_PLAN_ID}`,
    );
    expectTruncatedSidebarRow(planRow, LONG_PLAN_ID, m.app_menu_edit_plan(), {
      hidden: true,
    });
  });

  it("renders truncated long plan/repo items and working edit button inside the mobile drawer", async () => {
    const config = makeLongConfig();
    vi.mocked(backrestService.getConfig).mockResolvedValue(config);

    const { user } = renderWithProviders(<App />, { statefulConfig: true });

    const menuButton = await screen.findByRole("button", {
      name: m.app_menu(),
      hidden: true,
    });
    await user.click(menuButton);

    const drawer = await screen.findByRole("dialog");
    const drawerContent = within(drawer).getByTestId("sidebar-content");
    expect(getComputedStyle(drawerContent).minWidth).toMatch(/^0(px)?$/);
    expect(getComputedStyle(drawerContent).maxWidth).not.toBe("400px");

    const planRow = await within(drawer).findByTestId(
      `sidebar-item-plan-${LONG_PLAN_ID}`,
    );
    const { editButton } = expectTruncatedSidebarRow(
      planRow,
      LONG_PLAN_ID,
      m.app_menu_edit_plan(),
    );

    const repoRow = within(drawer).getByTestId(
      `sidebar-item-repo-${LONG_REPO_ID}`,
    );
    expectTruncatedSidebarRow(repoRow, LONG_REPO_ID, m.app_menu_edit_repo());

    await user.click(editButton);
    await waitFor(() => {
      const dialogs = screen.getAllByRole("dialog");
      expect(
        dialogs.some((d) =>
          within(d).queryByText(m.add_plan_modal_title_update()),
        ),
      ).toBe(true);
    });
  });

  it("truncates long peer plan and repo IDs while keeping peer edit buttons non-shrinking", async () => {
    const longPeerPlanId =
      "remote_peer_very_long_plan_name_with_no_spaces_0123456789abcdef012345";
    const longPeerRepoId =
      "remote_peer_very_long_repo_name_with_no_spaces_0123456789abcdef012345";
    const longPeerInstanceId =
      "remote_peer_very_long_instance_name_with_no_spaces_0123456789abcdef";

    const config = makeConfig({
      multihost: {
        authorizedClients: [
          create(Multihost_PeerSchema, {
            instanceId: longPeerInstanceId,
            keyid: "peer-key-1",
          }),
        ],
      },
    });

    vi.spyOn(peerStates, "useSyncStates").mockReturnValue([
      create(PeerStateSchema, {
        peerInstanceId: longPeerInstanceId,
        peerKeyid: "peer-key-1",
        knownRepos: [{ id: longPeerRepoId, guid: "peer-repo-guid" }],
        knownPlans: [{ id: longPeerPlanId }],
        remoteConfig: {
          repos: [makeRepo({ id: longPeerRepoId, guid: "peer-repo-guid" })],
          plans: [makePlan({ id: longPeerPlanId, repo: longPeerRepoId })],
        },
      }),
    ]);

    const { user } = renderWithProviders(<SidebarContent />, { config });

    const peerButton = await screen.findByRole("button", {
      name: longPeerInstanceId,
    });
    expect(peerButton).toHaveAttribute("aria-expanded", "false");
    const peerHeader = within(peerButton).getByText(longPeerInstanceId);
    expect(getComputedStyle(peerHeader).textOverflow).toBe("ellipsis");
    expect(getComputedStyle(peerHeader).minWidth).toMatch(/^0(px)?$/);
    await user.click(peerButton);
    expect(peerButton).toHaveAttribute("aria-expanded", "true");

    const peerPlanRow = await screen.findByTestId(
      `sidebar-item-peer-${longPeerInstanceId}-plan-${longPeerPlanId}`,
    );
    expectTruncatedSidebarRow(
      peerPlanRow,
      longPeerPlanId,
      m.app_menu_edit_plan(),
    );

    const peerRepoRow = screen.getByTestId(
      `sidebar-item-peer-${longPeerInstanceId}-repo-${longPeerRepoId}`,
    );
    expectTruncatedSidebarRow(
      peerRepoRow,
      longPeerRepoId,
      m.app_menu_edit_repo(),
    );
  });

  it("uses semantic button controls for Dashboard and logo navigation", async () => {
    const config = makeLongConfig();
    vi.mocked(backrestService.getConfig).mockResolvedValue(config);

    const { user } = renderWithProviders(
      <>
        <App />
        <SidebarContent />
        <LocationProbe />
      </>,
      {
        config,
        statefulConfig: true,
        route: `/plan/${LONG_PLAN_ID}`,
      },
    );

    const logoBtn = await screen.findByRole("button", { name: "Backrest" });
    expect(logoBtn).toBeInTheDocument();

    const dashboardBtns = screen.getAllByRole("button", {
      name: m.app_menu_dashboard(),
    });
    const dashboardBtn = dashboardBtns[0];
    expect(dashboardBtn).toBeInTheDocument();
    await user.click(dashboardBtn);
    expect(screen.getByTestId("location-probe")).toHaveTextContent("/");
    expect(dashboardBtn).toHaveAttribute("aria-current", "page");
  });

  it("filters Remote Instances to authorizedClients and excludes knownHosts or deleted peers", async () => {
    const config = makeConfig({
      multihost: {
        authorizedClients: [
          create(Multihost_PeerSchema, {
            instanceId: "authorized-peer",
            keyid: "key-authorized",
          }),
        ],
        knownHosts: [
          create(Multihost_PeerSchema, {
            instanceId: "known-host-peer",
            keyid: "key-known-host",
            instanceUrl: "https://known.example:9898",
          }),
        ],
      },
    });

    vi.spyOn(peerStates, "useSyncStates").mockReturnValue([
      create(PeerStateSchema, {
        peerInstanceId: "authorized-peer",
        peerKeyid: "key-authorized",
      }),
      create(PeerStateSchema, {
        peerInstanceId: "known-host-peer",
        peerKeyid: "key-known-host",
      }),
      create(PeerStateSchema, {
        peerInstanceId: "deleted-peer",
        peerKeyid: "key-deleted",
      }),
    ]);

    renderWithProviders(<SidebarContent />, { config });

    expect(
      await screen.findByRole("button", { name: "authorized-peer" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "known-host-peer" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "deleted-peer" }),
    ).not.toBeInTheDocument();
  });

  it("hides add buttons, shows view controls, and renders external-config banner when configReadOnly is true", async () => {
    const config = makeLongConfig();
    renderWithProviders(
      <>
        <SidebarContent />
        <MainContentAreaTemplate breadcrumbs={[{ title: "Summary" }]}>
          <div>main body</div>
        </MainContentAreaTemplate>
      </>,
      {
        config,
        capabilities: makeCapabilities({ configReadOnly: true }),
      },
    );

    const banner = await screen.findByTestId("external-config-banner");
    expect(banner).toBeInTheDocument();
    // The main area fills the width beside the sidebar. A 1360px cap left
    // empty space on wide screens (issue #1534).
    const content = banner.parentElement as HTMLElement;
    expect(getComputedStyle(content).maxWidth).not.toBe("1360px");
    expect(getComputedStyle(content).paddingLeft).not.toBe("0px");
    expect(screen.queryByTestId("sidebar-add-plan")).not.toBeInTheDocument();
    expect(screen.queryByTestId("sidebar-add-repo")).not.toBeInTheDocument();

    const planRow = screen.getByTestId(`sidebar-item-plan-${LONG_PLAN_ID}`);
    expect(
      within(planRow).getByRole("button", { name: m.app_menu_view_plan() }),
    ).toBeInTheDocument();
    const repoRow = screen.getByTestId(`sidebar-item-repo-${LONG_REPO_ID}`);
    expect(
      within(repoRow).getByRole("button", { name: m.app_menu_view_repo() }),
    ).toBeInTheDocument();
  });

  it("renders pending status icons for pending repos and plans targeting them, and safely handles multiple pending peer repos", async () => {
    const config = makeConfig({
      repos: [
        makeRepo({ id: "pending-local", guid: "" }),
        makeRepo({ id: "active-local", guid: "active-guid" }),
      ],
      plans: [
        makePlan({ id: "plan-on-pending", repo: "pending-local" }),
        makePlan({ id: "plan-on-active", repo: "active-local" }),
      ],
      multihost: {
        authorizedClients: [
          create(Multihost_PeerSchema, {
            instanceId: "peer-host",
            keyid: "peer-key-pending",
          }),
        ],
      },
    });

    vi.spyOn(peerStates, "useSyncStates").mockReturnValue([
      create(PeerStateSchema, {
        peerInstanceId: "peer-host",
        peerKeyid: "peer-key-pending",
        knownRepos: [
          { id: "peer-pending-1", guid: "" },
          { id: "peer-pending-2", guid: "" },
        ],
        remoteConfig: {
          repos: [
            makeRepo({ id: "peer-pending-1", guid: "", uri: "/tmp/p1" }),
            makeRepo({ id: "peer-pending-2", guid: "", uri: "/tmp/p2" }),
          ],
        },
      }),
    ]);

    const { user } = renderWithProviders(<SidebarContent />, { config });

    const pendingRepoRow = await screen.findByTestId(
      "sidebar-item-repo-pending-local",
    );
    expect(
      within(pendingRepoRow).getByTestId("resource-status-pending"),
    ).toBeInTheDocument();

    const activeRepoRow = screen.getByTestId("sidebar-item-repo-active-local");
    expect(
      within(activeRepoRow).queryByTestId("resource-status-pending"),
    ).not.toBeInTheDocument();

    const pendingPlanRow = screen.getByTestId(
      "sidebar-item-plan-plan-on-pending",
    );
    expect(
      within(pendingPlanRow).getByTestId("resource-status-pending"),
    ).toBeInTheDocument();

    const activePlanRow = screen.getByTestId(
      "sidebar-item-plan-plan-on-active",
    );
    expect(
      within(activePlanRow).queryByTestId("resource-status-pending"),
    ).not.toBeInTheDocument();

    // Expand peer with two empty-GUID repos: both render cleanly with unique keys
    // and edit button opens the matching repo (not the first "" match).
    await user.click(screen.getByRole("button", { name: "peer-host" }));
    const peerRepo2Row = await screen.findByTestId(
      "sidebar-item-peer-peer-host-repo-peer-pending-2",
    );
    expect(
      within(peerRepo2Row).getByTestId("resource-status-pending"),
    ).toBeInTheDocument();

    await user.click(
      within(peerRepo2Row).getByRole("button", {
        name: m.app_menu_edit_repo(),
      }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByTestId("add-repo-name")).toHaveValue(
      "peer-pending-2",
    );
  });
});
