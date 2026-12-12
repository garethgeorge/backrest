import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { create } from "@bufbuild/protobuf";
import { describe, expect, it, vi } from "vitest";
import * as m from "../../paraglide/messages";
import { SettingsModal } from "./SettingsModal";
import { renderWithProviders } from "../../test/render";
import {
  makeCapabilities,
  makeConfig,
  makeFirstRunConfig,
  makePlan,
  makeRepo,
  connectError,
  Code,
} from "../../test/proto";
import { backrestService, authenticationService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import { StringValueSchema } from "../../../gen/ts/types/value_pb";
import { Multihost_Permission_Type } from "../../../gen/ts/v1/config_pb";
import { GeneratePairingTokenResponseSchema } from "../../../gen/ts/v1/service_pb";

// The modal renders inside a Portal (TwoPaneModal -> DialogRoot/Portal), so the
// content lives on document.body; `screen` queries reach it. There is no
// getConfig-on-mount call: SettingsModal seeds its form from the injected
// ConfigContext value and only hits backrestService on save / token actions.
// generatePairingToken is only invoked from an explicit button, never on
// render, but default it to resolve harmlessly in case anything triggers it.
const primeDefaults = () => {
  vi.mocked(backrestService.generatePairingToken).mockResolvedValue({} as any);
};

const instancePlaceholder = m.settings_field_instance_id_placeholder();
// This message carries a trailing space; trim so exact text matching works.
const initialSetupTitle = m.settings_initial_setup_title().trim();

const getSaveButton = () =>
  screen.getByRole("button", { name: /save changes/i });

describe("SettingsModal (first-run path)", () => {
  it("renders the initial-setup prompt with an empty, editable instance field", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, { config: makeFirstRunConfig() });

    expect(await screen.findByText(initialSetupTitle)).toBeInTheDocument();
    expect(screen.getByText(m.app_menu_settings())).toBeInTheDocument();
    expect(
      screen.getByText("When enabled, no login is required to access Backrest."),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(
        "When disabled, no login is required to access Backrest.",
      ),
    ).not.toBeInTheDocument();

    const instanceInput = screen.getByPlaceholderText(instancePlaceholder);
    expect(instanceInput).toHaveValue("");
    expect(instanceInput).toBeEnabled();
  });

  it("defaults authentication to enabled on uninitialized backend config even when backend ships auth.disabled=true", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig({ instance: "", auth: { disabled: true, users: [] } }),
    });

    await screen.findByText(initialSetupTitle);
    const disableSwitch = document.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(disableSwitch).toBeTruthy();
    expect(disableSwitch.checked).toBe(false);
  });

  it("preserves auth.disabled=true on an already-initialized instance", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig({ instance: "my-box", auth: { disabled: true, users: [] } }),
    });

    await screen.findByPlaceholderText(instancePlaceholder);
    const disableSwitch = document.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(disableSwitch).toBeTruthy();
    expect(disableSwitch.checked).toBe(true);
  });

  it("keeps Save disabled on a pristine first-run form and never calls setConfig", async () => {
    // NOTE: SettingsModal has no client-side instance-id *format* validation
    // (a bad id like "bad name!" is passed through and rejected server-side).
    // The concrete client-side guard against an accidental empty submit is the
    // dirty-gated Save button, which we assert here.
    primeDefaults();
    renderWithProviders(<SettingsModal />, { config: makeFirstRunConfig() });

    const saveButton = await screen.findByRole("button", {
      name: /save changes/i,
    });
    expect(saveButton).toBeDisabled();
    expect(backrestService.setConfig).not.toHaveBeenCalled();
  });

  it("saves with authentication disabled and does not hash any password", async () => {
    primeDefaults();
    vi.mocked(backrestService.setConfig).mockResolvedValue(
      makeConfig({ instance: "my-instance", auth: { disabled: true } }),
    );

    const { user } = renderWithProviders(<SettingsModal />, {
      config: makeFirstRunConfig(),
    });

    const instanceInput =
      await screen.findByPlaceholderText(instancePlaceholder);
    await user.type(instanceInput, "my-instance");

    // The disable-auth control is a hidden native checkbox rendered by
    // ToggleField; click it directly (the visible label wraps it).
    const disableSwitch = document.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    expect(disableSwitch).toBeTruthy();
    fireEvent.click(disableSwitch);

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => {
      expect(backrestService.setConfig).toHaveBeenCalledWith(
        expect.objectContaining({
          instance: "my-instance",
          auth: expect.objectContaining({ disabled: true }),
        }),
      );
    });
    expect(authenticationService.hashPassword).not.toHaveBeenCalled();
  });

  it("hashes a new user's password and saves the hashed credential", async () => {
    primeDefaults();
    vi.mocked(authenticationService.hashPassword).mockResolvedValue(
      create(StringValueSchema, { value: "hashed-secret" }),
    );
    vi.mocked(backrestService.setConfig).mockResolvedValue(
      makeConfig({ instance: "my-instance" }),
    );

    const { user } = renderWithProviders(<SettingsModal />, {
      config: makeFirstRunConfig(),
    });

    const instanceInput =
      await screen.findByPlaceholderText(instancePlaceholder);
    await user.type(instanceInput, "my-instance");

    await user.click(
      screen.getByRole("button", { name: m.settings_auth_add_user() }),
    );

    const usernameInput = await screen.findByPlaceholderText(
      m.login_username_placeholder(),
    );
    const passwordInput = screen.getByPlaceholderText(
      m.login_password_placeholder(),
    );
    await user.type(usernameInput, "alice");
    await user.type(passwordInput, "plaintext-pw");

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => {
      expect(authenticationService.hashPassword).toHaveBeenCalledWith(
        expect.objectContaining({ value: "plaintext-pw" }),
      );
    });
    expect(backrestService.setConfig).toHaveBeenCalledWith(
      expect.objectContaining({
        instance: "my-instance",
        auth: expect.objectContaining({
          users: expect.arrayContaining([
            expect.objectContaining({
              name: "alice",
              password: expect.objectContaining({
                case: "passwordBcrypt",
                value: "hashed-secret",
              }),
            }),
          ]),
        }),
      }),
    );
  });

  it("shows an error toast and keeps the modal open when setConfig is rejected", async () => {
    primeDefaults();
    const errorSpy = vi.spyOn(alerts, "error");
    vi.mocked(backrestService.setConfig).mockRejectedValue(
      connectError(Code.InvalidArgument, "boom"),
    );

    const { user } = renderWithProviders(<SettingsModal />, {
      config: makeFirstRunConfig(),
    });

    const instanceInput =
      await screen.findByPlaceholderText(instancePlaceholder);
    await user.type(instanceInput, "my-instance");

    const disableSwitch = document.querySelector(
      'input[type="checkbox"]',
    ) as HTMLInputElement;
    fireEvent.click(disableSwitch);

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain("boom");
    // Modal is still mounted: its title remains visible.
    expect(screen.getByText(m.app_menu_settings())).toBeInTheDocument();
  });

  it("renders a configured instance with an immutable instance field", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, { config: makeConfig() });

    const instanceInput =
      await screen.findByPlaceholderText(instancePlaceholder);
    expect(instanceInput).toHaveValue("test-instance");
    expect(instanceInput).toBeDisabled();
    // A configured instance is past first-run: no initial-setup prompt.
    expect(screen.queryByText(initialSetupTitle)).not.toBeInTheDocument();
  });

  it("blocks saving when auth is enabled and no users are configured", async () => {
    primeDefaults();
    const errorSpy = vi.spyOn(alerts, "error");

    const { user } = renderWithProviders(<SettingsModal />, {
      config: makeFirstRunConfig(),
    });

    const instanceInput =
      await screen.findByPlaceholderText(instancePlaceholder);
    await user.type(instanceInput, "my-instance");

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => expect(errorSpy).toHaveBeenCalled());
    const [content] = errorSpy.mock.calls[errorSpy.mock.calls.length - 1];
    expect(String(content)).toContain(
      m.settings_modal_at_least_one_user_must_be_configured_or_authentication_must(),
    );
    expect(backrestService.setConfig).not.toHaveBeenCalled();
  });

  it("discards unsaved user edits without mutating the initial user objects", async () => {
    primeDefaults();
    const { user } = renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        auth: {
          disabled: false,
          users: [{ name: "alice", password: { case: "passwordBcrypt", value: "hash" } }],
        },
      }),
    });

    const passwordInput = await screen.findByPlaceholderText(
      m.login_password_placeholder(),
    );
    await user.clear(passwordInput);
    await user.type(passwordInput, "edited-pw");

    const discardButton = screen.getByRole("button", {
      name: m.two_pane_modal_discard_changes(),
    });
    expect(discardButton).toBeEnabled();
    await user.click(discardButton);

    await waitFor(() => {
      expect(passwordInput).toHaveValue("hash");
    });
    expect(getSaveButton()).toBeDisabled();
  });
});

