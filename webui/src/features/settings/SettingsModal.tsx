import {
  Flex,
  Stack,
  Input,
  createListCollection,
  IconButton,
  Text,
  Box,
  Code,
} from "@chakra-ui/react";
import { useState } from "react";
import { useShowModal } from "../../components/common/ModalManager";
import {
  FiPlus as Plus,
  FiMinus as Minus,
  FiCopy as Copy,
  FiEye,
  FiEyeOff,
  FiSettings,
  FiLock,
  FiGlobe,
  FiShield,
} from "react-icons/fi";
import { formatErrorAlert, alerts } from "../../components/common/Alerts";
import { backrestService, authenticationService } from "../../api/client";
import { clone, create, fromJson, toJson } from "@bufbuild/protobuf";
import {
  AuthSchema,
  ConfigSchema,
  UserSchema,
  MultihostSchema,
  Multihost_PeerSchema,
  Multihost_PermissionSchema,
  Multihost_Permission_Type,
  Multihost_Permission_TypeSchema,
  type Multihost_Permission,
} from "../../../gen/ts/v1/config_pb";
import { GeneratePairingTokenRequestSchema } from "../../../gen/ts/v1/service_pb";
import { useSyncStates } from "../../state/peerStates";
import { PeerStateConnectionStatusIcon } from "../../components/common/SyncStateIcon";
import { isMultihostSyncEnabled } from "../../state/buildcfg";
import * as m from "../../paraglide/messages";
import { Button } from "../../components/ui/button";
import { Field } from "../../components/ui/field";
import { PasswordInput } from "../../components/ui/password-input";
import {
  SelectRoot,
  SelectTrigger,
  SelectContent,
  SelectItem,
  SelectValueText,
} from "../../components/ui/select";
import {
  canMutateConfig,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { useUserPreferences } from "../../lib/userPreferences";
import { isSealedSecret } from "../../lib/secrets";
import {
  ReadOnlyFieldset,
  TwoPaneModal,
  TwoPaneSection,
  type SectionDef,
} from "../../components/common/TwoPaneModal";
import { SectionCard } from "../../components/common/SectionCard";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import { ToggleField } from "../../components/common/ToggleField";
import { getAtPath, setAtPath } from "../../lib/util";

interface PermissionFormItem {
  type: string;
  scopes?: string[];
}

const DEFAULT_PAIRING_TOKEN_PERMISSIONS: PermissionFormItem[] = [
  {
    type: "PERMISSION_RECEIVE_SHARED_REPOS",
    scopes: ["*"],
  },
];

const clonePermissionItems = (
  items: PermissionFormItem[],
): PermissionFormItem[] =>
  items.map((p) => ({
    type: p.type,
    ...(p.scopes !== undefined ? { scopes: [...p.scopes] } : {}),
  }));

const permissionTypeLabel = (type: Multihost_Permission_Type | string): string => {
  switch (type) {
    case Multihost_Permission_Type.PERMISSION_RECEIVE_SHARED_REPOS:
    case "PERMISSION_RECEIVE_SHARED_REPOS":
      return m.settings_modal_push_shared_repos();
    case Multihost_Permission_Type.PERMISSION_READ_OPERATIONS:
    case "PERMISSION_READ_OPERATIONS":
      return m.settings_permission_read_ops();
    case Multihost_Permission_Type.PERMISSION_READ_CONFIG:
    case "PERMISSION_READ_CONFIG":
      return m.settings_permission_read_config();
    case Multihost_Permission_Type.PERMISSION_READ_WRITE_CONFIG:
    case "PERMISSION_READ_WRITE_CONFIG":
      return m.settings_permission_edit_config();
    default:
      return String(type);
  }
};

const formatPermissionsSummary = (
  perms: Multihost_Permission[] | undefined,
): string => {
  if (!perms || perms.length === 0) {
    return m.settings_modal_pairing_token_no_permissions();
  }
  return perms
    .map((perm) => {
      const label = permissionTypeLabel(perm.type);
      if (perm.scopes && perm.scopes.length > 0) {
        return `${label} (${perm.scopes.join(", ")})`;
      }
      return label;
    })
    .join(", ");
};

export const SettingsModal = () => {
  const [config, setConfig] = useConfig();
  const capabilities = useCapabilities();
  const isReadOnly = !canMutateConfig(capabilities);
  const showModal = useShowModal();
  const peerStates = useSyncStates();
  const [confirmLoading, setConfirmLoading] = useState(false);
  const [reloadOnCancel, setReloadOnCancel] = useState(false);

  // Pairing token generation state
  const [showGenerateForm, setShowGenerateForm] = useState(false);
  const [tokenLabel, setTokenLabel] = useState("");
  const [tokenTtl, setTokenTtl] = useState("3600");
  const [tokenMaxUses, setTokenMaxUses] = useState(1);
  const [tokenPermissions, setTokenPermissions] = useState<PermissionFormItem[]>(
    () => clonePermissionItems(DEFAULT_PAIRING_TOKEN_PERMISSIONS),
  );
  const [generatedTokens, setGeneratedTokens] = useState<
    Record<string, string>
  >({});
  const [generateLoading, setGenerateLoading] = useState(false);

  // Local state initialized from config
  const [formData, setFormData] = useState<any>(() => {
    if (!config) return null;
    const isFirstRun = !config.instance && !(config.auth?.users?.length);
    return {
      instance: config.instance || "",
      auth: {
        disabled: isFirstRun ? false : config.auth?.disabled || false,
        users:
          config.auth?.users?.map((u: any) => ({
            ...(toJson(UserSchema, u, { alwaysEmitImplicit: true }) as any),
            isExisting: true,
          })) || [],
      },
      multihost: {
        identity: { keyid: config.multihost?.identity?.keyid || "" },
        knownHosts:
          config.multihost?.knownHosts?.map((peer: any) =>
            toJson(Multihost_PeerSchema, peer, { alwaysEmitImplicit: true }),
          ) || [],
        authorizedClients:
          config.multihost?.authorizedClients?.map((peer: any) =>
            toJson(Multihost_PeerSchema, peer, { alwaysEmitImplicit: true }),
          ) || [],
      },
    };
  });

  const [initialFormData, setInitialFormData] = useState(() =>
    JSON.stringify(formData),
  );
  const dirty = JSON.stringify(formData) !== initialFormData;

  const ttlOptions = createListCollection({
    items: [
      { label: m.settings_modal_15_minutes(), value: "900" },
      { label: m.settings_modal_1_hour(), value: "3600" },
      { label: m.settings_modal_24_hours(), value: "86400" },
      { label: m.settings_modal_7_days(), value: "604800" },
      { label: m.settings_modal_forever(), value: "0" },
    ],
  });

  const handleGenerateToken = async () => {
    setGenerateLoading(true);
    try {
      const resp = await backrestService.generatePairingToken(
        create(GeneratePairingTokenRequestSchema, {
          label: tokenLabel,
          ttlSeconds: BigInt(parseInt(tokenTtl)),
          maxUses: tokenMaxUses,
          permissions: tokenPermissions.map((p) => {
            const enumVal = Multihost_Permission_TypeSchema.values.find(
              (v) => v.name === p.type,
            );
            return create(Multihost_PermissionSchema, {
              type:
                enumVal?.number ??
                Multihost_Permission_Type.PERMISSION_UNKNOWN,
              scopes: p.scopes ?? [],
            });
          }),
        }),
      );
      const freshConfig = await backrestService.getConfig({});
      const tokens = freshConfig.multihost?.pairingTokens || [];
      const colonIdx = resp.token.indexOf(":");
      const hashIdx = resp.token.indexOf("#");
      const parsedSecret =
        colonIdx !== -1 && hashIdx > colonIdx
          ? resp.token.slice(colonIdx + 1, hashIdx)
          : "";
      const matchedToken =
        (parsedSecret && tokens.find((t) => t.secret === parsedSecret)) ||
        tokens[tokens.length - 1];
      const tokenKey =
        matchedToken?.secret || parsedSecret || String(tokens.length - 1);
      if (tokenKey) {
        setGeneratedTokens((prev) => ({ ...prev, [tokenKey]: resp.token }));
      }
      setConfig(freshConfig);
      setShowGenerateForm(false);
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.settings_modal_failed_to_generate_pairing_token()));
    } finally {
      setGenerateLoading(false);
    }
  };

  const handleRemovePairingToken = async (index: number) => {
    if (!config) return;
    try {
      const removedSecret = config.multihost?.pairingTokens?.[index]?.secret;
      const newConfig = clone(ConfigSchema, config);
      if (newConfig.multihost) {
        newConfig.multihost.pairingTokens.splice(index, 1);
      }
      setConfig(await backrestService.setConfig(newConfig));
      if (removedSecret) {
        setGeneratedTokens((prev) => {
          if (!(removedSecret in prev)) return prev;
          const next = { ...prev };
          delete next[removedSecret];
          return next;
        });
      }
      alerts.success(m.settings_modal_pairing_token_removed());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.settings_modal_failed_to_remove_pairing_token()));
    }
  };

  if (!config || !formData) return null;

  const updateField = (path: string[], value: unknown) => {
    setFormData((prev: any) => setAtPath(prev, path, value));
  };

  const getField = (path: string[]) => getAtPath(formData, path);

  const handleOk = async () => {
    setConfirmLoading(true);
    try {
      const workingData = JSON.parse(JSON.stringify(formData));

      if (workingData.auth?.users) {
        for (const user of workingData.auth.users) {
          if (user.needsBcrypt && !isSealedSecret(user.passwordBcrypt)) {
            const hash = await authenticationService.hashPassword({
              value: user.passwordBcrypt,
            });
            user.passwordBcrypt = hash.value;
          }
          delete user.needsBcrypt;
          delete user.isExisting;
        }
      }

      let newConfig = clone(ConfigSchema, config);
      newConfig.auth = fromJson(AuthSchema, workingData.auth, {
        ignoreUnknownFields: false,
      });
      newConfig.multihost = fromJson(MultihostSchema, workingData.multihost, {
        ignoreUnknownFields: false,
      });
      newConfig.multihost.pairingTokens = config.multihost?.pairingTokens
        ? [...config.multihost.pairingTokens]
        : [];
      newConfig.instance = workingData.instance;

      if (!newConfig.auth?.users?.length && !newConfig.auth?.disabled) {
        throw new Error(
          m.settings_modal_at_least_one_user_must_be_configured_or_authentication_must(),
        );
      }

      setConfig(await backrestService.setConfig(newConfig));
      setInitialFormData(JSON.stringify(formData));
      setReloadOnCancel(true);
      alerts.success(m.settings_success_updated());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.settings_error_operation()));
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleCancel = () => {
    showModal(null);
    if (reloadOnCancel) {
      window.location.reload();
    }
  };

  const users = getField(["auth", "users"]) || [];

  const sections: SectionDef[] = [
    { id: "general", label: m.settings_modal_general(), icon: <FiSettings size={14} /> },
    { id: "auth", label: m.settings_modal_authentication(), icon: <FiLock size={14} /> },
    ...(isMultihostSyncEnabled
      ? [
          {
            id: "multihost",
            label: m.settings_modal_multihost(),
            icon: <FiGlobe size={14} />,
          } as SectionDef,
        ]
      : []),
    ...(capabilities?.security
      ? [
          {
            id: "security",
            label: m.settings_modal_security(),
            icon: <FiShield size={14} />,
          } as SectionDef,
        ]
      : []),
  ];

  return (
    <TwoPaneModal
      isOpen={true}
      onClose={handleCancel}
      title={m.app_menu_settings()}
      headerIcon={<FiSettings size={14} />}
      sections={sections}
      dirty={dirty}
      dirtyCount={1}
      onSave={handleOk}
      onDiscard={() => {
        setFormData(JSON.parse(initialFormData));
      }}
      saving={confirmLoading}
      saveTestId="settings-submit"
      readOnly={isReadOnly}
      readOnlyBanner={
        <StatusBanner
          status="info"
          data-testid="external-config-modal-banner"
        >
          {m.external_config_modal_notice()}
        </StatusBanner>
      }
    >
      {/* General Section */}
      <TwoPaneSection id="general">
        <SectionCard
          icon={<FiSettings size={16} />}
          title={m.settings_modal_general()}
          description={m.settings_modal_instance_identity_and_display_preferences()}
        >
          <Stack gap={4}>
            {!isReadOnly &&
              users.length === 0 &&
              !getField(["auth", "disabled"]) && (
                <StatusBanner status="warning">
                  <Stack gap={1}>
                    <strong>{m.settings_initial_setup_title()}</strong>
                    <Text fontSize="sm">
                      {m.settings_initial_setup_message()}
                    </Text>
                    <Text fontSize="xs" fontStyle="italic">
                      {m.settings_initial_setup_hint()}
                    </Text>
                  </Stack>
                </StatusBanner>
              )}

            <Field
              label={m.settings_peer_instance_id()}
              helperText={m.settings_field_instance_id_tooltip()}
              required
            >
              <Input
                data-testid="settings-instance-id"
                value={getField(["instance"])}
                onChange={(e) => updateField(["instance"], e.target.value)}
                disabled={!!config.instance || isReadOnly}
                placeholder={m.settings_field_instance_id_placeholder()}
              />
            </Field>

            <UserSettingsForm />
          </Stack>
        </SectionCard>
      </TwoPaneSection>

      {/* Authentication Section */}
      <TwoPaneSection id="auth">
        <SectionCard
          icon={<FiLock size={16} />}
          title={m.settings_modal_authentication()}
          description={m.settings_modal_user_accounts_and_access_control()}
        >
          <ReadOnlyFieldset disabled={isReadOnly}>
            <Stack gap={4}>
              <ToggleField
                testId="settings-disable-auth"
                checked={getField(["auth", "disabled"]) || false}
                onChange={(v) => updateField(["auth", "disabled"], v)}
                label={m.settings_auth_disable()}
                hint={m.settings_auth_disable_hint()}
                disabled={isReadOnly}
              />

            <Field label={m.settings_auth_users()} required>
              <Stack gap={3} width="full">
                {users.map((user: any, index: number) => (
                  <Flex key={index} gap={2} align="flex-start" width="full">
                    <Input
                      placeholder={m.login_username_placeholder()}
                      value={user.name}
                      onChange={(e) => {
                        const newUsers = users.map((u: any, i: number) =>
                          i === index ? { ...u, name: e.target.value } : u,
                        );
                        updateField(["auth", "users"], newUsers);
                      }}
                      disabled={user.isExisting}
                      flex={1}
                    />
                    <PasswordInput
                      placeholder={m.login_password_placeholder()}
                      value={user.passwordBcrypt}
                      onChange={(e) => {
                        const newUsers = users.map((u: any, i: number) =>
                          i === index
                            ? {
                                ...u,
                                passwordBcrypt: e.target.value,
                                needsBcrypt: true,
                              }
                            : u,
                        );
                        updateField(["auth", "users"], newUsers);
                      }}
                      showSecretRefHint
                      secretRefTestId={`settings-user-password-secret-hint-${index}`}
                      rootProps={{ flex: 1 }}
                    />
                    <IconButton
                      size="sm"
                      variant="ghost"
                      aria-label={m.dynamic_list_remove()}
                      onClick={() => {
                        updateField(
                          ["auth", "users"],
                          users.filter((_: any, i: number) => i !== index),
                        );
                      }}
                    >
                      <Minus />
                    </IconButton>
                  </Flex>
                ))}
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    updateField(
                      ["auth", "users"],
                      [
                        ...users,
                        {
                          name: "",
                          passwordBcrypt: "",
                          needsBcrypt: true,
                          isExisting: false,
                        },
                      ],
                    );
                  }}
                  width="full"
                >
                  <Plus /> {m.settings_auth_add_user()}
                </Button>
              </Stack>
            </Field>
          </Stack>
          </ReadOnlyFieldset>
        </SectionCard>
      </TwoPaneSection>

      {/* Multihost Section */}
      {isMultihostSyncEnabled && (
        <TwoPaneSection id="multihost">
          <SectionCard
            icon={<FiGlobe size={16} />}
            title={m.settings_section_multihost()}
            description={m.settings_modal_peertopeer_synchronisation_between_backrest_instances()}
          >
            <Stack gap={4}>
              <Text fontStyle="italic" fontSize="sm">
                {m.settings_multihost_intro()}
              </Text>
              <Text fontStyle="italic" fontSize="sm" color="red.500">
                {m.settings_multihost_warning()}
              </Text>
              <Text fontSize="sm">
                {m.settings_modal_see_the()}{" "}
                <a
                  href="https://garethgeorge.github.io/backrest/docs/multihost"
                  target="_blank"
                  rel="noopener noreferrer"
                  style={{ textDecoration: "underline" }}
                >
                  {m.settings_modal_multihost_sync_documentation()}
                </a>{" "}
                {m.settings_modal_for_setup_details()}
              </Text>

              <Field
                label={m.settings_multihost_identity()}
                helperText={m.settings_multihost_identity_tooltip()}
              >
                <Flex gap={2} width="full">
                  <Input
                    value={getField(["multihost", "identity", "keyid"])}
                    disabled
                    flex={1}
                  />
                  <IconButton
                    size="sm"
                    variant="outline"
                    onClick={() =>
                      navigator.clipboard.writeText(
                        getField(["multihost", "identity", "keyid"]) || "",
                      )
                    }
                    aria-label={m.settings_modal_copy()}
                  >
                    <Copy />
                  </IconButton>
                </Flex>
              </Field>
            </Stack>
          </SectionCard>

          <SectionCard
            icon={<FiLock size={16} />}
            title={m.settings_modal_pairing_tokens()}
            description={m.settings_modal_tokens_that_can_be_shared_with_other_backrest_instances_to_s()}
          >
            {isReadOnly ? (
              <Text fontSize="sm" color="fg.muted">
                {m.external_config_pairing_disabled()}
              </Text>
            ) : (
            <Stack gap={3} width="full">
              {(config.multihost?.pairingTokens || []).map((token, index) => {
                const tokenKey = token.secret || String(index);
                const generatedTokenString = generatedTokens[tokenKey];
                return (
                  <PairingTokenItem
                    key={token.secret || index}
                    token={token}
                    isNew={generatedTokenString !== undefined}
                    generatedTokenString={generatedTokenString}
                    config={config}
                    onRemove={() => handleRemovePairingToken(index)}
                  />
                );
              })}

              {showGenerateForm && (
                <Box p={4} borderWidth="1px" borderRadius="md">
                  <Stack gap={3}>
                    <Field label={m.settings_modal_label_optional()}>
                      <Input
                        value={tokenLabel}
                        onChange={(e) => setTokenLabel(e.target.value)}
                        placeholder={m.settings_modal_eg_laptop2({ example: "laptop-2" })}
                        width="full"
                      />
                    </Field>
                    <Field label={m.settings_modal_ttl()}>
                      <SelectRoot
                        collection={ttlOptions}
                        value={[tokenTtl]}
                        onValueChange={(e: any) => setTokenTtl(e.value[0])}
                      >
                        {/* @ts-ignore */}
                        <SelectTrigger>
                          {/* @ts-ignore */}
                          <SelectValueText placeholder={m.settings_modal_select_ttl()} />
                        </SelectTrigger>
                        {/* @ts-ignore */}
                        <SelectContent zIndex={2000}>
                          {ttlOptions.items.map((o: any) => (
                            <SelectItem item={o} key={o.value}>
                              {o.label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </SelectRoot>
                    </Field>
                    <Field label={m.settings_modal_max_uses()} helperText={"0 = " + m.settings_modal_0_unlimited()}>
                      <Input
                        type="number"
                        value={tokenMaxUses}
                        onChange={(e) =>
                          setTokenMaxUses(parseInt(e.target.value) || 0)
                        }
                        min={0}
                        width="full"
                      />
                    </Field>
                    <PeerPermissionsTile
                      permissions={tokenPermissions}
                      onUpdate={setTokenPermissions}
                      config={config}
                      peerType="authorizedClient"
                    />
                    <Text fontSize="xs" color="fg.muted">
                      {m.settings_modal_pairing_token_permissions_hint()}
                    </Text>
                    <Flex gap={2}>
                      <Button
                        size="sm"
                        onClick={handleGenerateToken}
                        loading={generateLoading}
                      >
                        {m.settings_modal_generate()}
                      </Button>
                      <Button
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          setShowGenerateForm(false);
                          setTokenPermissions(
                            clonePermissionItems(
                              DEFAULT_PAIRING_TOKEN_PERMISSIONS,
                            ),
                          );
                        }}
                      >
                        {m.button_cancel()}
                      </Button>
                    </Flex>
                  </Stack>
                </Box>
              )}

              {!showGenerateForm && (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    setShowGenerateForm(true);
                    setTokenLabel("");
                    setTokenTtl("3600");
                    setTokenMaxUses(1);
                    setTokenPermissions(
                      clonePermissionItems(DEFAULT_PAIRING_TOKEN_PERMISSIONS),
                    );
                  }}
                  width="full"
                >
                  <Plus /> {m.settings_modal_generate_pairing_token()}
                </Button>
              )}
            </Stack>
            )}
          </SectionCard>

          <SectionCard
            icon={<FiLock size={16} />}
            title={m.settings_multihost_authorized_clients()}
            description={m.settings_multihost_authorized_clients_tooltip()}
          >
            <ReadOnlyFieldset disabled={isReadOnly}>
              <PeerFormList
                items={getField(["multihost", "authorizedClients"]) || []}
                onUpdate={(items: any) =>
                  updateField(["multihost", "authorizedClients"], items)
                }
                peerStates={peerStates}
                config={config}
                showInstanceUrl={false}
                peerType="authorizedClient"
              />
            </ReadOnlyFieldset>
          </SectionCard>

          <SectionCard
            icon={<FiGlobe size={16} />}
            title={m.settings_multihost_known_hosts()}
            description={m.settings_multihost_known_hosts_tooltip()}
          >
            <ReadOnlyFieldset disabled={isReadOnly}>
              <KnownHostsList
                items={getField(["multihost", "knownHosts"]) || []}
                onUpdate={(items: any) =>
                  updateField(["multihost", "knownHosts"], items)
                }
                peerStates={peerStates}
                config={config}
              />
            </ReadOnlyFieldset>
          </SectionCard>
        </TwoPaneSection>
      )}

      {/* Security Section (read-only) */}
      {capabilities?.security && (
        <TwoPaneSection id="security">
          <SectionCard
            icon={<FiShield size={16} />}
            title={m.settings_modal_security()}
            description={m.settings_security_description()}
          >
            <Stack gap={4} data-testid="settings-security-section">
              <StatusBanner status="info">
                {m.settings_security_env_note()}
              </StatusBanner>

              <Field label={m.settings_security_profile()}>
                <Box>
                  <StatusPill size="sm" tone="info">
                    {capabilities.security.profile}
                  </StatusPill>
                </Box>
              </Field>

              <Field label={m.settings_security_capabilities()}>
                {capabilities.security.allowedCapabilities.length > 0 ? (
                  <Flex gap={1.5} wrap="wrap">
                    {capabilities.security.allowedCapabilities.map((cap) => (
                      <StatusPill key={cap} size="xs" tone="mono">
                        {cap}
                      </StatusPill>
                    ))}
                  </Flex>
                ) : (
                  <Text fontSize="sm" color="fg.muted">
                    {m.settings_security_none()}
                  </Text>
                )}
              </Field>

              <Field label={m.settings_security_allowed_paths()}>
                {capabilities.security.allowedPaths.length > 0 ? (
                  <Flex gap={1.5} wrap="wrap">
                    {capabilities.security.allowedPaths.map((p) => (
                      <Code key={p} fontSize="xs">
                        {p}
                      </Code>
                    ))}
                  </Flex>
                ) : (
                  <Text fontSize="sm" color="fg.muted">
                    {m.settings_security_unrestricted()}
                  </Text>
                )}
              </Field>

              <Field label={m.settings_security_writable_paths()}>
                {capabilities.security.writablePaths.length > 0 ? (
                  <Flex gap={1.5} wrap="wrap">
                    {capabilities.security.writablePaths.map((p) => (
                      <Code key={p} fontSize="xs">
                        {p}
                      </Code>
                    ))}
                  </Flex>
                ) : (
                  <Text fontSize="sm" color="fg.muted">
                    {m.settings_security_unrestricted()}
                  </Text>
                )}
              </Field>

              <Field label={m.settings_security_denied_paths()}>
                {capabilities.security.deniedPaths.length > 0 ? (
                  <Flex gap={1.5} wrap="wrap">
                    {capabilities.security.deniedPaths.map((p) => (
                      <Code key={p} fontSize="xs">
                        {p}
                      </Code>
                    ))}
                  </Flex>
                ) : (
                  <Text fontSize="sm" color="fg.muted">
                    {m.settings_security_none()}
                  </Text>
                )}
              </Field>
            </Stack>
          </SectionCard>
        </TwoPaneSection>
      )}
    </TwoPaneModal>
  );
};

