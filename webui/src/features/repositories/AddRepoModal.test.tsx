import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { create } from "@bufbuild/protobuf";
import React, { useEffect } from "react";
import { useLocation } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { useShowModal } from "../../components/common/ModalManager";
import type { Repo } from "../../../gen/ts/v1/config_pb";

const mockBuildCfg = vi.hoisted(() => ({ isWindows: false }));
vi.mock("../../state/buildcfg", async (importOriginal) => {
  const orig = await importOriginal<typeof import("../../state/buildcfg")>();
  return {
    ...orig,
    get isWindows() {
      return mockBuildCfg.isWindows;
    },
  };
});

import {
  AddRepoModal,
  cryptoRandomPassword,
  getMissingSchemeEnvVarsHint,
  hasLocalPasswordConfig,
  isPendingSaveEligibleError,
} from "./AddRepoModal";
import {
  applySftpConfigToFlags,
  extractSftpFieldsFromFlags,
  hasCustomSftpFlags,
  isSftpFlag,
  parseManagedSftpArgsFlag,
  parseSftpUri,
} from "./sftpFlags";
import { renderWithProviders } from "../../test/render";
import { backrestService, backrestUIService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import {
  makeCapabilities,
  makeConfig,
  makeRepo,
  connectError,
  Code,
} from "../../test/proto";
import { Repo_Engine } from "../../../gen/ts/v1/config_pb";
import {
  CheckRepoExistsResponseSchema,
  SetupSftpResponseSchema,
} from "../../../gen/ts/v1/service_pb";
import { ResticSnapshotListSchema } from "../../../gen/ts/v1/restic_pb";
import { StringListSchema } from "../../../gen/ts/types/value_pb";

// The URIAutocomplete combobox is the only <input role="combobox"> in the
// modal (the Advanced-section EnumSelectors render as <button> triggers).
const getUriInput = (): HTMLInputElement =>
  screen
    .getAllByRole("combobox")
    .find((el) => el.tagName === "INPUT") as HTMLInputElement;

const getPasswordInput = (): HTMLInputElement =>
  screen.getByLabelText(m.login_password_placeholder()) as HTMLInputElement;

// Fills the three required create-mode fields (name / uri / password).
const fillCreateForm = async (
  user: ReturnType<typeof renderWithProviders>["user"],
  { id, uri, password }: { id: string; uri: string; password: string },
) => {
  const nameInput = await screen.findByPlaceholderText("repo1");
  await user.type(nameInput, id);
  // The autocomplete combobox drops characters under per-key typing; paste the
  // whole URI in a single input event instead.
  await user.click(getUriInput());
  await user.paste(uri);
  await user.type(getPasswordInput(), password);
};

describe("AddRepoModal", () => {
  beforeEach(() => {
    mockBuildCfg.isWindows = false;
    // pathAutocomplete is called by the URIAutocomplete on every keystroke; it
    // must return a thenable StringList or the input handler throws.
    vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, { values: [] }),
    );
    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, {}),
    );
  });

  it("renders name, uri, password fields and the submit button in create mode", async () => {
    renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    expect(await screen.findByPlaceholderText("repo1")).toBeInTheDocument();
    expect(getUriInput()).toBeInTheDocument();
    expect(getPasswordInput()).toBeInTheDocument();
    expect(screen.getByText("S3 e.g. s3:https://...")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    ).toBeInTheDocument();
  });

  it("blocks submission and surfaces validation feedback for an invalid repo name", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    // "bad name" contains a space, which fails namePattern.
    const nameInput = await screen.findByPlaceholderText("repo1");
    await user.type(nameInput, "bad name");

    // Inline validation feedback becomes visible.
    expect(
      await screen.findByText(m.settings_auth_name_pattern()),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    expect(backrestService.addRepo).not.toHaveBeenCalled();
    expect(errorSpy).toHaveBeenCalled();
  });

  it("creates a repo: calls addRepo, updates config context, and shows a success toast", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    const resolvedConfig = makeConfig({
      repos: [makeRepo({ id: "myrepo", uri: "/tmp/repo" })],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={null} />,
      { config: makeConfig() },
    );

    await fillCreateForm(user, {
      id: "myrepo",
      uri: "/tmp/repo",
      password: "supersecret",
    });

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());

    // The submit path (handleOk) writes directly via addRepo; checkRepoExists
    // is only exercised by the separate "Test Configuration" button.
    expect(backrestService.checkRepoExists).not.toHaveBeenCalled();
    expect(backrestService.addRepo).toHaveBeenCalledWith(
      expect.objectContaining({
        repo: expect.objectContaining({
          id: "myrepo",
          uri: "/tmp/repo",
          password: "supersecret",
        }),
      }),
    );
    expect(setConfig).toHaveBeenCalledWith(resolvedConfig);
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_success_added({ uri: "/tmp/repo" }),
    );
  });

  it("Test Configuration on an existing repo calls checkRepoExists and reports it exists", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { exists: true }),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "myrepo",
      uri: "/tmp/repo",
      password: "supersecret",
    });

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );

    await waitFor(() =>
      expect(backrestService.checkRepoExists).toHaveBeenCalled(),
    );
    expect(backrestService.checkRepoExists).toHaveBeenCalledWith(
      expect.objectContaining({
        repo: expect.objectContaining({ id: "myrepo", uri: "/tmp/repo" }),
      }),
    );
    expect(backrestService.addRepo).not.toHaveBeenCalled();
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_test_success_existing({ uri: "/tmp/repo" }),
    );
  });

  it("edit mode prefills fields, keeps name and password disabled while URI is editable, and deletes via confirm", async () => {
    const template = makeRepo({
      id: "existing-repo",
      uri: "/tmp/existing",
      password: "existing-pw",
    });
    const resolvedConfig = makeConfig();
    vi.mocked(backrestService.removeRepo).mockResolvedValue(resolvedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={template} />,
      { config: makeConfig({ repos: [template] }) },
    );

    // Prefilled fields: name and password stay disabled, while URI is editable.
    const nameInput = (await screen.findByDisplayValue(
      "existing-repo",
    )) as HTMLInputElement;
    expect(nameInput).toBeDisabled();
    expect(getUriInput()).toHaveValue("/tmp/existing");
    expect(getUriInput()).not.toBeDisabled();
    expect(getPasswordInput()).toBeDisabled();
    expect(
      screen.getByText(m.add_repo_modal_field_uri_edit_hint()),
    ).toBeInTheDocument();
    expect(
      screen.queryByTestId("add-repo-uri-change-warning"),
    ).not.toBeInTheDocument();

    // Delete requires a confirm click (ConfirmButton second press).
    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_delete() }),
    );
    const confirm = await screen.findByRole("button", {
      name: m.add_plan_modal_button_confirm_delete(),
    });
    await user.click(confirm);

    await waitFor(() => expect(backrestService.removeRepo).toHaveBeenCalled());
    expect(backrestService.removeRepo).toHaveBeenCalledWith(
      expect.objectContaining({ repoId: "existing-repo" }),
    );
    expect(setConfig).toHaveBeenCalledWith(resolvedConfig);
  });

  it("uses onSaveOverride when provided and does not call addRepo", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    const onSaveOverride = vi.fn().mockResolvedValue(undefined);

    const { user } = renderWithProviders(
      <AddRepoModal template={null} onSaveOverride={onSaveOverride} />,
      { config: makeConfig() },
    );

    await fillCreateForm(user, {
      id: "myrepo",
      uri: "/tmp/repo",
      password: "supersecret",
    });

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(onSaveOverride).toHaveBeenCalled());
    expect(onSaveOverride).toHaveBeenCalledWith(
      expect.objectContaining({
        id: "myrepo",
        uri: "/tmp/repo",
        password: "supersecret",
      }),
    );
    expect(backrestService.addRepo).not.toHaveBeenCalled();
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_success_updated({ uri: "/tmp/repo" }),
    );
  });

  it("shows an error toast and keeps the modal open when addRepo rejects", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    vi.mocked(backrestService.addRepo).mockRejectedValue(
      connectError(Code.Internal, "init failed"),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "myrepo",
      uri: "/tmp/repo",
      password: "supersecret",
    });

    const submit = screen.getByRole("button", {
      name: m.add_plan_modal_button_submit(),
    });
    await user.click(submit);

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain("init failed");

    // Modal is still mounted and the submit button transitions to the pending
    // save override and remains interactive.
    expect(
      screen.getByRole("button", { name: m.add_repo_modal_save_pending() }),
    ).not.toBeDisabled();
  });

  it("shows a non-blocking password hint when no password/env/flag is configured and hides it once provided", async () => {
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    expect(
      await screen.findByTestId("add-repo-password-env-hint"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(m.add_repo_modal_warning_missing_password()),
    ).toBeInTheDocument();

    await user.type(getPasswordInput(), "secret");
    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-password-env-hint"),
      ).not.toBeInTheDocument(),
    );
  });

  it("allows creating and testing a repo without inline password when password comes from process env", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { exists: false }),
    );
    const resolvedConfig = makeConfig({
      repos: [makeRepo({ id: "env-repo", uri: "/tmp/env-repo", password: "" })],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={null} />,
      { config: makeConfig() },
    );

    const nameInput = await screen.findByPlaceholderText("repo1");
    await user.type(nameInput, "env-repo");
    await user.click(getUriInput());
    await user.paste("/tmp/env-repo");

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );
    await waitFor(() =>
      expect(backrestService.checkRepoExists).toHaveBeenCalledWith(
        expect.objectContaining({
          repo: expect.objectContaining({
            id: "env-repo",
            uri: "/tmp/env-repo",
            password: "",
          }),
        }),
      ),
    );
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_test_success_new({ uri: "/tmp/env-repo" }),
    );

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );
    await waitFor(() =>
      expect(backrestService.addRepo).toHaveBeenCalledWith(
        expect.objectContaining({
          repo: expect.objectContaining({
            id: "env-repo",
            uri: "/tmp/env-repo",
            password: "",
          }),
        }),
      ),
    );
    expect(setConfig).toHaveBeenCalledWith(resolvedConfig);
  });

  it("surfaces backend error toast when Test Configuration rejects a missing password everywhere", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    vi.mocked(backrestService.checkRepoExists).mockRejectedValue(
      connectError(Code.InvalidArgument, "validation error: missing repo password"),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    const nameInput = await screen.findByPlaceholderText("repo1");
    await user.type(nameInput, "no-pw");
    await user.click(getUriInput());
    await user.paste("/tmp/no-pw");

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain("missing repo password");
  });

  it("allows editing and testing an existing repo with no inline password", async () => {
    const template = makeRepo({
      id: "env-existing",
      uri: "/tmp/env-existing",
      password: "",
    });
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { exists: true }),
    );
    const updatedConfig = makeConfig({ repos: [template] });
    vi.mocked(backrestService.addRepo).mockResolvedValue(updatedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={template} />,
      { config: makeConfig({ repos: [template] }) },
    );

    expect(
      await screen.findByTestId("add-repo-password-env-hint"),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );
    await waitFor(() =>
      expect(backrestService.checkRepoExists).toHaveBeenCalled(),
    );

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );
    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(setConfig).toHaveBeenCalledWith(updatedConfig);
  });

  it("shows warning banner when URI changes in edit mode and submits updated URI", async () => {
    const successSpy = vi.spyOn(alerts, "success");
    const template = makeRepo({
      id: "moved-repo",
      guid: "a".repeat(64),
      uri: "/mnt/old/repo",
      password: "existing-pw",
    });
    const updatedRepo = makeRepo({
      id: "moved-repo",
      guid: "a".repeat(64),
      uri: "/mnt/new/repo",
      password: "existing-pw",
    });
    const resolvedConfig = makeConfig({ repos: [updatedRepo] });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={template} />,
      { config: makeConfig({ repos: [template] }) },
    );

    const uriInput = getUriInput();
    expect(uriInput).not.toBeDisabled();
    expect(
      screen.queryByTestId("add-repo-uri-change-warning"),
    ).not.toBeInTheDocument();

    // Change URI to a new location -> warning banner appears.
    await user.clear(uriInput);
    await user.paste("/mnt/new/repo");

    const warning = await screen.findByTestId("add-repo-uri-change-warning");
    expect(warning).toBeInTheDocument();
    expect(warning).toHaveTextContent(m.add_repo_modal_warning_uri_change());

    // Reverting back to the initial URI hides the change warning.
    await user.clear(uriInput);
    await user.paste("/mnt/old/repo");
    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-uri-change-warning"),
      ).not.toBeInTheDocument(),
    );

    // Update to the new URI and submit.
    await user.clear(uriInput);
    await user.paste("/mnt/new/repo");
    await screen.findByTestId("add-repo-uri-change-warning");

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(backrestService.addRepo).toHaveBeenCalledWith(
      expect.objectContaining({
        repo: expect.objectContaining({
          id: "moved-repo",
          guid: "a".repeat(64),
          uri: "/mnt/new/repo",
          password: "existing-pw",
        }),
      }),
    );
    expect(setConfig).toHaveBeenCalledWith(resolvedConfig);
    expect(successSpy).toHaveBeenCalledWith(
      m.add_repo_modal_success_updated({ uri: "/mnt/new/repo" }),
    );
  });

  it("keeps URI and custom toggles disabled for remote-origin read-only repositories while keeping JSON Preview accessible", async () => {
    const template = makeRepo({
      id: "remote-repo",
      uri: "/tmp/remote",
      password: "pw",
      originInstanceId: "peer-1",
      autoUnlock: false,
      shared: false,
    });

    const { user } = renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
    });

    const nameInput = (await screen.findByDisplayValue(
      "remote-repo",
    )) as HTMLInputElement;
    expect(nameInput).toBeDisabled();
    expect(getUriInput()).toBeDisabled();
    expect(
      screen.queryByText(m.add_repo_modal_field_uri_edit_hint()),
    ).not.toBeInTheDocument();

    const fieldset = nameInput.closest("fieldset") as HTMLFieldSetElement;
    expect(fieldset).toBeDisabled();
    expect(fieldset.style.pointerEvents).toBe("none");

    // Verify custom ToggleField controls are disabled and synthetic clicks
    // cannot mutate formData on read-only remote-origin repositories.
    const autoUnlockLabel = screen
      .getByText(m.add_repo_modal_field_auto_unlock())
      .closest("label") as HTMLLabelElement;
    const sharedLabel = screen
      .getByText(m.add_repo_modal_shared())
      .closest("label") as HTMLLabelElement;
    const autoUnlockCheckbox = autoUnlockLabel.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    const sharedCheckbox = sharedLabel.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(autoUnlockCheckbox).toBeDisabled();
    expect(sharedCheckbox).toBeDisabled();

    fireEvent.click(autoUnlockLabel.firstElementChild as HTMLElement);
    fireEvent.click(autoUnlockCheckbox);
    fireEvent.click(sharedLabel.firstElementChild as HTMLElement);
    fireEvent.click(sharedCheckbox);

    expect(autoUnlockCheckbox).not.toBeChecked();
    expect(sharedCheckbox).not.toBeChecked();
    expect(
      screen.queryByText(m.add_repo_modal_shared_forget_hint()),
    ).not.toBeInTheDocument();

    // JSON Preview lives outside the disabled fieldset so it remains clickable.
    const previewTrigger = screen.getByRole("button", {
      name: m.add_repo_modal_preview_json(),
    });
    expect(previewTrigger).toBeEnabled();
    await user.click(previewTrigger);
    const jsonPreview = await screen.findByText(/"id": "remote-repo"/);
    expect(jsonPreview).toBeInTheDocument();
    expect(jsonPreview).toHaveTextContent(/"autoUnlock": false/);
    expect(jsonPreview).toHaveTextContent(/"shared": false/);
  });

  it("shows error when Test Configuration finds no repo at a changed URI in edit mode", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    const template = makeRepo({
      id: "existing-repo",
      uri: "/tmp/old-path",
      password: "pw",
    });
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { exists: false }),
    );

    const { user } = renderWithProviders(
      <AddRepoModal template={template} />,
      { config: makeConfig({ repos: [template] }) },
    );

    const uriInput = getUriInput();
    await user.clear(uriInput);
    await user.paste("/tmp/wrong-path");

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    expect(errorSpy).toHaveBeenCalledWith(
      m.add_repo_modal_test_error_not_found_on_edit({ uri: "/tmp/wrong-path" }),
    );
  });

  it("allows submitting an s3: repo without inline AWS env vars while showing a non-blocking scheme env hint that hides once credentials are provided", async () => {
    const resolvedConfig = makeConfig({
      repos: [
        makeRepo({
          id: "s3-repo",
          uri: "s3:https://s3.amazonaws.com/my-bucket",
          password: "secret",
        }),
      ],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    const { user, setConfig } = renderWithProviders(
      <AddRepoModal template={null} />,
      { config: makeConfig() },
    );

    await fillCreateForm(user, {
      id: "s3-repo",
      uri: "s3:https://s3.amazonaws.com/my-bucket",
      password: "secret",
    });

    const hint = await screen.findByTestId("add-repo-scheme-env-hint");
    expect(hint).toBeInTheDocument();
    expect(hint).toHaveTextContent(/AWS_ACCESS_KEY_ID/);
    expect(hint).toHaveTextContent(/AWS_SHARED_CREDENTIALS_FILE/);

    // Submit works even with no inline AWS env vars configured.
    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );
    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(setConfig).toHaveBeenCalledWith(resolvedConfig);

    // Supplying AWS_ACCESS_KEY_ID + AWS_SECRET_ACCESS_KEY hides the scheme hint.
    const envGroup = screen.getByTestId("add-repo-env");
    await user.click(
      within(envGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const firstEnvInput = within(envGroup).getAllByTestId(
      "add-repo-env-input",
    )[0];
    await user.click(firstEnvInput);
    await user.paste("AWS_ACCESS_KEY_ID=AKIAEXAMPLE");

    // Partial match remains visible asking for AWS_SECRET_ACCESS_KEY.
    expect(screen.getByTestId("add-repo-scheme-env-hint")).toHaveTextContent(
      /AWS_SECRET_ACCESS_KEY/,
    );

    await user.click(
      within(envGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const envInputs = within(envGroup).getAllByTestId("add-repo-env-input");
    await user.click(envInputs[1]);
    await user.paste("AWS_SECRET_ACCESS_KEY=supersecret");

    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-scheme-env-hint"),
      ).not.toBeInTheDocument(),
    );
  });

  it("hides the s3 scheme env hint when AWS_SHARED_CREDENTIALS_FILE is provided", async () => {
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await screen.findByPlaceholderText("repo1");
    await user.click(getUriInput());
    await user.paste("s3:https://s3.amazonaws.com/my-bucket");

    expect(
      await screen.findByTestId("add-repo-scheme-env-hint"),
    ).toBeInTheDocument();

    const envGroup = screen.getByTestId("add-repo-env");
    await user.click(
      within(envGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const envInput = within(envGroup).getByTestId("add-repo-env-input");
    await user.click(envInput);
    await user.paste("AWS_SHARED_CREDENTIALS_FILE=/root/.aws/credentials");

    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-scheme-env-hint"),
      ).not.toBeInTheDocument(),
    );
  });

  it("blocks submission when an env var entry does not match KEY=VALUE format", async () => {
    const errorSpy = vi.spyOn(alerts, "error");
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "bad-env-repo",
      uri: "/tmp/repo",
      password: "secret",
    });

    const envGroup = screen.getByTestId("add-repo-env");
    await user.click(
      within(envGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const envInput = within(envGroup).getByTestId("add-repo-env-input");
    await user.click(envInput);
    await user.paste("MISSING_EQUALS");

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(m.add_repo_modal_error_env_format());
    expect(backrestService.addRepo).not.toHaveBeenCalled();
  });

  it("Generate button populates a 48-char alphanumeric password and clears the missing-password hint", async () => {
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    expect(
      await screen.findByTestId("add-repo-password-env-hint"),
    ).toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_button_generate() }),
    );

    const pwInput = getPasswordInput();
    expect(pwInput.value).toMatch(/^[A-Za-z0-9]{48}$/);
    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-password-env-hint"),
      ).not.toBeInTheDocument(),
    );
  });

  it("hides engine selector by default when server does not report rustic available", async () => {
    renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
      capabilities: makeCapabilities({ rusticAvailable: false }),
    });

    await screen.findByPlaceholderText("repo1");
    expect(screen.queryByTestId("add-repo-engine")).not.toBeInTheDocument();
  });

  it("shows engine selector when rustic is available, marks it experimental, differentiates form, and submits ENGINE_RUSTIC", async () => {
    const resolvedConfig = makeConfig({
      repos: [
        makeRepo({
          id: "myrustic",
          uri: "opendal:s3",
          engine: Repo_Engine.RUSTIC,
        }),
      ],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
      capabilities: makeCapabilities({ rusticAvailable: true }),
    });
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    const engineTrigger = await screen.findByRole("combobox", {
      name: m.add_repo_modal_field_engine(),
    });
    expect(
      screen.queryByTestId("add-repo-rustic-experimental-warning"),
    ).not.toBeInTheDocument();

    await user.click(engineTrigger);
    const rusticOption = await screen.findByRole("option", {
      name: /Rustic \(Experimental\)/i,
    });
    await user.click(rusticOption);

    // Experimental warning banner appears, Auto-Unlock hides, and URI helper switches to rustic-native URIs.
    expect(
      screen.getByTestId("add-repo-rustic-experimental-warning"),
    ).toHaveTextContent(m.add_repo_modal_warning_rustic_experimental());
    expect(
      screen.queryByText(m.add_repo_modal_field_auto_unlock()),
    ).not.toBeInTheDocument();
    expect(
      screen.getByText(m.add_repo_modal_field_uri_tooltip_rustic_opendal()),
    ).toBeInTheDocument();
    expect(
      screen.getByText(m.add_repo_modal_warning_missing_password_rustic()),
    ).toBeInTheDocument();

    // Entering a restic-only scheme triggers a warning banner and does NOT open SFTP wizard.
    const nameInput = screen.getByPlaceholderText("repo1");
    await user.type(nameInput, "myrustic");
    await user.click(getUriInput());
    await user.paste("sftp:user@host:/repo");
    expect(
      await screen.findByTestId("add-repo-rustic-uri-warning"),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(m.add_repo_modal_setup_ssh_key_optional()),
    ).not.toBeInTheDocument();

    // Switching to opendal:s3 clears warning and submits without requiring restic AWS_* env vars.
    await user.clear(getUriInput());
    await user.paste("opendal:s3");
    await waitFor(() =>
      expect(
        screen.queryByTestId("add-repo-rustic-uri-warning"),
      ).not.toBeInTheDocument(),
    );
    await user.type(getPasswordInput(), "rustic-secret");

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    expect(backrestService.addRepo).toHaveBeenCalledWith(
      expect.objectContaining({
        repo: expect.objectContaining({
          id: "myrustic",
          uri: "opendal:s3",
          engine: Repo_Engine.RUSTIC,
        }),
      }),
    );
  });

  it("disables engine selector in edit mode for an existing rustic repo and warns if server disables rustic", async () => {
    const template = makeRepo({
      id: "rustic-existing",
      uri: "local:/tmp/rustic",
      password: "pw",
      engine: Repo_Engine.RUSTIC,
    });
    renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
      capabilities: makeCapabilities({ rusticAvailable: false }),
    });

    const engineTrigger = await screen.findByRole("combobox", {
      name: m.add_repo_modal_field_engine(),
    });
    expect(engineTrigger).toBeDisabled();
    expect(
      screen.getByTestId("add-repo-rustic-experimental-warning"),
    ).toBeInTheDocument();
    expect(
      screen.getByTestId("add-repo-rustic-unavailable"),
    ).toBeInTheDocument();
  });
});

