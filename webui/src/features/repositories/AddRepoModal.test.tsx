import { screen, waitFor } from "@testing-library/react";
import { create } from "@bufbuild/protobuf";
import { beforeEach, describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { AddRepoModal, hasLocalPasswordConfig } from "./AddRepoModal";
import { renderWithProviders } from "../../test/render";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import { makeConfig, makeRepo, connectError, Code } from "../../test/proto";
import { CheckRepoExistsResponseSchema } from "../../../gen/ts/v1/service_pb";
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
    // pathAutocomplete is called by the URIAutocomplete on every keystroke; it
    // must return a thenable StringList or the input handler throws.
    vi.mocked(backrestService.pathAutocomplete).mockResolvedValue(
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

  it("edit mode prefills and disables identity fields and deletes via confirm", async () => {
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

    // Prefilled + disabled identity/connection fields.
    const nameInput = (await screen.findByDisplayValue(
      "existing-repo",
    )) as HTMLInputElement;
    expect(nameInput).toBeDisabled();
    expect(getUriInput()).toHaveValue("/tmp/existing");
    expect(getUriInput()).toBeDisabled();
    expect(getPasswordInput()).toBeDisabled();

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

    // Modal is still mounted and the submit button is interactive again.
    expect(
      screen.getByRole("button", { name: m.add_plan_modal_button_submit() }),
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
});