// --- Pairing Token Item ---

const PairingTokenItem = ({
  token,
  isNew,
  generatedTokenString,
  config,
  onRemove,
}: {
  token: any;
  isNew: boolean;
  generatedTokenString?: string;
  config: any;
  onRemove: () => void;
}) => {
  const [showToken, setShowToken] = useState(isNew);

  // Build the full token string: <keyid>:<secret>#<instanceid>
  const fullTokenString =
    generatedTokenString ||
    `${config.multihost?.identity?.keyid || ""}:${token.secret || ""}#${config.instance || ""}`;

  const isExpired =
    token.expiresAtUnix > 0n &&
    token.expiresAtUnix < BigInt(Math.floor(Date.now() / 1000));
  const usesText =
    token.maxUses === 0
      ? `${token.uses} uses (unlimited)`
      : `${token.uses}/${token.maxUses} uses`;
  const expiryText =
    token.expiresAtUnix === 0n
      ? "Never expires"
      : isExpired
        ? `Expired ${new Date(Number(token.expiresAtUnix) * 1000).toLocaleString()}`
        : `Expires ${new Date(Number(token.expiresAtUnix) * 1000).toLocaleString()}`;

  const permissionsSummary = formatPermissionsSummary(token.permissions);

  return (
    <Box p={3} borderWidth="1px" borderRadius="md">
      <Flex justify="space-between" align="center" width="full">
        <Stack gap={0}>
          <Text fontSize="sm" fontWeight="medium">
            {token.label || "(no label)"}
          </Text>
          <Text fontSize="xs" color={isExpired ? "fg.error" : "fg.muted"}>
            {expiryText} -- {usesText}
          </Text>
          <Text fontSize="xs" color="fg.muted">
            {permissionsSummary}
          </Text>
        </Stack>
        <Flex gap={1} align="center">
          <IconButton
            size="xs"
            variant="ghost"
            onClick={() => setShowToken(!showToken)}
            aria-label={showToken ? m.settings_modal_hide_token() : m.settings_modal_show_token()}
          >
            {showToken ? <FiEyeOff size={14} /> : <FiEye size={14} />}
          </IconButton>
          <IconButton
            size="xs"
            variant="ghost"
            onClick={onRemove}
            aria-label={m.settings_modal_remove_token()}
          >
            <Minus />
          </IconButton>
        </Flex>
      </Flex>
      {showToken && (
        <Flex gap={2} mt={2} width="full">
          <Input value={fullTokenString} readOnly flex={1} size="sm" />
          <IconButton
            size="sm"
            variant="outline"
            onClick={() => navigator.clipboard.writeText(fullTokenString)}
            aria-label={m.settings_modal_copy_token()}
          >
            <Copy />
          </IconButton>
        </Flex>
      )}
    </Box>
  );
};

