import { create } from "@bufbuild/protobuf";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  OperationListSchema,
  OperationSchema,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import { DoRepoTaskRequest_Task } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { ResourceActionHeader } from "../../components/common/ResourceActionHeader";
import * as m from "../../paraglide/messages";
import { makeCapabilities, makeConfig, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { RepoView } from "./RepoView";

describe("RepoView", () => {
  it("renders pending banner, hides normal repo actions and Stats tab, and queries isolated empty-GUID operations for a pending repo", async () => {
    const pendingRepoA = makeRepo({
      id: "pending-a",
      guid: "",
      uri: "sftp:nas-a:/repo",
    });
    const pendingRepoB = makeRepo({
      id: "pending-b",
      guid: "",
      uri: "sftp:nas-b:/repo",
    });

    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, {
        operations: [
          create(OperationSchema, {
            id: 11n,
            flowId: 11n,
            instanceId: "test-instance",
            repoId: "pending-a",
            repoGuid: "",
            planId: "_system_",
            unixTimeStartMs: BigInt(Date.now()),
            status: OperationStatus.STATUS_PENDING,
            displayMessage:
              "dial tcp: connection refused\n\nwaiting for retry (attempt 1), next retry in 15s",
            op: {
              case: "operationInitialize",
              value: {},
            },
          }),
        ],
      }),
    );

    const { user } = renderWithProviders(<RepoView repo={pendingRepoA} />, {
      config: makeConfig({ repos: [pendingRepoA, pendingRepoB] }),
    });

    const banner = await screen.findByTestId("repo-pending-banner");
    expect(banner).toHaveTextContent(m.repo_pending_banner_title());
    expect(banner).toHaveTextContent(m.repo_pending_banner_body_mutable());
    expect(
      screen.getByText(m.repo_badge_pending_initialization()),
    ).toBeInTheDocument();

    // Edit Repo remains available; normal tasks and Stats tab are hidden.
    expect(
      screen.getByRole("button", { name: m.app_menu_edit_repo() }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.repo_button_index() }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.plan_view_more_actions() }),
    ).not.toBeInTheDocument();
    expect(screen.queryByTestId("view-tab-stats")).not.toBeInTheDocument();

    // Tree view queries isolated selector { instanceId, repoGuid: "", repoId: "pending-a" }.
    await waitFor(() =>
      expect(backrestService.getOperations).toHaveBeenCalledWith(
        expect.objectContaining({
          selector: expect.objectContaining({
            instanceId: "test-instance",
            repoGuid: "",
            repoId: "pending-a",
          }),
        }),
      ),
    );

    // Switch to List View and confirm the live retrying OperationInitialize renders.
    await user.click(screen.getByTestId("view-tab-list"));
    const opRow = await screen.findByTestId("operation-row");
    expect(opRow).toHaveAttribute("data-op-type", m.op_type_initialize());
    expect(opRow).toHaveTextContent("dial tcp: connection refused");
    expect(opRow).toHaveTextContent("waiting for retry (attempt 1)");
  });

  it("shows read-only external-config pending copy and View Repo button when configReadOnly is true", async () => {
    const pendingRepo = makeRepo({
      id: "ext-pending",
      guid: "",
      uri: "/mnt/unmounted",
    });

    renderWithProviders(<RepoView repo={pendingRepo} />, {
      config: makeConfig({ repos: [pendingRepo] }),
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    const banner = await screen.findByTestId("repo-pending-banner");
    expect(banner).toHaveTextContent(m.repo_pending_banner_body_readonly());
    expect(
      screen.getByRole("button", { name: m.app_menu_view_repo() }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.repo_button_index() }),
    ).not.toBeInTheDocument();
  });

  it("renders normal repo actions, Stats tab, and GUID-only selector for an active initialized repo", async () => {
    const activeRepo = makeRepo({
      id: "active-repo",
      guid: "a".repeat(64),
      uri: "/tmp/active",
    });

    renderWithProviders(<RepoView repo={activeRepo} />, {
      config: makeConfig({ repos: [activeRepo] }),
    });

    expect(
      await screen.findByRole("button", { name: m.repo_button_index() }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: m.plan_view_more_actions() }),
    ).toBeInTheDocument();
    expect(screen.getByTestId("view-tab-stats")).toBeInTheDocument();
    expect(screen.queryByTestId("repo-pending-banner")).not.toBeInTheDocument();

    await waitFor(() =>
      expect(backrestService.getOperations).toHaveBeenCalledWith(
        expect.objectContaining({
          selector: expect.objectContaining({
            repoGuid: "a".repeat(64),
          }),
        }),
      ),
    );
    const firstCall = vi.mocked(backrestService.getOperations).mock.calls[0][0];
    expect(firstCall.selector?.repoId).toBeUndefined();
  });

  it("gates Forget Now on enabled schedule + retention and requires confirmation", async () => {
    vi.mocked(backrestService.doRepoTask).mockResolvedValue({} as any);
    const openMenu = async (u: typeof first.user) => u.click(await screen.findByRole("button", { name: m.plan_view_more_actions() }));
    const disabled = makeRepo({ id: "off", guid: "b".repeat(64), forgetPolicy: { schedule: { schedule: { case: "disabled", value: true } }, retention: { policy: { case: "policyKeepLastN", value: 3 } } } });
    const first = renderWithProviders(<RepoView repo={disabled} />, { config: makeConfig({ repos: [disabled] }) });
    await openMenu(first.user);
    expect(screen.queryByRole("menuitem", { name: m.repo_button_forget() })).not.toBeInTheDocument();
    first.unmount();

    const noRet = makeRepo({ id: "nr", guid: "c".repeat(64), forgetPolicy: { schedule: { schedule: { case: "cron", value: "0 2 * * *" } } } });
    const second = renderWithProviders(<RepoView repo={noRet} />, { config: makeConfig({ repos: [noRet] }) });
    await openMenu(second.user);
    expect(screen.queryByRole("menuitem", { name: m.repo_button_forget() })).not.toBeInTheDocument();
    second.unmount();

    const active = makeRepo({ id: "forget-repo", guid: "d".repeat(64), forgetPolicy: { schedule: { schedule: { case: "cron", value: "0 2 * * *" } }, retention: { policy: { case: "policyKeepLastN", value: 7 } } } });
    const third = renderWithProviders(<RepoView repo={active} />, { config: makeConfig({ repos: [active] }) });
    await openMenu(third.user);
    await third.user.click(await screen.findByRole("menuitem", { name: m.repo_button_forget() }));
    expect(backrestService.doRepoTask).not.toHaveBeenCalled();
    const dlg = await screen.findByRole("dialog");
    expect(dlg).toHaveTextContent(m.repo_forget_confirm_title());
    expect(dlg).toHaveTextContent(m.dashboard_retention_keep_last_n({ count: 7 }));
    await third.user.click(within(dlg).getByRole("button", { name: m.button_cancel() }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(backrestService.doRepoTask).not.toHaveBeenCalled();
    await openMenu(third.user);
    await third.user.click(await screen.findByRole("menuitem", { name: m.repo_button_forget() }));
    await third.user.click(within(await screen.findByRole("dialog")).getByTestId("repo-forget-confirm"));
    await waitFor(() => expect(backrestService.doRepoTask).toHaveBeenCalledWith(expect.objectContaining({ repoId: "forget-repo", task: DoRepoTaskRequest_Task.FORGET })));
  });
});

describe("ResourceActionHeader optional actions", () => {
  it("omits primary button and dropdown trigger cleanly when primaryLabel and menuItems are not provided", () => {
    renderWithProviders(
      <ResourceActionHeader
        title="pending-only"
        secondaryAction={<button type="button">Edit</button>}
      />,
    );

    expect(
      screen.getByRole("heading", { name: "pending-only" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.plan_view_more_actions() }),
    ).not.toBeInTheDocument();
  });

  it("renders standalone primary button without an empty menu trigger when menuItems is omitted", () => {
    renderWithProviders(
      <ResourceActionHeader
        title="primary-only"
        primaryLabel="Run Now"
        onPrimaryClick={async () => {}}
      />,
    );

    expect(screen.getByRole("button", { name: "Run Now" })).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.plan_view_more_actions() }),
    ).not.toBeInTheDocument();
  });
});