describe("getMissingSchemeEnvVarsHint", () => {
  it("returns null for non-cloud schemes or satisfied cloud schemes and returns hint otherwise", () => {
    expect(getMissingSchemeEnvVarsHint({ uri: "/tmp/local", env: [] })).toBeNull();
    expect(
      getMissingSchemeEnvVarsHint({ uri: "sftp:user@host:/repo", env: [] }),
    ).toBeNull();
    expect(
      getMissingSchemeEnvVarsHint({
        engine: "ENGINE_RUSTIC",
        uri: "s3:https://example/bucket",
        env: [],
      }),
    ).toBeNull();
    expect(
      getMissingSchemeEnvVarsHint({ uri: "s3:https://example/bucket", env: [] }),
    ).toContain("s3");
    expect(
      getMissingSchemeEnvVarsHint({
        uri: "s3:https://example/bucket",
        env: ["AWS_SHARED_CREDENTIALS_FILE=/etc/aws/creds"],
      }),
    ).toBeNull();
    expect(
      getMissingSchemeEnvVarsHint({
        uri: "s3:https://example/bucket",
        env: ["AWS_SHARED_CREDENTIALS_FILE="],
      }),
    ).not.toBeNull();
    expect(getMissingSchemeEnvVarsHint({ uri: "s3:https://example/bucket", env: [" AWS_SHARED_CREDENTIALS_FILE=/etc/aws/creds"] })).not.toBeNull();
    expect(
      getMissingSchemeEnvVarsHint({
        uri: "b2:my-bucket",
        env: ["B2_ACCOUNT_ID=id", "B2_ACCOUNT_KEY=key"],
      }),
    ).toBeNull();
  });
});