// --- Known Hosts List (with integrated pairing) ---

const KnownHostsList = ({ items, onUpdate, peerStates, config }: any) => {
  const [showAddForm, setShowAddForm] = useState(false);
  const [pairToken, setPairToken] = useState("");
  const [pairInstanceUrl, setPairInstanceUrl] = useState("");

  const handleRemove = (index: number) => {
    const next = [...items];
    next.splice(index, 1);
    onUpdate(next);
  };

  const handleItemUpdate = (index: number, val: any) => {
    const next = [...items];
    next[index] = val;
    onUpdate(next);
  };

  const handleAdd = () => {
    try {
      if (!pairToken.trim()) {
        onUpdate([
          ...items,
          {
            instanceId: "",
            keyId: "",
            instanceUrl: pairInstanceUrl,
            permissions: [
              {
                type: "PERMISSION_READ_OPERATIONS",
                scopes: ["*"],
              },
              {
                type: "PERMISSION_RECEIVE_SHARED_REPOS",
              },
            ],
          },
        ]);
        setShowAddForm(false);
        setPairToken("");
        setPairInstanceUrl("");
        return;
      }

      const hashIdx = pairToken.indexOf("#");
      const colonIdx = pairToken.indexOf(":");
      if (hashIdx === -1 || colonIdx === -1 || colonIdx > hashIdx) {
        throw new Error(
          m.settings_modal_invalid_token_format_expected_keyidsecretinstanceid({ expected: "<keyid>:<secret>#<instanceid>" }),
        );
      }
      const keyId = pairToken.substring(0, colonIdx);
      const secret = pairToken.substring(colonIdx + 1, hashIdx);
      const instanceId = pairToken.substring(hashIdx + 1);

      if (!keyId || !secret || !instanceId) {
        throw new Error(m.settings_modal_token_is_missing_required_fields());
      }
      if (!pairInstanceUrl) {
        throw new Error(m.settings_modal_instance_url_is_required());
      }

      onUpdate([
        ...items,
        {
          instanceId,
          keyId,
          instanceUrl: pairInstanceUrl,
          initialPairingSecret: secret,
          permissions: [
            {
              type: "PERMISSION_READ_OPERATIONS",
              scopes: ["*"],
            },
            {
              type: "PERMISSION_RECEIVE_SHARED_REPOS",
            },
          ],
        },
      ]);

      setPairToken("");
      setPairInstanceUrl("");
      setShowAddForm(false);
      alerts.success(m.settings_modal_server_added_to_known_hosts_save_settings_to_apply());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.settings_modal_failed_to_add_known_host()));
    }
  };

  return (
    <Stack gap={4} width="full">
      {items.map((item: any, index: number) => (
        <PeerFormListItem
          key={index}
          item={item}
          onChange={(val: any) => handleItemUpdate(index, val)}
          onRemove={() => handleRemove(index)}
          peerStates={peerStates}
          showInstanceUrl={true}
          config={config}
        />
      ))}

      {showAddForm ? (
        <Box p={4} borderWidth="1px" borderRadius="md">
          <Stack gap={3}>
            <Text fontSize="sm" color="fg.muted">
              {m.settings_modal_paste_a_pairing_token_from_another_backrest_server_or_leave()}
            </Text>
            <Field label={m.settings_modal_pairing_token_optional()}>
              <Input
                value={pairToken}
                onChange={(e) => setPairToken(e.target.value)}
                placeholder={m.settings_modal_keyidsecretinstanceid()}
                width="full"
              />
            </Field>
            <Field label={m.settings_peer_instance_url()} required>
              <Input
                value={pairInstanceUrl}
                onChange={(e) => setPairInstanceUrl(e.target.value)}
                placeholder={m.settings_modal_eg_laptop2({ example: "http://server:9898" })}
                width="full"
              />
            </Field>
            <Flex gap={2}>
              <Button size="sm" onClick={handleAdd}>
                {pairToken.trim() ? "Pair" : "Add"}
              </Button>
              <Button
                size="sm"
                variant="outline"
                onClick={() => {
                  setShowAddForm(false);
                  setPairToken("");
                  setPairInstanceUrl("");
                }}
              >
                {m.button_cancel()}
              </Button>
            </Flex>
          </Stack>
        </Box>
      ) : (
        <Button
          size="sm"
          variant="outline"
          onClick={() => setShowAddForm(true)}
          width="full"
        >
          <Plus />{" "}
          {m.settings_peer_add_button({
            itemTypeName: m.settings_multihost_known_host_item(),
          })}
        </Button>
      )}
    </Stack>
  );
};

