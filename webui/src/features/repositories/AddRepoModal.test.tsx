import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { create } from "@bufbuild/protobuf";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { Repo_Engine } from "../../../gen/ts/v1/config_pb";
import { CheckRepoExistsResponseSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import * as m from "../../paraglide/messages";
import {
  Code,
  connectError,
  makeCapabilities,
  makeConfig,
  makeRepo,
} from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import {
  AddRepoModal,
  cryptoRandomPassword,
  getMissingSchemeEnvVarsHint,
  hasLocalPasswordConfig,
  isPendingSaveEligibleError,
} from "./AddRepoModal";
import {
  fillCreateForm,
  findJsonCode,
  getPasswordInput,
  getUriInput,
  mockDefaultRepoModalRpc,
} from "./addRepoModalTestUtils";

describe("AddRepoModal", () => {
  beforeEach(mockDefaultRepoModalRpc);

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
    const jsonPreview = await findJsonCode(/"id": "remote-repo"/);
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