describe("cryptoRandomPassword", () => {
  it("generates 48-character passwords strictly from [A-Za-z0-9]", () => {
    const seen = new Set<string>();
    for (let i = 0; i < 100; i++) {
      const pw = cryptoRandomPassword();
      expect(pw).toHaveLength(48);
      expect(pw).toMatch(/^[A-Za-z0-9]{48}$/);
      seen.add(pw);
    }
    expect(seen.size).toBe(100);
  });

  it("uses rejection sampling to avoid modulo bias for bytes >= 248", () => {
    const spy = vi.spyOn(crypto, "getRandomValues").mockImplementation((arr) => {
      const bytes = arr as Uint8Array;
      const sample = [248, 249, 254, 255, 0, 62, 124, 186, 61, 247];
      for (let i = 0; i < bytes.length; i++) {
        bytes[i] = sample[i % sample.length];
      }
      return arr;
    });

    try {
      const pw = cryptoRandomPassword(6);
      // 248, 249, 254, 255 must be skipped; 0/62/124/186 -> 'A', 61/247 -> '9'.
      expect(pw).toBe("AAAA99");
    } finally {
      spy.mockRestore();
    }
  });

  it("produces an unbiased uniform distribution across all 62 alphabet characters", () => {
    const alphabet =
      "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
    const counts = new Map<string, number>();
    for (const ch of alphabet) counts.set(ch, 0);

    const calls = 1292; // 1292 * 48 = 62,016 chars (~1000.26 expected per char)
    for (let i = 0; i < calls; i++) {
      const pw = cryptoRandomPassword();
      for (const ch of pw) {
        counts.set(ch, (counts.get(ch) ?? 0) + 1);
      }
    }

    const total = calls * 48;
    const expected = total / alphabet.length;
    let chiSquared = 0;
    for (const count of counts.values()) {
      expect(count).toBeGreaterThan(0);
      chiSquared += (count - expected) ** 2 / expected;
    }
    // df = 61: uniform mean = 61, std = ~11; biased modulo has chi2 ~ 470.
    expect(chiSquared).toBeLessThan(140);
  });
});