// --- Peer Sub-components ---

const PeerFormList = ({
  items,
  onUpdate,
  peerStates,
  config,
  showInstanceUrl,
  peerType,
}: any) => {
  const handleRemove = (index: number) => {
    const next = [...items];
    next.splice(index, 1);
    onUpdate(next);
  };

  const handleItemUpdate = (index: number, val: any) => {
    const next = [...items];
    next[index] = val;
    onUpdate(next);
  };

  return (
    <Stack gap={4} width="full">
      {items.length === 0 && (
        <Text fontSize="sm" color="fg.muted" fontStyle="italic">
          {m.settings_modal_no_trusted_peers_yet_generate_a_pairing_token_above_and_shar()}
        </Text>
      )}
      {items.map((item: any, index: number) => (
        <PeerFormListItem
          key={index}
          item={item}
          onChange={(val: any) => handleItemUpdate(index, val)}
          onRemove={() => handleRemove(index)}
          peerStates={peerStates}
          showInstanceUrl={showInstanceUrl}
          config={config}
          peerType={peerType}
        />
      ))}
    </Stack>
  );
};

const PeerFormListItem = ({
  item,
  onChange,
  onRemove,
  peerStates,
  showInstanceUrl,
  config,
  peerType,
}: any) => {
  const peerState = peerStates.find(
    (state: any) => state.peerKeyid === item.keyId,
  );

  const updateItem = (field: string, val: any) => {
    onChange({ ...item, [field]: val });
  };

  return (
    <Box p={4} borderWidth="1px" borderRadius="md">
      <Stack gap={3}>
        <Flex gap={4} align="center">
          <Field label={m.settings_peer_instance_id()} required flex={1}>
            <Input
              value={item.instanceId}
              onChange={(e) => updateItem("instanceId", e.target.value)}
              placeholder={m.settings_peer_instance_id_placeholder()}
            />
          </Field>
          <Field label={m.settings_peer_key_id()} required flex={1.2}>
            <Input
              value={item.keyId}
              onChange={(e) => updateItem("keyId", e.target.value)}
              placeholder={m.settings_peer_key_id_placeholder()}
            />
          </Field>
          <Flex
            gap={1}
            align="center"
            alignSelf="flex-start"
            mt={1}
            flexShrink={0}
          >
            {peerState && (
              <PeerStateConnectionStatusIcon peerState={peerState} />
            )}
            <IconButton
              size="xs"
              variant="ghost"
              onClick={onRemove}
              aria-label={m.dynamic_list_remove()}
            >
              <Minus />
            </IconButton>
          </Flex>
        </Flex>

        {showInstanceUrl && (
          <Field label={m.settings_peer_instance_url()} required>
            <Input
              value={item.instanceUrl}
              onChange={(e) => updateItem("instanceUrl", e.target.value)}
              placeholder={m.settings_peer_instance_url_placeholder()}
            />
          </Field>
        )}

        <PeerPermissionsTile
          permissions={item.permissions || []}
          onUpdate={(perms: any) => updateItem("permissions", perms)}
          config={config}
          peerType={peerType}
        />
      </Stack>
    </Box>
  );
};

