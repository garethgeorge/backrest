import { create } from "@bufbuild/protobuf";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  Hook_Edge,
  Hook_Scope,
  HookSchema,
} from "../../../gen/ts/v1/config_pb";
import {
  CheckRepoExistsResponseSchema,
  SetupSftpResponseSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import * as m from "../../paraglide/messages";
import { makeCapabilities, makeConfig, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";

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

import { AddRepoModal } from "./AddRepoModal";
import {
  fillCreateForm,
  findJsonCode,
  getPasswordInput,
  getUriInput,
  mockDefaultRepoModalRpc,
} from "./addRepoModalTestUtils";
import {
  applySftpConfigToFlags,
  extractSftpFieldsFromFlags,
  hasCustomSftpFlags,
  isSftpFlag,
  parseManagedSftpArgsFlag,
  parseSftpUri,
} from "./sftpFlags";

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
    mockDefaultRepoModalRpc();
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
    expect(await findJsonCode(/"id": "ext-repo"/)).toBeInTheDocument();

    const closeButtons = screen.getAllByRole("button", {
      name: m.button_close(),
    });
    expect(closeButtons.length).toBeGreaterThanOrEqual(2);
    for (const btn of closeButtons) {
      expect(btn).toBeEnabled();
    }
  });

  it("shows hook count badge and allows expanding hooks in read-only mode with disabled fields", async () => {
    const template = makeRepo({
      id: "ext-hook-repo",
      uri: "/tmp/ext-hook-repo",
      password: "pw",
      hooks: [
        create(HookSchema, {
          triggers: [
            { scope: Hook_Scope.TASK_BACKUP, edges: [Hook_Edge.ENTER] },
          ],
          action: {
            case: "actionCommand",
            value: { command: "echo readonly" },
          },
        }),
      ],
    });
    const { user } = renderWithProviders(
      <AddRepoModal template={template} />,
      {
        config: makeConfig({ repos: [template] }),
        capabilities: makeCapabilities({ configReadOnly: true }),
      },
    );

    expect(screen.getByTestId("two-pane-nav-badge-hooks")).toHaveTextContent(
      "1",
    );
    const toggle = screen.getByTestId("hook-row-toggle");
    expect(toggle).toBeEnabled();
    await user.click(toggle);
    expect(screen.getByTestId("hook-command").closest("fieldset")).toBeDisabled();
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
    const jsonCode = await findJsonCode(/"engine": "ENGINE_RUSTIC"/);
    expect(jsonCode.textContent).not.toContain("sftp.args");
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

