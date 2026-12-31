import { create } from "@bufbuild/protobuf";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect } from "react";
import { useLocation } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { Repo_Engine, type Repo } from "../../../gen/ts/v1/config_pb";
import { CheckRepoExistsResponseSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import * as m from "../../paraglide/messages";
import {
  Code,
  connectError,
  makeCapabilities,
  makeConfig,
  makeRepo,
} from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { AddRepoModal } from "./AddRepoModal";
import {
  fillCreateForm,
  getPasswordInput,
  getUriInput,
  mockDefaultRepoModalRpc,
} from "./addRepoModalTestUtils";

const LocationProbe = () => {
  const loc = useLocation();
  return <div data-testid="location-probe">{loc.pathname}</div>;
};

const RepoModalHarness = ({
  template,
  onSaveOverride,
}: {
  template: Repo | null;
  onSaveOverride?: (repo: Repo) => Promise<void>;
}) => {
  const showModal = useShowModal();
  useEffect(() => {
    showModal(
      <AddRepoModal template={template} onSaveOverride={onSaveOverride} />,
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return <LocationProbe />;
};

describe("AddRepoModal pending repo creation and editing", () => {
  beforeEach(mockDefaultRepoModalRpc);

  it("switches Submit button to 'Save Anyway (Pending)' on init failure without top banner, reverts on field edit, and saves pending skipping listSnapshots + navigating to /repo/:id", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    const successSpy = vi.spyOn(alerts, "success");
    const pendingRepo = makeRepo({
      id: "offline-nas",
      guid: "",
      uri: "sftp:nas:/backups",
      password: "secret",
    });
    const savedConfig = makeConfig({ repos: [pendingRepo] });

    const initErrMsg =
      'failed to initialize repo "offline-nas": dial tcp: connection refused';
    vi.mocked(backrestService.addRepo)
      .mockRejectedValueOnce(connectError(Code.Unknown, initErrMsg))
      .mockRejectedValueOnce(connectError(Code.Unknown, initErrMsg))
      .mockResolvedValueOnce(savedConfig);

    const { user, setConfig } = renderWithProviders(
      <RepoModalHarness template={null} />,
      { config: makeConfig(), route: "/" },
    );

    await fillCreateForm(user, {
      id: "offline-nas",
      uri: "sftp:nas:/backups",
      password: "secret",
    });

    const submitBtn = screen.getByTestId("add-repo-submit");
    expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    expect(submitBtn).not.toHaveAttribute("title");

    await user.click(submitBtn);

    // Toast fires, NO top error banner renders, and the footer Submit button
    // switches to the pending-save override with the error in its title tooltip.
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    });
    expect(submitBtn).toHaveAttribute("title", initErrMsg);
    expect(screen.queryByTestId("add-repo-init-error")).not.toBeInTheDocument();
    expect(errorSpy).toHaveBeenCalled();

    // Editing any form field reverts Submit back to normal mode.
    await user.type(getPasswordInput(), "2");
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    });
    expect(submitBtn).not.toHaveAttribute("title");

    // Resubmit -> fails again -> clicking Submit a second time saves as pending.
    await user.click(submitBtn);
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    });
    await user.click(submitBtn);

    await waitFor(() =>
      expect(backrestService.addRepo).toHaveBeenCalledTimes(3),
    );
    expect(backrestService.addRepo).toHaveBeenLastCalledWith(
      expect.objectContaining({
        skipInit: true,
        repo: expect.objectContaining({
          id: "offline-nas",
          uri: "sftp:nas:/backups",
        }),
      }),
    );
    expect(setConfig).toHaveBeenCalledWith(savedConfig);
    expect(backrestService.listSnapshots).not.toHaveBeenCalled();
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_success_saved_pending({ id: "offline-nas" }),
    );
    // Modal closes and navigates to /repo/offline-nas.
    await waitFor(() =>
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
    );
    expect(screen.getByTestId("location-probe")).toHaveTextContent(
      "/repo/offline-nas",
    );
  });

  it("clears the pending-save override when Test Configuration succeeds without error, and keeps it when Test Configuration fails", async () => {
    const initErrMsg =
      'failed to initialize repo "nas-repo": dial tcp: connection refused';
    vi.mocked(backrestService.addRepo).mockRejectedValueOnce(
      connectError(Code.Unknown, initErrMsg),
    );
    vi.mocked(backrestService.checkRepoExists)
      .mockResolvedValueOnce(
        create(CheckRepoExistsResponseSchema, { error: "still offline" }),
      )
      .mockResolvedValueOnce(
        create(CheckRepoExistsResponseSchema, { exists: true }),
      );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "nas-repo",
      uri: "sftp:nas:/backups",
      password: "secret",
    });

    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(submitBtn);
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    });
    expect(submitBtn).toHaveAttribute("title", initErrMsg);

    // Failing Test Configuration leaves the override intact.
    await user.click(screen.getByTestId("add-repo-test-config"));
    await waitFor(() =>
      expect(backrestService.checkRepoExists).toHaveBeenCalledTimes(1),
    );
    expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    expect(submitBtn).toHaveAttribute("title", initErrMsg);

    // Succeeding Test Configuration clears the override back to normal Submit.
    await user.click(screen.getByTestId("add-repo-test-config"));
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    });
    expect(submitBtn).not.toHaveAttribute("title");
  });

  it("reverts Submit back to normal mode when Save Anyway (Pending) hits a non-eligible error", async () => {
    vi.mocked(backrestService.addRepo)
      .mockRejectedValueOnce(connectError(Code.Unknown, "nas unreachable"))
      .mockRejectedValueOnce(
        connectError(Code.PermissionDenied, "config is read-only"),
      );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "nas-repo",
      uri: "/tmp/nas",
      password: "secret",
    });

    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(submitBtn);
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    });

    await user.click(submitBtn);
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    });
    expect(submitBtn).not.toHaveAttribute("title");
  });

  it("does NOT switch Submit to 'Save Anyway (Pending)' for a non-eligible RPC error", async () => {
    vi.mocked(backrestService.addRepo).mockRejectedValueOnce(
      connectError(Code.InvalidArgument, "rejected-invalid-argument"),
    );
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "r1",
      uri: "/tmp/r1",
      password: "secret",
    });
    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(submitBtn);

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    expect(submitBtn).not.toHaveAttribute("title");
    expect(
      screen.queryByTestId("add-repo-init-error"),
    ).not.toBeInTheDocument();
  });

  it("does NOT switch Submit to 'Save Anyway (Pending)' on client-side validation error", async () => {
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });
    const submitBtn = await screen.findByTestId("add-repo-submit");
    await user.click(submitBtn);
    expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    expect(submitBtn).not.toHaveAttribute("title");
  });

  it("does NOT switch Submit to 'Save Anyway (Pending)' when onSaveOverride rejects", async () => {
    const onSaveOverride = vi
      .fn()
      .mockRejectedValue(connectError(Code.Unknown, "remote failure"));
    const { user } = renderWithProviders(
      <AddRepoModal template={null} onSaveOverride={onSaveOverride} />,
      { config: makeConfig() },
    );
    await fillCreateForm(user, {
      id: "remote-r",
      uri: "/tmp/r",
      password: "secret",
    });
    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(submitBtn);
    await waitFor(() => expect(onSaveOverride).toHaveBeenCalled());
    expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    expect(submitBtn).not.toHaveAttribute("title");
  });

  it("does NOT switch Submit to 'Save Anyway (Pending)' when editing an already-initialized repo", async () => {
    const initialized = makeRepo({
      id: "active-repo",
      guid: "a".repeat(64),
      uri: "/tmp/active",
      password: "pw",
    });
    vi.mocked(backrestService.addRepo).mockRejectedValueOnce(
      connectError(Code.Unknown, "failed to access repo at new URI"),
    );
    const { user } = renderWithProviders(
      <AddRepoModal template={initialized} />,
      { config: makeConfig({ repos: [initialized] }) },
    );
    const submitBtn = await screen.findByTestId("add-repo-submit");
    await user.click(submitBtn);
    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(submitBtn).toHaveTextContent(m.add_plan_modal_button_submit());
    expect(submitBtn).not.toHaveAttribute("title");
  });

  it("allows editing password (with Generate) and engine on a pending repo, suppresses URI-change warning and test not-found error", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    const errorSpy = vi.spyOn(alerts, "error");
    const pendingTemplate = makeRepo({
      id: "pending-repo",
      guid: "",
      uri: "/tmp/old-pending",
      password: "wrong-password",
      engine: Repo_Engine.RESTIC,
    });

    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { exists: false }),
    );
    vi.mocked(backrestService.addRepo).mockRejectedValueOnce(
      connectError(Code.Unknown, 'failed to initialize repo "pending-repo": offline'),
    );

    renderWithProviders(<AddRepoModal template={pendingTemplate} />, {
      config: makeConfig({ repos: [pendingTemplate] }),
      capabilities: makeCapabilities({ rusticAvailable: true }),
    });
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    // Name stays disabled, while password, Generate, and engine are enabled!
    expect(await screen.findByTestId("add-repo-name")).toBeDisabled();
    expect(getPasswordInput()).toBeEnabled();
    expect(
      screen.getByRole("button", { name: m.add_repo_modal_button_generate() }),
    ).toBeEnabled();
    expect(
      screen.getByRole("combobox", { name: m.add_repo_modal_field_engine() }),
    ).toBeEnabled();
    expect(
      screen.queryByText(m.add_repo_modal_field_uri_edit_hint()),
    ).not.toBeInTheDocument();

    // Changing URI on a pending repo does NOT show URI-change warning.
    const uriInput = getUriInput();
    await user.clear(uriInput);
    await user.paste("/tmp/new-pending");
    expect(
      screen.queryByTestId("add-repo-uri-change-warning"),
    ).not.toBeInTheDocument();

    // Test Configuration with exists=false succeeds as new repo (not edit-mode error).
    await user.click(screen.getByTestId("add-repo-test-config"));
    await waitFor(() =>
      expect(backrestService.checkRepoExists).toHaveBeenCalled(),
    );
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_test_success_new({ uri: "/tmp/new-pending" }),
    );
    expect(errorSpy).not.toHaveBeenCalled();

    // Generate button updates password on pending repo.
    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_button_generate() }),
    );
    expect(getPasswordInput().value).toMatch(/^[A-Za-z0-9]{48}$/);

    // Failed Submit on a pending repo transitions Submit to "Save Anyway (Pending)".
    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(submitBtn);
    await waitFor(() => {
      expect(submitBtn).toHaveTextContent(m.add_repo_modal_save_pending());
    });
    expect(submitBtn).toHaveAttribute(
      "title",
      'failed to initialize repo "pending-repo": offline',
    );
    expect(screen.queryByTestId("add-repo-init-error")).not.toBeInTheDocument();
  });
});