interface ScopeOptionItem {
  label: string;
  value: string;
}

// Shared-repo grants only filter repos pushed from host to client, whereas
// config and operation permissions apply to both repositories and plans.
const buildScopeOptionGroups = (
  permType: string,
  config: any,
  currentScopes: string[],
) => {
  const supportsPlanScopes = permType !== "PERMISSION_RECEIVE_SHARED_REPOS";
  const allOption: ScopeOptionItem = {
    label: supportsPlanScopes
      ? m.settings_permission_scope_all_repos_and_plans()
      : m.settings_permission_scope_all(),
    value: "*",
  };
  const repoItems: ScopeOptionItem[] = (config?.repos || []).map(
    (repo: any) => ({
      label: supportsPlanScopes ? `repo:${repo.id}` : repo.id,
      value: `repo:${repo.id}`,
    }),
  );
  const planItems: ScopeOptionItem[] = supportsPlanScopes
    ? (config?.plans || []).map((plan: any) => ({
        label: `plan:${plan.id}`,
        value: `plan:${plan.id}`,
      }))
    : [];

  const knownValues = new Set<string>([
    allOption.value,
    ...repoItems.map((i) => i.value),
    ...planItems.map((i) => i.value),
  ]);
  const extraItems: ScopeOptionItem[] = [];
  for (const scope of currentScopes) {
    if (!scope || knownValues.has(scope)) continue;
    knownValues.add(scope);
    extraItems.push({ label: scope, value: scope });
  }

  const collection = createListCollection({
    items: [allOption, ...repoItems, ...planItems, ...extraItems],
  });

  return {
    supportsPlanScopes,
    allOption,
    repoItems,
    planItems,
    extraItems,
    collection,
  };
};