describe("SettingsModal (pairing token permissions)", () => {
  const newUser = () => userEvent.setup({ pointerEventsCheck: 0 });

  const multihostConfig = () =>
    makeConfig({
      instance: "server-1",
      repos: [
        makeRepo({ id: "shared-nas", guid: "guid-1" }),
        makeRepo({ id: "local-only", guid: "guid-2" }),
      ],
      multihost: {
        identity: { keyid: "server-keyid" },
      },
    });

  it("shows default Push shared repos (*) permission when generating a pairing token", async () => {
    const baseCfg = multihostConfig();
    const tokenString = "server-keyid:secret123#server-1";
    vi.mocked(backrestService.generatePairingToken).mockResolvedValue(
      create(GeneratePairingTokenResponseSchema, { token: tokenString }),
    );
    vi.mocked(backrestService.getConfig).mockResolvedValue(
      makeConfig({
        instance: "server-1",
        repos: baseCfg.repos,
        multihost: {
          identity: { keyid: "server-keyid" },
          pairingTokens: [
            {
              secret: "secret123",
              label: "laptop-1",
              createdAtUnix: 1000n,
              expiresAtUnix: 0n,
              maxUses: 1,
              uses: 0,
              permissions: [
                {
                  type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
                  scopes: ["*"],
                },
              ],
            },
          ],
        },
      }),
    );

    renderWithProviders(<SettingsModal />, {
      config: baseCfg,
      statefulConfig: true,
    });
    const user = newUser();

    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );

    expect(
      screen.getByText(m.settings_modal_pairing_token_permissions_hint()),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("combobox", {
        name: m.settings_peer_permission_type(),
      }),
    ).toHaveTextContent(m.settings_modal_push_shared_repos());
    expect(
      screen.getByRole("combobox", {
        name: m.settings_peer_permission_scopes(),
      }),
    ).toHaveTextContent(m.settings_permission_scope_all());

    const labelInput = screen.getByPlaceholderText(
      m.settings_modal_eg_laptop2({ example: "laptop-2" }),
    );
    await user.type(labelInput, "laptop-1");

    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );

    await waitFor(() =>
      expect(backrestService.generatePairingToken).toHaveBeenCalledWith(
        expect.objectContaining({
          label: "laptop-1",
          ttlSeconds: 3600n,
          maxUses: 1,
          permissions: [
            expect.objectContaining({
              type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
              scopes: ["*"],
            }),
          ],
        }),
      ),
    );

    expect(
      await screen.findByText(`${m.settings_modal_push_shared_repos()} (*)`),
    ).toBeInTheDocument();
    expect(screen.getByDisplayValue(tokenString)).toBeInTheDocument();
  });

  it("allows scoping a pairing token to specific repositories", async () => {
    const baseCfg = multihostConfig();
    vi.mocked(backrestService.generatePairingToken).mockResolvedValue(
      create(GeneratePairingTokenResponseSchema, {
        token: "server-keyid:secret456#server-1",
      }),
    );
    vi.mocked(backrestService.getConfig).mockResolvedValue(baseCfg);

    renderWithProviders(<SettingsModal />, {
      config: baseCfg,
      statefulConfig: true,
    });
    const user = newUser();

    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );

    const scopeTrigger = screen.getByRole("combobox", {
      name: m.settings_peer_permission_scopes(),
    });
    await user.click(scopeTrigger);

    // Deselect "*" and select "shared-nas"
    await user.click(
      await screen.findByRole("option", {
        name: m.settings_permission_scope_all(),
      }),
    );
    await user.click(
      await screen.findByRole("option", { name: "shared-nas" }),
    );

    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );

    await waitFor(() =>
      expect(backrestService.generatePairingToken).toHaveBeenCalledWith(
        expect.objectContaining({
          permissions: [
            expect.objectContaining({
              type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
              scopes: ["repo:shared-nas"],
            }),
          ],
        }),
      ),
    );
  });

  it("allows removing default permissions, re-adding, and resetting on reopen", async () => {
    const baseCfg = multihostConfig();
    vi.mocked(backrestService.generatePairingToken).mockResolvedValue(
      create(GeneratePairingTokenResponseSchema, {
        token: "server-keyid:secret789#server-1",
      }),
    );
    vi.mocked(backrestService.getConfig).mockResolvedValue(baseCfg);

    renderWithProviders(<SettingsModal />, {
      config: baseCfg,
      statefulConfig: true,
    });
    const user = newUser();

    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );

    await user.click(
      screen.getByRole("button", {
        name: m.settings_modal_remove_permission(),
      }),
    );

    expect(
      screen.queryByRole("combobox", {
        name: m.settings_peer_permission_type(),
      }),
    ).not.toBeInTheDocument();

    // Add permission back and remove again to verify Add Permission works in pairing form
    await user.click(
      screen.getByRole("button", { name: m.settings_peer_add_permission() }),
    );
    expect(
      screen.getByRole("combobox", {
        name: m.settings_peer_permission_type(),
      }),
    ).toHaveTextContent(m.settings_modal_push_shared_repos());

    await user.click(
      screen.getByRole("button", {
        name: m.settings_modal_remove_permission(),
      }),
    );

    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );

    await waitFor(() =>
      expect(backrestService.generatePairingToken).toHaveBeenCalledWith(
        expect.objectContaining({
          permissions: [],
        }),
      ),
    );

    // Reopen the generate form: default permission should be restored
    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );
    expect(
      screen.getByRole("combobox", {
        name: m.settings_peer_permission_type(),
      }),
    ).toHaveTextContent(m.settings_modal_push_shared_repos());
  });

  it("displays permissions summary on existing pairing tokens", async () => {
    primeDefaults();
    const cfg = makeConfig({
      instance: "server-1",
      multihost: {
        identity: { keyid: "server-keyid" },
        pairingTokens: [
          {
            secret: "s1",
            label: "scoped-token",
            createdAtUnix: 1000n,
            expiresAtUnix: 0n,
            maxUses: 0,
            uses: 0,
            permissions: [
              {
                type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
                scopes: ["repo:shared-nas"],
              },
            ],
          },
          {
            secret: "s2",
            label: "no-perms-token",
            createdAtUnix: 1000n,
            expiresAtUnix: 0n,
            maxUses: 1,
            uses: 0,
            permissions: [],
          },
        ],
      },
    });

    renderWithProviders(<SettingsModal />, { config: cfg });

    expect(
      await screen.findByText(
        `${m.settings_modal_push_shared_repos()} (repo:shared-nas)`,
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(m.settings_modal_pairing_token_no_permissions()),
    ).toBeInTheDocument();
  });

  it("keeps multiple newly generated pairing tokens independently displayed", async () => {
    const baseCfg = multihostConfig();
    const token1 = "server-keyid:sec-one#server-1";
    const token2 = "server-keyid:sec-two#server-1";

    vi.mocked(backrestService.generatePairingToken)
      .mockResolvedValueOnce(
        create(GeneratePairingTokenResponseSchema, { token: token1 }),
      )
      .mockResolvedValueOnce(
        create(GeneratePairingTokenResponseSchema, { token: token2 }),
      );

    const tokenEntry = (secret: string, label: string) => ({
      secret,
      label,
      createdAtUnix: 1000n,
      expiresAtUnix: 0n,
      maxUses: 1,
      uses: 0,
      permissions: [
        {
          type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
          scopes: ["*"],
        },
      ],
    });

    vi.mocked(backrestService.getConfig)
      .mockResolvedValueOnce(
        makeConfig({
          instance: "server-1",
          repos: baseCfg.repos,
          multihost: {
            identity: { keyid: "server-keyid" },
            pairingTokens: [tokenEntry("sec-one", "first")],
          },
        }),
      )
      .mockResolvedValueOnce(
        makeConfig({
          instance: "server-1",
          repos: baseCfg.repos,
          multihost: {
            identity: { keyid: "server-keyid" },
            pairingTokens: [
              tokenEntry("sec-one", "first"),
              tokenEntry("sec-two", "second"),
            ],
          },
        }),
      );

    renderWithProviders(<SettingsModal />, {
      config: baseCfg,
      statefulConfig: true,
    });
    const user = newUser();

    // Generate first token
    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );
    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );
    expect(await screen.findByDisplayValue(token1)).toBeInTheDocument();

    // Open form again and generate second token
    await user.click(
      screen.getByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );
    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );

    expect(await screen.findByDisplayValue(token2)).toBeInTheDocument();
    expect(screen.getByDisplayValue(token1)).toBeInTheDocument();
  });

  it("preserves existing and newly generated pairing tokens when saving other settings", async () => {
    const baseCfg = multihostConfig();
    const tokenString = "server-keyid:secret999#server-1";
    const generatedTokenEntry = {
      secret: "secret999",
      label: "laptop-save",
      createdAtUnix: 1000n,
      expiresAtUnix: 0n,
      maxUses: 1,
      uses: 0,
      permissions: [
        {
          type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
          scopes: ["*"],
        },
      ],
    };

    vi.mocked(backrestService.generatePairingToken).mockResolvedValue(
      create(GeneratePairingTokenResponseSchema, { token: tokenString }),
    );
    vi.mocked(backrestService.getConfig).mockResolvedValue(
      makeConfig({
        instance: "server-1",
        repos: baseCfg.repos,
        multihost: {
          identity: { keyid: "server-keyid" },
          pairingTokens: [generatedTokenEntry],
        },
      }),
    );
    vi.mocked(backrestService.setConfig).mockImplementation(async (c: any) => c);

    const { setConfig } = renderWithProviders(<SettingsModal />, {
      config: baseCfg,
      statefulConfig: true,
    });
    const user = newUser();

    // Generate a pairing token first in this modal session.
    await user.click(
      await screen.findByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    );
    await user.click(
      screen.getByRole("button", {
        name: new RegExp(`^${m.settings_modal_generate()}$`),
      }),
    );
    expect(await screen.findByDisplayValue(tokenString)).toBeInTheDocument();

    // Add a known host in the same modal session and save.
    await user.click(
      screen.getByRole("button", {
        name: m.settings_peer_add_button({
          itemTypeName: m.settings_multihost_known_host_item(),
        }),
      }),
    );
    await user.type(
      screen.getByPlaceholderText(m.settings_modal_keyidsecretinstanceid()),
      "peer-keyid:peer-sec#peer-host",
    );
    await user.type(
      screen.getByPlaceholderText(
        m.settings_modal_eg_laptop2({ example: "http://server:9898" }),
      ),
      "https://peer-host:9898",
    );
    await user.click(screen.getByRole("button", { name: "Pair" }));

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => expect(backrestService.setConfig).toHaveBeenCalled());
    const savedConfig = vi.mocked(backrestService.setConfig).mock.calls[0][0];
    expect(savedConfig.multihost?.pairingTokens).toHaveLength(1);
    expect(savedConfig.multihost?.pairingTokens?.[0]?.secret).toBe("secret999");
    expect(savedConfig.multihost?.knownHosts).toEqual([
      expect.objectContaining({
        instanceId: "peer-host",
        keyid: "peer-keyid",
      }),
    ]);
    expect(setConfig).toHaveBeenLastCalledWith(
      expect.objectContaining({
        multihost: expect.objectContaining({
          pairingTokens: [expect.objectContaining({ secret: "secret999" })],
        }),
      }),
    );
  });
});