describe("hasLocalPasswordConfig", () => {
  it("returns false when no password, env var, or password flag is set", () => {
    expect(hasLocalPasswordConfig({ password: "", env: [], flags: [] })).toBe(
      false,
    );
    expect(
      hasLocalPasswordConfig({
        password: "",
        env: ["RESTIC_PASSWORD="],
        flags: ["--no-cache", "--password-file=", "--password-file"],
      }),
    ).toBe(false);
  });

  it("returns true for inline password, RESTIC_PASSWORD* env vars, or password flags", () => {
    expect(hasLocalPasswordConfig({ password: "secret" })).toBe(true);
    expect(
      hasLocalPasswordConfig({ env: ["RESTIC_PASSWORD=secret"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ env: ["RESTIC_PASSWORD_FILE=/run/secrets/pw"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        env: ["RESTIC_PASSWORD_COMMAND=cat /secrets/pw"],
      }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ env: ["RESTIC_PASSWORD=${MY_VAR}"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ flags: ["--insecure-no-password"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ flags: ["--password-file=/tmp/pw"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ flags: ["--password-file /tmp/pw"] }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({ flags: ["--password-file", "/tmp/pw"] }),
    ).toBe(true);
    expect(hasLocalPasswordConfig({ flags: ["-p /tmp/pw"] })).toBe(true);
    expect(
      hasLocalPasswordConfig({ flags: ["--password-command=echo secret"] }),
    ).toBe(true);
  });

  it("enforces rustic-native env vars and flags when engine is ENGINE_RUSTIC", () => {
    expect(
      hasLocalPasswordConfig({ engine: "ENGINE_RUSTIC", password: "secret" }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        env: ["RUSTIC_PASSWORD=secret"],
      }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        env: ["RUSTIC_KEY_FILE=/tmp/key"],
      }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        env: ["RUSTIC_USE_PROFILE=/etc/rustic.toml"],
      }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        flags: ["-P myprofile"],
      }),
    ).toBe(true);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        flags: ["--key-command=cat /key"],
      }),
    ).toBe(true);

    // Rejects restic-specific credentials/flags on rustic repos.
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        env: ["RESTIC_PASSWORD=secret"],
      }),
    ).toBe(false);
    expect(
      hasLocalPasswordConfig({
        engine: "ENGINE_RUSTIC",
        flags: ["--insecure-no-password"],
      }),
    ).toBe(false);
  });
});