const isRepoOnlyConfigScope = (permType: string, scopes: string[]) => {
  if (
    permType !== "PERMISSION_READ_WRITE_CONFIG" &&
    permType !== "PERMISSION_READ_CONFIG"
  ) {
    return false;
  }
  const hasWildcard = scopes.includes("*");
  const hasRepo = scopes.some((s) => s.startsWith("repo:"));
  const hasPlan = scopes.some((s) => s.startsWith("plan:"));
  return hasRepo && !hasWildcard && !hasPlan;
};

const PeerPermissionsTile = ({
  permissions,
  onUpdate,
  config,
  peerType,
}: any) => {
  const isAuthorizedClient = peerType === "authorizedClient";

  // Allowed permission types depend on direction. See proto/v1/config.proto:
  //   - Known host (client → host): READ_OPERATIONS lets us push our ops up,
  //     READ_WRITE_CONFIG lets the host edit our config in scope,
  //     RECEIVE_SHARED_REPOS lets us accept shared repos pushed by the host.
  //   - Authorized client (host → client): only RECEIVE_SHARED_REPOS does
  //     anything host-side today (it gates which shared repos we push and
  //     supports per-repo scopes). The other enum values exist on the proto
  //     but are no-ops on the host, so we don't expose them in the UI.
  // Permission type values must match what toJson produces for enum fields (string names, not numbers).
  const basePermissionTypeItems: { label: string; value: string }[] = isAuthorizedClient
    ? [
        {
          label: m.settings_modal_push_shared_repos(),
          value: "PERMISSION_RECEIVE_SHARED_REPOS",
        },
      ]
    : [
        {
          label: m.settings_permission_edit_config(),
          value: "PERMISSION_READ_WRITE_CONFIG",
        },
        {
          label: m.settings_permission_read_ops(),
          value: "PERMISSION_READ_OPERATIONS",
        },
        {
          label: m.settings_modal_receive_shared_repos(),
          value: "PERMISSION_RECEIVE_SHARED_REPOS",
        },
      ];
  const permissionTypeItems = [...basePermissionTypeItems];
  for (const perm of permissions as PermissionFormItem[]) {
    const val = perm.type?.toString();
    if (val && !permissionTypeItems.some((item) => item.value === val)) {
      permissionTypeItems.push({
        label: permissionTypeLabel(val),
        value: val,
      });
    }
  }
  const permissionTypeOptions = createListCollection({
    items: permissionTypeItems,
  });

  // Hide the scope picker when scopes are meaningless for this direction:
  //   - On a known host, RECEIVE_SHARED_REPOS is evaluated scope-lessly by the
  //     client (we don't pre-know the incoming repo IDs).
  //   - On an authorized client, RECEIVE_SHARED_REPOS supports scopes (the host
  //     filters which shared repos to push), so the selector stays visible.
  const showScopesFor = (permType: string) =>
    permType !== "PERMISSION_RECEIVE_SHARED_REPOS" || isAuthorizedClient;

  const handleAdd = () => {
    const defaultType = isAuthorizedClient
      ? "PERMISSION_RECEIVE_SHARED_REPOS"
      : "PERMISSION_READ_OPERATIONS";
    const next: PermissionFormItem = { type: defaultType };
    if (showScopesFor(defaultType)) {
      next.scopes = ["*"];
    }
    onUpdate([...permissions, next]);
  };

  const handleRemove = (index: number) => {
    const next = [...permissions];
    next.splice(index, 1);
    onUpdate(next);
  };

  const handleUpdate = (index: number, field: string, val: any) => {
    const next = [...permissions];
    const updated: PermissionFormItem = { ...next[index], [field]: val };
    if (field === "type") {
      if (!showScopesFor(val)) {
        delete updated.scopes;
      } else if (!updated.scopes?.length) {
        updated.scopes = ["*"];
      }
    }
    next[index] = updated;
    onUpdate(next);
  };

  return (
    <Stack gap={2}>
      <Text fontWeight="bold" fontSize="sm">
        {m.settings_peer_permissions()}
      </Text>
      {permissions.map((perm: any, index: number) => {
        const currentScopes: string[] = perm.scopes || [];
        const scopeGroups = buildScopeOptionGroups(
          perm.type,
          config,
          currentScopes,
        );
        const showRepoOnlyPlanHint = isRepoOnlyConfigScope(
          perm.type,
          currentScopes,
        );
        return (
          <Box
            key={index}
            p={3}
            borderWidth="1px"
            borderRadius="sm"
            bg="bg.muted"
          >
            <Flex gap={2} align="flex-end">
              <Field label={m.settings_peer_permission_type()} flex={1}>
                <SelectRoot
                  collection={permissionTypeOptions}
                  positioning={{ strategy: "fixed" }}
                  value={[perm.type.toString()]}
                  onValueChange={(e: any) => {
                    if (e.value[0]) {
                      handleUpdate(index, "type", e.value[0]);
                    }
                  }}
                >
                  {/* @ts-ignore */}
                  <SelectTrigger>
                    {/* @ts-ignore */}
                    <SelectValueText
                      placeholder={m.settings_permission_type_placeholder()}
                    />
                  </SelectTrigger>
                  {/* @ts-ignore */}
                  <SelectContent portalled={false} zIndex={2000}>
                    {permissionTypeOptions.items.map((o: any) => (
                      <SelectItem item={o} key={o.value}>
                        {o.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </SelectRoot>
              </Field>

              {showScopesFor(perm.type) && (
                <Field label={m.settings_peer_permission_scopes()} flex={1}>
                  <SelectRoot
                    multiple
                    collection={scopeGroups.collection}
                    positioning={{ strategy: "fixed" }}
                    value={currentScopes}
                    onValueChange={(e: any) =>
                      handleUpdate(index, "scopes", e.value)
                    }
                  >
                    {/* @ts-ignore */}
                    <SelectTrigger>
                      {/* @ts-ignore */}
                      <SelectValueText
                        placeholder={
                          scopeGroups.supportsPlanScopes
                            ? m.settings_permission_scope_repos_and_plans_placeholder()
                            : m.settings_permission_scope_placeholder()
                        }
                      />
                    </SelectTrigger>
                    {/* @ts-ignore */}
                    <SelectContent portalled={false} zIndex={2000}>
                      <SelectItem
                        item={scopeGroups.allOption}
                        key={scopeGroups.allOption.value}
                      >
                        {scopeGroups.allOption.label}
                      </SelectItem>
                      {scopeGroups.supportsPlanScopes ? (
                        <>
                          {scopeGroups.repoItems.length > 0 && (
                            <>
                              <Text
                                fontSize="xs"
                                fontWeight="bold"
                                color="fg.muted"
                                px={2}
                                py={1}
                                mt={1}
                                borderTopWidth="1px"
                                borderColor="border"
                              >
                                {m.app_menu_repos()}
                              </Text>
                              {scopeGroups.repoItems.map((o) => (
                                <SelectItem item={o} key={o.value}>
                                  {o.label}
                                </SelectItem>
                              ))}
                            </>
                          )}
                          {scopeGroups.planItems.length > 0 && (
                            <>
                              <Text
                                fontSize="xs"
                                fontWeight="bold"
                                color="fg.muted"
                                px={2}
                                py={1}
                                mt={1}
                                borderTopWidth="1px"
                                borderColor="border"
                              >
                                {m.app_menu_plans()}
                              </Text>
                              {scopeGroups.planItems.map((o) => (
                                <SelectItem item={o} key={o.value}>
                                  {o.label}
                                </SelectItem>
                              ))}
                            </>
                          )}
                        </>
                      ) : (
                        scopeGroups.repoItems.map((o) => (
                          <SelectItem item={o} key={o.value}>
                            {o.label}
                          </SelectItem>
                        ))
                      )}
                      {scopeGroups.extraItems.map((o) => (
                        <SelectItem item={o} key={o.value}>
                          {o.label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </SelectRoot>
                </Field>
              )}

              <IconButton
                size="sm"
                variant="ghost"
                onClick={() => handleRemove(index)}
                aria-label={m.settings_modal_remove_permission()}
              >
                <Minus size={14} />
              </IconButton>
            </Flex>
            {showRepoOnlyPlanHint && (
              <Text fontSize="xs" color="orange.fg" mt={2}>
                {m.settings_permission_repo_only_plans_hint()}
              </Text>
            )}
          </Box>
        );
      })}
      <Button
        size="xs"
        variant="ghost"
        onClick={handleAdd}
        justifyContent="start"
      >
        <Plus size={14} /> {m.settings_peer_add_permission()}
      </Button>
    </Stack>
  );
};

const languageNames: Record<string, string> = {
  en: "English",
  de: "Deutsch",
  zh: "简体中文",
  "zh-TW": "繁體中文 (台灣)",
  "zh-HK": "繁體中文 (香港)",
  hi: "हिन्दी",
  es: "Español",
  ar: "العربية",
  fr: "Français",
  bn: "বাংলা",
  pt: "Português",
  ru: "Русский",
  id: "Bahasa Indonesia",
  it: "Italiano",
  ja: "日本語",
  ko: "한국어",
  pl: "Polski",
};

const UserSettingsForm = () => {
  const { preferences, updatePreference, availableLanguages } =
    useUserPreferences();

  const languageOptions = createListCollection({
    items: availableLanguages.map((tag: string) => ({
      label: languageNames[tag] || tag,
      value: tag,
    })),
  });

  return (
    <Field label={m.settings_field_language()}>
      <SelectRoot
        collection={languageOptions}
        value={[preferences.language]}
        onValueChange={(e: any) => updatePreference("language", e.value[0])}
      >
        {/* @ts-ignore */}
        <SelectTrigger>
          {/* @ts-ignore */}
          <SelectValueText placeholder={m.settings_modal_select_language()} />
        </SelectTrigger>
        {/* @ts-ignore */}
        <SelectContent zIndex={2000}>
          {languageOptions.items.map((option: any) => (
            <SelectItem item={option} key={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </SelectRoot>
    </Field>
  );
};