describe("SettingsModal (multihost permissions)", () => {
  const newUser = () => userEvent.setup({ pointerEventsCheck: 0 });

  const makeKnownHostConfig = (
    permissions: Array<{
      type: Multihost_Permission_Type;
      scopes: string[];
    }>,
  ) =>
    makeConfig({
      repos: [
        makeRepo({ id: "repo-alpha", guid: "guid-alpha" }),
        makeRepo({ id: "repo-beta", guid: "guid-beta" }),
      ],
      plans: [
        makePlan({ id: "plan-daily", repo: "repo-alpha" }),
        makePlan({ id: "plan-weekly", repo: "repo-beta" }),
      ],
      multihost: {
        identity: { keyid: "ed25519.local" },
        knownHosts: [
          {
            instanceId: "remote-host",
            keyid: "ed25519.remote",
            instanceUrl: "https://remote.example:9898",
            permissions,
          },
        ],
      },
    });

  it("labels PERMISSION_READ_WRITE_CONFIG and its wildcard scope to reflect both repos and plans", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeKnownHostConfig([
        {
          type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
          scopes: ["*"],
        },
      ]),
    });

    const typeTrigger = await screen.findByRole("combobox", {
      name: m.settings_peer_permission_type(),
    });
    expect(typeTrigger).toHaveTextContent(m.settings_permission_edit_config());
    expect(typeTrigger).not.toHaveTextContent("Edit Repo Configuration");

    const scopeTrigger = screen.getByRole("combobox", {
      name: m.settings_peer_permission_scopes(),
    });
    expect(scopeTrigger).toHaveAttribute(
      "aria-label",
      m.settings_permission_scope_repos_and_plans_placeholder(),
    );
    expect(scopeTrigger).toHaveTextContent(
      m.settings_permission_scope_all_repos_and_plans(),
    );
    expect(
      screen.queryByText(m.settings_permission_repo_only_plans_hint()),
    ).not.toBeInTheDocument();
  });

  it("exposes repo:<id> and plan:<id> scopes and saves selected plan:<id> scopes", async () => {
    primeDefaults();
    const savedConfig = makeKnownHostConfig([
      {
        type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
        scopes: ["plan:plan-daily"],
      },
    ]);
    vi.mocked(backrestService.setConfig).mockResolvedValue(savedConfig);

    renderWithProviders(<SettingsModal />, {
      config: makeKnownHostConfig([
        {
          type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
          scopes: ["*"],
        },
      ]),
    });
    const user = newUser();

    const scopeTrigger = await screen.findByRole("combobox", {
      name: m.settings_peer_permission_scopes(),
    });
    await user.click(scopeTrigger);

    // Wildcard, repo:<id>, and plan:<id> options are all available.
    const allOption = await screen.findByRole("option", {
      name: m.settings_permission_scope_all_repos_and_plans(),
    });
    expect(
      screen.getByRole("option", { name: "repo:repo-alpha" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: "repo:repo-beta" }),
    ).toBeInTheDocument();
    const planDailyOption = screen.getByRole("option", {
      name: "plan:plan-daily",
    });
    expect(
      screen.getByRole("option", { name: "plan:plan-weekly" }),
    ).toBeInTheDocument();

    // Deselect '*' and select 'plan:plan-daily'.
    await user.click(allOption);
    await user.click(planDailyOption);

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => {
      expect(backrestService.setConfig).toHaveBeenCalledWith(
        expect.objectContaining({
          multihost: expect.objectContaining({
            knownHosts: [
              expect.objectContaining({
                permissions: [
                  expect.objectContaining({
                    type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
                    scopes: ["plan:plan-daily"],
                  }),
                ],
              }),
            ],
          }),
        }),
      );
    });
  });

  it("shows a repo-only plans hint when PERMISSION_READ_WRITE_CONFIG only selects repo:<id> scopes and hides it once a plan or * is added", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeKnownHostConfig([
        {
          type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
          scopes: ["repo:repo-alpha"],
        },
      ]),
    });
    const user = newUser();

    expect(
      await screen.findByText(m.settings_permission_repo_only_plans_hint()),
    ).toBeInTheDocument();

    const scopeTrigger = screen.getByRole("combobox", {
      name: m.settings_peer_permission_scopes(),
    });
    await user.click(scopeTrigger);

    // Adding a specific plan scope includes that plan, so the warning clears.
    const planOption = await screen.findByRole("option", {
      name: "plan:plan-daily",
    });
    await user.click(planOption);

    await waitFor(() => {
      expect(
        screen.queryByText(m.settings_permission_repo_only_plans_hint()),
      ).not.toBeInTheDocument();
    });

    // Removing the plan scope restores the repo-only hint.
    await user.click(planOption);
    expect(
      await screen.findByText(m.settings_permission_repo_only_plans_hint()),
    ).toBeInTheDocument();

    // Selecting '*' also includes plans, so the warning clears.
    const allOption = screen.getByRole("option", {
      name: m.settings_permission_scope_all_repos_and_plans(),
    });
    await user.click(allOption);

    await waitFor(() => {
      expect(
        screen.queryByText(m.settings_permission_repo_only_plans_hint()),
      ).not.toBeInTheDocument();
    });
  });

  it("does not show the repo-only plans hint for PERMISSION_READ_OPERATIONS or plan-only scopes", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeKnownHostConfig([
        {
          type: Multihost_Permission_Type.PERMISSION_READ_OPERATIONS,
          scopes: ["repo:repo-alpha"],
        },
        {
          type: Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG,
          scopes: ["plan:plan-daily"],
        },
      ]),
    });

    await screen.findByText(m.app_menu_settings());
    expect(
      screen.queryByText(m.settings_permission_repo_only_plans_hint()),
    ).not.toBeInTheDocument();
  });

  it("keeps repo-only scope labels for PERMISSION_RECEIVE_SHARED_REPOS on authorized clients", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        repos: [makeRepo({ id: "shared-repo", guid: "guid-shared" })],
        plans: [makePlan({ id: "local-plan", repo: "shared-repo" })],
        multihost: {
          identity: { keyid: "ed25519.local" },
          authorizedClients: [
            {
              instanceId: "client-peer",
              keyid: "ed25519.client",
              permissions: [
                {
                  type: Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS,
                  scopes: ["*"],
                },
              ],
            },
          ],
        },
      }),
    });

    const scopeTrigger = await screen.findByRole("combobox", {
      name: m.settings_peer_permission_scopes(),
    });
    expect(scopeTrigger).toHaveAttribute(
      "aria-label",
      m.settings_permission_scope_placeholder(),
    );
    expect(scopeTrigger).toHaveTextContent(m.settings_permission_scope_all());

    const user = newUser();
    await user.click(scopeTrigger);

    expect(
      await screen.findByRole("option", {
        name: m.settings_permission_scope_all(),
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("option", { name: "shared-repo" }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("option", { name: "plan:local-plan" }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.settings_permission_repo_only_plans_hint()),
    ).not.toBeInTheDocument();
  });

  it("shows the repo-only plans hint after switching a repo-scoped permission to Edit Repo & Plan Configuration", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeKnownHostConfig([
        {
          type: Multihost_Permission_Type.PERMISSION_READ_OPERATIONS,
          scopes: ["repo:repo-alpha"],
        },
      ]),
    });
    const user = newUser();

    expect(
      screen.queryByText(m.settings_permission_repo_only_plans_hint()),
    ).not.toBeInTheDocument();

    const typeTrigger = await screen.findByRole("combobox", {
      name: m.settings_peer_permission_type(),
    });
    await user.click(typeTrigger);

    const editConfigOption = await screen.findByRole("option", {
      name: m.settings_permission_edit_config(),
    });
    await user.click(editConfigOption);

    expect(
      await screen.findByText(m.settings_permission_repo_only_plans_hint()),
    ).toBeInTheDocument();
  });

  it("renders read-only notice, disables config fields, hides save/pairing controls, and keeps language selector enabled when configReadOnly is true", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        instance: "decl-inst",
        auth: { disabled: false },
        multihost: { identity: { keyid: "ed25519.local" } },
      }),
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    expect(
      await screen.findByTestId("external-config-modal-banner"),
    ).toBeInTheDocument();
    expect(screen.queryByTestId("settings-submit")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", {
        name: m.settings_modal_generate_pairing_token(),
      }),
    ).not.toBeInTheDocument();
    expect(
      screen.getByText(m.external_config_pairing_disabled()),
    ).toBeInTheDocument();

    const disableAuthSwitch = screen
      .getByTestId("settings-disable-auth")
      .querySelector('input[type="checkbox"]') as HTMLInputElement;
    expect(disableAuthSwitch).toBeDisabled();

    const langTrigger = screen.getByRole("combobox", {
      name: m.settings_field_language(),
    });
    expect(langTrigger).toBeEnabled();
  });

  it("masks AEAD-sealed passwords, preserves them across unrelated saves, and hashes plaintext replacements", async () => {
    primeDefaults();
    vi.mocked(authenticationService.hashPassword).mockResolvedValue(
      create(StringValueSchema, { value: "new-bcrypt-hash" }),
    );
    vi.mocked(backrestService.setConfig).mockResolvedValue(
      makeConfig({
        auth: {
          disabled: false,
          users: [
            {
              name: "alice",
              password: {
                case: "passwordBcrypt",
                value: "backrest:sealed:v1:opaqueToken",
              },
            },
          ],
        },
      }),
    );

    const { user, unmount } = renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        auth: {
          disabled: false,
          users: [
            {
              name: "alice",
              password: {
                case: "passwordBcrypt",
                value: "backrest:sealed:v1:opaqueToken",
              },
            },
          ],
        },
      }),
    });

    const sealedInput = await screen.findByPlaceholderText(
      m.password_input_sealed_placeholder(),
    );
    expect(sealedInput).toHaveValue("");
    expect(
      screen.getByRole("button", { name: m.password_input_show_password() }),
    ).toBeDisabled();

    // Unrelated edit (add second user) must keep alice's sealed token untouched without hashing it.
    await user.click(
      screen.getByRole("button", { name: m.settings_auth_add_user() }),
    );
    const usernameInputs = screen.getAllByPlaceholderText(
      m.login_username_placeholder(),
    );
    await user.type(usernameInputs[1], "bob");
    const newPwInput = screen.getByPlaceholderText(
      m.login_password_placeholder(),
    );
    await user.type(newPwInput, "bob-plaintext");

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await user.click(getSaveButton());

    await waitFor(() => expect(backrestService.setConfig).toHaveBeenCalled());
    expect(authenticationService.hashPassword).toHaveBeenCalledTimes(1);
    expect(authenticationService.hashPassword).toHaveBeenCalledWith(
      expect.objectContaining({ value: "bob-plaintext" }),
    );
    expect(backrestService.setConfig).toHaveBeenCalledWith(
      expect.objectContaining({
        auth: expect.objectContaining({
          users: [
            expect.objectContaining({
              name: "alice",
              password: {
                case: "passwordBcrypt",
                value: "backrest:sealed:v1:opaqueToken",
              },
            }),
            expect.objectContaining({
              name: "bob",
              password: {
                case: "passwordBcrypt",
                value: "new-bcrypt-hash",
              },
            }),
          ],
        }),
      }),
    );

    unmount();
    vi.clearAllMocks();
    primeDefaults();
    vi.mocked(authenticationService.hashPassword).mockResolvedValue(
      create(StringValueSchema, { value: "alice-replaced-hash" }),
    );
    vi.mocked(backrestService.setConfig).mockResolvedValue(makeConfig());

    const secondRender = renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        auth: {
          disabled: false,
          users: [
            {
              name: "alice",
              password: {
                case: "passwordBcrypt",
                value: "backrest:sealed:v1:opaqueToken",
              },
            },
          ],
        },
      }),
    });

    const aliceSealedInput = await screen.findByPlaceholderText(
      m.password_input_sealed_placeholder(),
    );
    await secondRender.user.type(aliceSealedInput, "alice-new-secret");
    expect(
      screen.getByRole("button", { name: m.password_input_show_password() }),
    ).toBeEnabled();

    await waitFor(() => expect(getSaveButton()).toBeEnabled());
    await secondRender.user.click(getSaveButton());

    await waitFor(() =>
      expect(authenticationService.hashPassword).toHaveBeenCalledWith(
        expect.objectContaining({ value: "alice-new-secret" }),
      ),
    );
    expect(backrestService.setConfig).toHaveBeenCalledWith(
      expect.objectContaining({
        auth: expect.objectContaining({
          users: [
            expect.objectContaining({
              name: "alice",
              password: {
                case: "passwordBcrypt",
                value: "alice-replaced-hash",
              },
            }),
          ],
        }),
      }),
    );
  });

  it("displays secret reference hints for unsealed user password references in read-only external config mode", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig({
        auth: {
          disabled: false,
          users: [
            {
              name: "admin",
              password: {
                case: "passwordBcrypt",
                value: "${file:/run/secrets/admin-bcrypt}",
              },
            },
          ],
        },
      }),
      capabilities: makeCapabilities({ configReadOnly: true }),
    });

    expect(
      await screen.findByTestId("settings-user-password-secret-hint-0"),
    ).toHaveTextContent(
      "Will be read as a file reference (/run/secrets/admin-bcrypt); type $${ for a literal ${",
    );
  });

  it("renders a read-only Security section when capabilities.security is provided", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig(),
      capabilities: makeCapabilities({
        security: {
          profile: "hardened",
          allowedCapabilities: ["command_hooks", "notification_hooks", "docker_read"],
          allowedPaths: ["/userdata", "/restore"],
          writablePaths: ["/restore"],
          deniedPaths: ["/userdata/private"],
        },
      }),
    });

    const secSection = await screen.findByTestId("settings-security-section");
    expect(secSection).toBeInTheDocument();
    expect(secSection).toHaveTextContent(m.settings_security_env_note());
    expect(secSection).toHaveTextContent("hardened");
    expect(secSection).toHaveTextContent("command_hooks");
    expect(secSection).toHaveTextContent("docker_read");
    expect(secSection).toHaveTextContent("/userdata");
    expect(secSection).toHaveTextContent("/restore");
    expect(secSection).toHaveTextContent("/userdata/private");
  });

  it("hides the Security section when capabilities.security is absent", async () => {
    primeDefaults();
    renderWithProviders(<SettingsModal />, {
      config: makeConfig(),
      capabilities: makeCapabilities(),
    });

    await screen.findByPlaceholderText(instancePlaceholder);
    expect(
      screen.queryByTestId("settings-security-section"),
    ).not.toBeInTheDocument();
  });
});