describe("isPendingSaveEligibleError", () => {
  it("returns false for every non-pending ConnectError code", () => {
    const nonEligibleCodes = [
      Code.InvalidArgument,
      Code.FailedPrecondition,
      Code.Unavailable,
      Code.Unauthenticated,
      Code.PermissionDenied,
      Code.Canceled,
    ];
    for (const code of nonEligibleCodes) {
      expect(isPendingSaveEligibleError(connectError(code))).toBe(false);
    }
  });

  it("returns false for non-ConnectError values", () => {
    expect(isPendingSaveEligibleError(new Error("boom"))).toBe(false);
    expect(isPendingSaveEligibleError("boom")).toBe(false);
    expect(isPendingSaveEligibleError(null)).toBe(false);
    expect(isPendingSaveEligibleError(undefined)).toBe(false);
  });

  it("returns true for eligible ConnectError codes", () => {
    expect(isPendingSaveEligibleError(connectError(Code.Unknown))).toBe(true);
    expect(isPendingSaveEligibleError(connectError(Code.Internal))).toBe(true);
    expect(
      isPendingSaveEligibleError(connectError(Code.DeadlineExceeded)),
    ).toBe(true);
  });
});

describe("SFTP helpers", () => {
  it("parseSftpUri handles scp-style, URL-style, and IPv6 URIs", () => {
    expect(parseSftpUri("sftp:user@host:/repo")).toEqual({
      user: "user",
      host: "host",
    });
    expect(parseSftpUri("sftp:storagebox:/folder")).toEqual({
      user: undefined,
      host: "storagebox",
    });
    expect(parseSftpUri("sftp://alice@example.com:2222/backups")).toEqual({
      user: "alice",
      host: "example.com",
      port: 2222,
    });
    expect(parseSftpUri("sftp://alice@[::1]:2323/backups")).toEqual({
      user: "alice",
      host: "::1",
      port: 2323,
    });
    expect(parseSftpUri("sftp://[::1]/backups")).toEqual({
      user: undefined,
      host: "::1",
    });
    expect(parseSftpUri("sftp:user@[::1]:/repo")).toEqual({
      user: "user",
      host: "::1",
    });
    expect(parseSftpUri("sftp:[::1]:/repo")).toEqual({
      user: undefined,
      host: "::1",
    });
    expect(parseSftpUri("sftp:user@")).toEqual({
      user: "user",
      host: "",
    });
    for (const [uri, expected] of [
      ["sftp://host:22abc/path", { user: undefined, host: "host" }],
      ["sftp://host:0/path", { user: undefined, host: "host" }],
      ["sftp://host:99999/path", { user: undefined, host: "host" }],
      ["sftp://[::1/path", { user: undefined, host: "" }],
      ["sftp:user@[::1:/repo", { user: "user", host: "" }],
    ] as const) expect(parseSftpUri(uri)).toEqual(expected);
  });

  it("detects custom SFTP flags vs Backrest-managed sftp.args and updates flags without clobbering custom configs", () => {
    expect(isSftpFlag("--no-cache")).toBe(false);
    expect(isSftpFlag("-o sftp.connections=5")).toBe(false);
    expect(isSftpFlag(`-o sftp.args="-F /config/.ssh/config"`)).toBe(true);
    expect(isSftpFlag(`-osftp.args='-i /key'`)).toBe(true);
    expect(isSftpFlag(`-o cache.dir=/tmp,sftp.args="-i /key"`)).toBe(true);
    expect(isSftpFlag(`-o sftp.command="ssh -i /key -s sftp"`)).toBe(true);

    // Managed flags (standalone sftp.args with only -oBatchMode=yes, -i, -p, -oUserKnownHostsFile)
    expect(
      parseManagedSftpArgsFlag(
        `--option=sftp.args='-oBatchMode=yes -i /my/key -p 2222 -oUserKnownHostsFile=/my/kh'`,
      ),
    ).toEqual({
      identityFile: "/my/key",
      port: 2222,
      knownHostsPath: "/my/kh",
    });
    expect(
      parseManagedSftpArgsFlag(
        `-o sftp.args="-o userknownhostsfile=/kh1 -o BatchMode=yes"`,
      ),
    ).toEqual({
      identityFile: "",
      port: null,
      knownHostsPath: "/kh1",
    });
    expect(
      parseManagedSftpArgsFlag(`-o sftp.args="-ouserknownhostsfile=/kh2"`),
    ).toEqual({
      identityFile: "",
      port: null,
      knownHostsPath: "/kh2",
    });

    // Custom / combined / malformed flags return null from parseManagedSftpArgsFlag
    const customFlag = `-o sftp.args="-F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"`;
    const colocatedFlag = `--no-cache -o sftp.args="-i /config/.ssh/id_ed25519" --verbose`;
    const csvFlag = `-o cache.dir=/tmp,sftp.args="-i /key"`;
    const cmdFlag = `-o sftp.command="ssh -i /key -s sftp"`;
    expect(parseManagedSftpArgsFlag(customFlag)).toBeNull();
    expect(parseManagedSftpArgsFlag(colocatedFlag)).toBeNull();
    expect(parseManagedSftpArgsFlag(csvFlag)).toBeNull();
    expect(parseManagedSftpArgsFlag(cmdFlag)).toBeNull();
    expect(parseManagedSftpArgsFlag(`--option=sftp.args='unclosed`)).toBeNull();

    // hasCustomSftpFlags flags any custom directive or duplicate sftp.args lines
    expect(hasCustomSftpFlags(["--no-cache"])).toBe(false);
    expect(
      hasCustomSftpFlags([`--option=sftp.args='-oBatchMode=yes -p 23'`]),
    ).toBe(false);
    expect(hasCustomSftpFlags([customFlag])).toBe(true);
    expect(hasCustomSftpFlags([colocatedFlag])).toBe(true);
    expect(hasCustomSftpFlags([csvFlag])).toBe(true);
    expect(hasCustomSftpFlags([cmdFlag])).toBe(true);
    expect(hasCustomSftpFlags([`--no-cache ${cmdFlag}`])).toBe(true);
    expect(
      hasCustomSftpFlags([
        `--option=sftp.args='-i /key1'`,
        `--option=sftp.args='-p 2222'`,
      ]),
    ).toBe(true);

    // extractSftpFieldsFromFlags leaves custom configs blank while helpers are disabled
    expect(extractSftpFieldsFromFlags([customFlag])).toEqual({
      identityFile: "",
      port: null,
      knownHostsPath: "",
    });
    expect(
      extractSftpFieldsFromFlags([`--option=sftp.args='-i /my/key -p 2222'`]),
    ).toEqual({
      identityFile: "/my/key",
      port: 2222,
      knownHostsPath: "",
    });

    // applySftpConfigToFlags preserves non-SFTP and custom SFTP flags untouched
    expect(
      applySftpConfigToFlags(["--no-cache"], {
        identityFile: "",
        port: null,
        knownHostsPath: "",
      }),
    ).toEqual(["--no-cache"]);
    for (const preserved of [[customFlag], [colocatedFlag], [cmdFlag]]) {
      expect(
        applySftpConfigToFlags(preserved, {
          identityFile: "/ignored",
          port: 2222,
          knownHostsPath: "/ignored/kh",
        }),
      ).toEqual(preserved);
    }

    // Builds, updates, and clears canonical managed --option=sftp.args flag
    expect(
      applySftpConfigToFlags([], {
        identityFile: "C:\\Users\\Alice Smith\\.ssh\\id_ed25519",
        port: null,
        knownHostsPath: "C:\\Users\\Alice Smith\\.ssh\\known_hosts",
      }),
    ).toEqual([
      `--option=sftp.args='-oBatchMode=yes -i "C:\\Users\\Alice Smith\\.ssh\\id_ed25519" -oUserKnownHostsFile="C:\\Users\\Alice Smith\\.ssh\\known_hosts"'`,
    ]);
    expect(
      applySftpConfigToFlags(
        ["--no-cache", `--option=sftp.args='-oBatchMode=yes -i /old'`],
        {
          identityFile: "/new",
          port: 2222,
          knownHostsPath: "",
        },
      ),
    ).toEqual([
      "--no-cache",
      `--option=sftp.args='-oBatchMode=yes -i /new -p 2222'`,
    ]);
    expect(
      applySftpConfigToFlags(
        ["--no-cache", `--option=sftp.args='-oBatchMode=yes -p 2222'`],
        {
          identityFile: "",
          port: null,
          knownHostsPath: "",
        },
      ),
    ).toEqual(["--no-cache"]);

    expect(applySftpConfigToFlags([], { identityFile: "/k", port: 65536, knownHostsPath: "" })).toEqual([`--option=sftp.args='-oBatchMode=yes -i /k'`]);
    expect(applySftpConfigToFlags([], { identityFile: "/k", port: 22.5, knownHostsPath: "" })).toEqual([`--option=sftp.args='-oBatchMode=yes -i /k'`]);
    expect(applySftpConfigToFlags([], { identityFile: "/o'b/id", port: 2222, knownHostsPath: '/t/k"h' })).toEqual([`--option=sftp.args='-oBatchMode=yes -p 2222'`]);
  });
});

describe("AddRepoModal SFTP behavior", () => {
  beforeEach(() => {
    mockBuildCfg.isWindows = false;
    vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, { values: [] }),
    );
    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, {}),
    );
  });

  it("does not inject a duplicate sftp.args flag when custom -o sftp.args is added in Flags", async () => {
    const resolvedConfig = makeConfig({
      repos: [makeRepo({ id: "sftp-alias", uri: "sftp:storagebox:/repo" })],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(resolvedConfig);

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "sftp-alias",
      uri: "sftp:storagebox:/repo",
      password: "secret",
    });

    // Add custom -o sftp.args in Advanced -> Flags
    const flagsGroup = screen.getByTestId("add-repo-flags");
    await user.click(
      within(flagsGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const flagInput = within(flagsGroup).getByTestId("add-repo-flags-input");
    await user.click(flagInput);
    await user.paste(`-o sftp.args="-F /config/.ssh/config"`);

    expect(
      await screen.findByTestId("add-repo-sftp-custom-flags-hint"),
    ).toBeInTheDocument();
    expect(screen.getByTestId("add-repo-sftp-identity")).toBeDisabled();
    expect(
      within(screen.getByTestId("add-repo-sftp-port")).getByRole("spinbutton"),
    ).toBeDisabled();
    expect(screen.getByTestId("add-repo-sftp-known-hosts")).toBeDisabled();

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    const submittedRepo = vi.mocked(backrestService.addRepo).mock.calls[0][0].repo!;
    expect(submittedRepo.flags).toEqual([`-o sftp.args="-F /config/.ssh/config"`]);
  });

  it("preserves custom sftp.args options and disables helper fields when editing an existing SFTP repo", async () => {
    const template = makeRepo({
      id: "sftp-edit",
      uri: "sftp:storagebox:/repo",
      password: "secret",
      flags: [
        `-o sftp.args="-F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"`,
      ],
    });
    vi.mocked(backrestService.addRepo).mockResolvedValue(
      makeConfig({ repos: [template] }),
    );

    const { user } = renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
    });

    expect(
      await screen.findByTestId("add-repo-sftp-custom-flags-hint"),
    ).toBeInTheDocument();
    expect(screen.getByTestId("add-repo-sftp-identity")).toBeDisabled();
    expect(
      within(screen.getByTestId("add-repo-sftp-port")).getByRole("spinbutton"),
    ).toBeDisabled();
    expect(screen.getByTestId("add-repo-sftp-known-hosts")).toBeDisabled();

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    const submittedRepo = vi.mocked(backrestService.addRepo).mock.calls[0][0].repo!;
    expect(submittedRepo.flags).toEqual([
      `-o sftp.args="-F /config/.ssh/config -o UserKnownHostsFile=/config/.ssh/known_hosts"`,
    ]);
  });

  it("Setup SSH Key sends empty port for ssh config aliases and preserves knownHostsPath on scan failure", async () => {
    vi.mocked(backrestService.setupSftp).mockResolvedValue(
      create(SetupSftpResponseSchema, {
        publicKey: "ssh-ed25519 AAAA test",
        keyPath: "/config/.backrest-ssh/id_ed25519_storagebox",
        knownHostsPath: "",
        error: "Could not scan host key",
      }),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "alias-repo",
      uri: "sftp:storagebox:/repo",
      password: "secret",
    });

    await user.click(screen.getByTestId("add-repo-sftp-known-hosts"));
    await user.paste("/custom/known_hosts");

    await user.click(
      screen.getByText(m.add_repo_modal_setup_ssh_key_optional()),
    );
    await user.click(screen.getByTestId("add-repo-sftp-generate-key"));

    await waitFor(() =>
      expect(backrestService.setupSftp).toHaveBeenCalledWith({
        host: "storagebox",
        port: "",
        username: "",
      }),
    );
    expect(screen.getByTestId("add-repo-sftp-identity")).toHaveValue(
      "/config/.backrest-ssh/id_ed25519_storagebox",
    );
    // Must not overwrite existing knownHostsPath with "" when scan failed.
    expect(screen.getByTestId("add-repo-sftp-known-hosts")).toHaveValue(
      "/custom/known_hosts",
    );
  });

  it("Unknown SFTP Host Key dialog shows single Close button and omits Setup SSH Key when identity file is set", async () => {
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { hostKeyUntrusted: true }),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "sftp-repo",
      uri: "sftp:user@host:/repo",
      password: "secret",
    });
    await user.click(screen.getByTestId("add-repo-sftp-identity"));
    await user.paste("/home/user/.ssh/id_ed25519");

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );

    const title = await screen.findByText(
      m.add_repo_modal_unknown_sftp_host_key(),
    );
    const alertDialog = title.closest('[role="dialog"]') as HTMLElement;
    expect(alertDialog).toBeInTheDocument();
    expect(alertDialog).toHaveTextContent(
      m.add_repo_modal_to_proceed_known_hosts_manual_unix(),
    );
    expect(
      within(alertDialog).queryByText(/Setup SSH Key/),
    ).not.toBeInTheDocument();
    expect(
      within(alertDialog).queryByRole("button", {
        name: m.add_repo_modal_confirm(),
      }),
    ).not.toBeInTheDocument();
    expect(
      within(alertDialog).getByText(m.button_close()),
    ).toBeInTheDocument();
  });

  it("on Windows, shows SFTP config fields without Setup SSH Key and shows Windows known_hosts guidance", async () => {
    mockBuildCfg.isWindows = true;
    vi.mocked(backrestService.checkRepoExists).mockResolvedValue(
      create(CheckRepoExistsResponseSchema, { hostKeyUntrusted: true }),
    );

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "win-sftp",
      uri: "sftp:user@host:/repo",
      password: "secret",
    });

    // SFTP Identity / Port / Known Hosts fields are visible on Windows;
    // Setup SSH Key accordion is hidden.
    expect(
      screen.getByTestId("add-repo-sftp-identity"),
    ).toBeInTheDocument();
    expect(screen.getByTestId("add-repo-sftp-port")).toBeInTheDocument();
    expect(
      screen.getByTestId("add-repo-sftp-known-hosts"),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(m.add_repo_modal_setup_ssh_key_optional()),
    ).not.toBeInTheDocument();

    await user.click(
      screen.getByRole("button", { name: m.add_repo_modal_test_config() }),
    );

    const title = await screen.findByText(
      m.add_repo_modal_unknown_sftp_host_key(),
    );
    const alertDialog = title.closest('[role="dialog"]') as HTMLElement;
    expect(
      within(alertDialog).getByText(/%USERPROFILE%\\\.ssh\\known_hosts/),
    ).toBeInTheDocument();
    expect(
      within(alertDialog).queryByText(/Setup SSH Key/),
    ).not.toBeInTheDocument();
  });

  it("syncs SFTP fields when flags are entered before switching URI to sftp: and preserves them on subsequent edits", async () => {
    vi.mocked(backrestService.addRepo).mockResolvedValue(makeConfig());

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    const nameInput = await screen.findByPlaceholderText("repo1");
    await user.type(nameInput, "flags-first");
    await user.type(getPasswordInput(), "secret");

    const flagsGroup = screen.getByTestId("add-repo-flags");
    await user.click(
      within(flagsGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const flagInput = within(flagsGroup).getByTestId("add-repo-flags-input");
    await user.click(flagInput);
    await user.paste(
      `-o sftp.args="-i /my/key -o UserKnownHostsFile=/my/known_hosts"`,
    );

    await user.click(getUriInput());
    await user.paste("sftp:user@host:/repo");

    expect(
      await screen.findByTestId("add-repo-sftp-identity"),
    ).toHaveValue("/my/key");
    expect(screen.getByTestId("add-repo-sftp-known-hosts")).toHaveValue(
      "/my/known_hosts",
    );

    const portInput = within(
      screen.getByTestId("add-repo-sftp-port"),
    ).getByRole("spinbutton");
    await user.click(portInput);
    await user.paste("2222");

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    const submittedRepo = vi.mocked(backrestService.addRepo).mock.calls[0][0]
      .repo!;
    expect(submittedRepo.flags).toEqual([
      `--option=sftp.args='-oBatchMode=yes -i /my/key -p 2222 -oUserKnownHostsFile=/my/known_hosts'`,
    ]);
  });

  it("disables SFTP helper fields and preserves flags untouched when co-located flags share an entry with sftp.args", async () => {
    vi.mocked(backrestService.addRepo).mockResolvedValue(makeConfig());

    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await fillCreateForm(user, {
      id: "multi-flag-sftp",
      uri: "sftp:storagebox:/repo",
      password: "secret",
    });

    const flagsGroup = screen.getByTestId("add-repo-flags");
    await user.click(
      within(flagsGroup).getByRole("button", {
        name: m.add_plan_modal_field_add(),
      }),
    );
    const flagInput = within(flagsGroup).getByTestId("add-repo-flags-input");
    await user.click(flagInput);
    await user.paste(`--no-cache -o sftp.args="-F /config/.ssh/config"`);

    expect(
      await screen.findByTestId("add-repo-sftp-custom-flags-hint"),
    ).toBeInTheDocument();
    expect(screen.getByTestId("add-repo-sftp-identity")).toBeDisabled();
    expect(
      within(screen.getByTestId("add-repo-sftp-port")).getByRole("spinbutton"),
    ).toBeDisabled();
    expect(screen.getByTestId("add-repo-sftp-known-hosts")).toBeDisabled();

    await user.click(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
    );

    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    const submittedRepo = vi.mocked(backrestService.addRepo).mock.calls[0][0]
      .repo!;
    expect(submittedRepo.flags).toEqual([
      `--no-cache -o sftp.args="-F /config/.ssh/config"`,
    ]);
  });

  it("disables Generate Key when SFTP URI lacks a host and enables it once host is present", async () => {
    const { user } = renderWithProviders(<AddRepoModal template={null} />, {
      config: makeConfig(),
    });

    await screen.findByPlaceholderText("repo1");
    await user.click(getUriInput());
    await user.paste("sftp:user@");

    await user.click(
      await screen.findByText(m.add_repo_modal_setup_ssh_key_optional()),
    );
    expect(screen.getByTestId("add-repo-sftp-generate-key")).toBeDisabled();

    await user.click(getUriInput());
    await user.paste("host:/repo");

    await waitFor(() =>
      expect(screen.getByTestId("add-repo-sftp-generate-key")).toBeEnabled(),
    );
  });

  it("renders read-only view mode when configReadOnly is true while preserving JSON preview and close", async () => {
    const template = makeRepo({
      id: "ext-repo",
      uri: "/srv/ext",
      password: "pw",
    });

    const { user } = renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    expect(
      await screen.findByText(m.add_repo_modal_title_view()),
    ).toBeInTheDocument();
    expect(
      screen.getByTestId("external-config-modal-banner"),
    ).toBeInTheDocument();
    expect(screen.queryByTestId("add-repo-submit")).not.toBeInTheDocument();
    expect(screen.queryByTestId("add-repo-test-config")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: m.add_plan_modal_button_delete() }),
    ).not.toBeInTheDocument();

    const nameInput = screen.getByTestId("add-repo-name") as HTMLInputElement;
    expect(nameInput.closest("fieldset")).toBeDisabled();
    expect(getUriInput()).toBeDisabled();

    const previewTrigger = screen.getByRole("button", {
      name: m.add_repo_modal_preview_json(),
    });
    expect(previewTrigger).toBeEnabled();
    await user.click(previewTrigger);
    expect(await screen.findByText(/"id": "ext-repo"/)).toBeInTheDocument();

    const closeButtons = screen.getAllByRole("button", {
      name: m.button_close(),
    });
    expect(closeButtons.length).toBeGreaterThanOrEqual(2);
    for (const btn of closeButtons) {
      expect(btn).toBeEnabled();
    }
  });

  it("displays env and file secret reference hints for URI, password, env vars, and flags", async () => {
    const template = makeRepo({
      id: "secret-repo",
      uri: "s3:https://s3.example.com/${BUCKET_NAME}",
      password: "${file:/run/secrets/repo-password}",
      env: ["B2_ACCOUNT_KEY=${file:/run/secrets/b2-key}"],
      flags: ["--password-file=${CREDS_DIR}/pw"],
    });

    renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    expect(
      await screen.findByTestId("add-repo-uri-secret-hint"),
    ).toHaveTextContent("Env: BUCKET_NAME");
    expect(
      screen.getByTestId("add-repo-password-secret-hint"),
    ).toHaveTextContent(
      "Will be read as a file reference (/run/secrets/repo-password); type $${ for a literal ${",
    );
    expect(
      screen.getByTestId("add-repo-env-secret-hint-0"),
    ).toHaveTextContent("File: /run/secrets/b2-key");
    expect(
      screen.getByTestId("add-repo-flags-secret-hint-0"),
    ).toHaveTextContent("Env: CREDS_DIR");
  });

  it("renders the description field with maxLength and template value", async () => {
    const template = makeRepo({
      id: "described-repo",
      description: "Offsite S3 archive",
    });
    renderWithProviders(<AddRepoModal template={template} />, {
      config: makeConfig({ repos: [template] }),
    });

    const descInput = await screen.findByTestId("add-repo-description");
    expect(descInput).toHaveValue("Offsite S3 archive");
    expect(descInput).toHaveAttribute("maxlength", "1024");
  });

  it("validates SFTP port/quotes, guards setupSftp races, strips flags on Rustic, and handles clipboard errors", async () => {
    let resolveFirst!: (v: any) => void, resolveSecond!: (v: any) => void;
    vi.mocked(backrestService.setupSftp)
      .mockReturnValueOnce(new Promise((r) => { resolveFirst = r; }) as any)
      .mockReturnValueOnce(new Promise((r) => { resolveSecond = r; }) as any);
    const warningSpy = vi.spyOn(alerts, "warning"), errorSpy = vi.spyOn(alerts, "error");
    const user = userEvent.setup({ pointerEventsCheck: 0 });
    renderWithProviders(<AddRepoModal template={null} />, { config: makeConfig(), capabilities: makeCapabilities({ rusticAvailable: true }) });
    await fillCreateForm(user, { id: "sftp-val", uri: "sftp:user@host-a:/repo", password: "secret" });
    const portInput = within(screen.getByTestId("add-repo-sftp-port")).getByRole("spinbutton");
    const idInput = screen.getByTestId("add-repo-sftp-identity");
    const submitBtn = screen.getByTestId("add-repo-submit");
    await user.click(portInput); await user.paste("65536");
    expect(await screen.findByText(m.add_repo_modal_error_sftp_port_invalid())).toBeInTheDocument();
    expect(idInput).toBeEnabled();
    await user.click(submitBtn);
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    expect(backrestService.addRepo).not.toHaveBeenCalled();
    await user.clear(portInput); await user.click(idInput); await user.paste("/o'b/id");
    expect(await screen.findByText(m.add_repo_modal_error_sftp_path_quotes())).toBeInTheDocument();
    errorSpy.mockClear(); await user.click(submitBtn);
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    await user.clear(idInput);
    await user.click(screen.getByText(m.add_repo_modal_setup_ssh_key_optional()));
    await user.click(screen.getByTestId("add-repo-sftp-generate-key"));
    const uriInput = getUriInput();
    await user.clear(uriInput); await user.paste("sftp:user@host-b:/repo");
    resolveFirst(create(SetupSftpResponseSchema, { publicKey: "k1", keyPath: "/stale" }));
    await Promise.resolve();
    expect(screen.getByTestId("add-repo-sftp-identity")).toHaveValue("");
    await user.click(screen.getByTestId("add-repo-sftp-generate-key"));
    await user.click(within(screen.getByTestId("add-repo-sftp-port")).getByRole("spinbutton")); await user.paste("2222");
    resolveSecond(create(SetupSftpResponseSchema, { publicKey: "k2", keyPath: "/ssh/second", error: "scan failed" }));
    await waitFor(() => expect(screen.getByTestId("add-repo-sftp-identity")).toHaveValue("/ssh/second"));
    expect(warningSpy).toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: m.add_repo_modal_preview_json() }));
    expect(await screen.findByText(/--option=sftp\.args='-oBatchMode=yes -i \/ssh\/second -p 2222'/)).toBeInTheDocument();
    const origClipboard = navigator.clipboard;
    Object.defineProperty(navigator, "clipboard", { value: { writeText: vi.fn().mockRejectedValue(new Error("denied")) }, configurable: true });
    try {
      await user.click(screen.getByRole("button", { name: m.settings_modal_copy() }));
      await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    } finally { Object.defineProperty(navigator, "clipboard", { value: origClipboard, configurable: true }); }
    await user.click(screen.getByRole("combobox", { name: m.add_repo_modal_field_engine() }));
    await user.click(await screen.findByRole("option", { name: /Rustic \(Experimental\)/i }));
    expect((await screen.findByText(/"engine": "ENGINE_RUSTIC"/)).textContent).not.toContain("sftp.args");
  });

  it("hides Retention without forgetPolicy, clamps percentages, and rejects leading-whitespace env vars", async () => {
    const legacy = makeRepo({ id: "legacy", uri: "/tmp/l", password: "s", prunePolicy: { maxUnusedPercent: 10 }, checkPolicy: { mode: { case: "readDataSubsetPercent", value: 25 } } });
    vi.mocked(backrestService.addRepo).mockResolvedValue(makeConfig({ repos: [legacy] }));
    const errorSpy = vi.spyOn(alerts, "error");
    const { user } = renderWithProviders(<AddRepoModal template={legacy} />, { config: makeConfig({ repos: [legacy] }) });
    await screen.findByDisplayValue("legacy");
    expect(screen.queryByText(m.add_repo_modal_retention_policy_label())).not.toBeInTheDocument();
    const envGroup = screen.getByTestId("add-repo-env");
    await user.click(within(envGroup).getByRole("button", { name: m.add_plan_modal_field_add() }));
    const envInput = within(envGroup).getByTestId("add-repo-env-input");
    await user.click(envInput); await user.paste(" FOO=bar");
    await user.click(screen.getByTestId("add-repo-submit"));
    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    expect(backrestService.addRepo).not.toHaveBeenCalled();
    await user.clear(envInput); await user.paste("FOO=bar");
    await user.clear(screen.getByRole("spinbutton", { name: m.add_repo_modal_field_max_unused() }));
    const rd = screen.getByRole("spinbutton", { name: m.add_repo_modal_field_read_data() });
    await user.clear(rd); await user.paste("150");
    await user.click(screen.getByTestId("add-repo-submit"));
    await waitFor(() => expect(backrestService.addRepo).toHaveBeenCalled());
    const repo = vi.mocked(backrestService.addRepo).mock.calls[0][0].repo!;
    expect(repo.prunePolicy?.maxUnusedPercent).toBe(0);
    expect(repo.checkPolicy?.mode).toEqual({ case: "readDataSubsetPercent", value: 100 });
  });
});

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
  beforeEach(() => {
    mockBuildCfg.isWindows = false;
    vi.mocked(backrestUIService.pathAutocomplete).mockResolvedValue(
      create(StringListSchema, { values: [] }),
    );
    vi.mocked(backrestService.listSnapshots).mockResolvedValue(
      create(ResticSnapshotListSchema, {}),
    );
  });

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
