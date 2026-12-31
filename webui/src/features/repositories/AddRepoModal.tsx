import {
  Box,
  Flex,
  Grid,
  Input,
  Stack,
  Text as CText,
} from "@chakra-ui/react";
import { create, fromJson, toJson } from "@bufbuild/protobuf";
import { Code as ConnectCode, ConnectError } from "@connectrpc/connect";
import React, { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";
import {
  FiAlertTriangle,
  FiClock,
  FiLink,
  FiSliders,
  FiTag,
  FiZap,
} from "react-icons/fi";
import {
  CommandPrefix_CPUNiceLevel,
  CommandPrefix_IONiceLevel,
  Repo,
  RepoSchema,
  Repo_Engine,
  Schedule_Clock,
} from "../../../gen/ts/v1/config_pb";
import {
  AddRepoRequestSchema,
  CheckRepoExistsRequestSchema,
  RemoveRepoRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import {
  canMutateConfig,
  isEngineAvailable,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { DynamicList } from "../../components/common/DynamicList";
import { EnumOption, EnumSelector } from "../../components/common/EnumSelector";
import {
  HooksFormList,
  hooksListTooltipText,
} from "../../components/common/HooksFormList";
import {
  hasEmptyEdgeTriggers,
  normalizeLoadedHooks,
} from "../../lib/hookSpec";
import { useShowModal } from "../../components/common/ModalManager";
import { NumberInputField } from "../../components/common/NumberInput";
import { RetentionPolicyView } from "../../components/common/RetentionPolicyView";
import {
  isScheduleEnabled,
  ScheduleDefaultsDaily,
  ScheduleDefaultsInfrequent,
  ScheduleFormItem,
  type ScheduleDefaults,
} from "../../components/common/ScheduleFormItem";
import { SectionCard } from "../../components/common/SectionCard";
import { ConfirmButton } from "../../components/common/SpinButton";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import { ToggleField } from "../../components/common/ToggleField";
import {
  ReadOnlyFieldset,
  TwoPaneModal,
  TwoPaneSection,
  type SectionDef,
} from "../../components/common/TwoPaneModal";
import {
  HighlightedCode,
  HighlightedInput,
} from "../../components/common/HighlightedField";
import { SecretRefHint } from "../../components/common/SecretRefHint";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
  AccordionRoot,
} from "../../components/ui/accordion";
import { Button } from "../../components/ui/button";
import {
  DialogBody,
  DialogCloseTrigger,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogRoot,
  DialogTitle,
} from "../../components/ui/dialog";
import { Field } from "../../components/ui/field";
import { PasswordInput } from "../../components/ui/password-input";
import { clampPercent } from "../../lib/formatting";
import { flagPattern, getAtPath, namePattern, setAtPath } from "../../lib/util";
import * as m from "../../paraglide/messages";
import { isWindows } from "../../state/buildcfg";
import {
  applySftpConfigToFlags,
  extractSftpFieldsFromFlags,
  hasCustomSftpFlags,
  hasUnsupportedSftpQuotes,
  isHostKeyError,
  isValidSftpPort,
  splitShellTokens,
  type SftpFieldsState,
} from "./sftpFlags";
import { SftpConfigSection } from "./SftpConfigSection";

const pruneScheduleDefaults: ScheduleDefaults = {
  ...ScheduleDefaultsInfrequent,
  // Sundays at 03:00
  cron: "0 3 * * 0",
};

const checkScheduleDefaults: ScheduleDefaults = ScheduleDefaultsInfrequent;

const forgetScheduleDefaults: ScheduleDefaults = {
  ...ScheduleDefaultsDaily,
  // Daily at 02:00 when opted in
  cron: "0 2 * * *",
  clock: Schedule_Clock.LAST_RUN_TIME,
};

const repoDefaults = create(RepoSchema, {
  prunePolicy: {
    maxUnusedPercent: 10,
    schedule: {
      schedule: {
        case: "cron",
        value: pruneScheduleDefaults.cron,
      },
      clock: pruneScheduleDefaults.clock,
    },
  },
  checkPolicy: {
    schedule: {
      schedule: {
        case: "cron",
        value: checkScheduleDefaults.cron,
      },
      clock: checkScheduleDefaults.clock,
    },
  },
  // ForgetPolicy defaults to a disabled schedule. Per-plan retention
  // policies handle the common case; the repo-level forget is opt-in.
  // We still seed a clock and a reasonable retention so the UI doesn't
  // start with empty/zero fields when the user enables it.
  forgetPolicy: {
    schedule: {
      schedule: {
        case: "disabled",
        value: true,
      },
      clock: forgetScheduleDefaults.clock,
    },
    retention: {
      policy: {
        case: "policyTimeBucketed",
        value: {
          hourly: 24,
          daily: 30,
          monthly: 12,
        },
      },
    },
  },
  commandPrefix: {
    ioNice: CommandPrefix_IONiceLevel.IO_DEFAULT,
    cpuNice: CommandPrefix_CPUNiceLevel.CPU_DEFAULT,
  },
});

const NON_PENDING_ERROR_CODES = new Set<ConnectCode>([
  ConnectCode.InvalidArgument,
  ConnectCode.FailedPrecondition,
  ConnectCode.Unavailable,
  ConnectCode.Unauthenticated,
  ConnectCode.PermissionDenied,
  ConnectCode.Canceled,
]);

export const isPendingSaveEligibleError = (err: unknown): boolean =>
  err instanceof ConnectError && !NON_PENDING_ERROR_CODES.has(err.code);

const buildInitialRepoFormData = (template: Repo | null) => {
  const data = toJson(RepoSchema, template ?? repoDefaults, {
    alwaysEmitImplicit: true,
  }) as any;
  data.hooks = normalizeLoadedHooks(data.hooks);
  return data;
};

export const AddRepoModal = ({
  template,
  onSaveOverride,
}: {
  template: Repo | null;
  onSaveOverride?: (repo: Repo) => Promise<void>;
}) => {
  const [confirmLoading, setConfirmLoading] = useState(false);
  const [initError, setInitError] = useState<string | null>(null);
  const showModal = useShowModal();
  const navigate = useNavigate();
  const [config, setConfig] = useConfig();
  const capabilities = useCapabilities();
  const rusticAvailable = isEngineAvailable(capabilities, Repo_Engine.RUSTIC);
  const isRemoteOrigin = !!template?.originInstanceId;
  const isExternalReadOnly = !onSaveOverride && !canMutateConfig(capabilities);
  const isReadOnly = isRemoteOrigin || isExternalReadOnly;
  const isPendingRepo = !!template && template.guid === "";
  const canEditCreationFields = !template || isPendingRepo;

  const [formData, setFormData] = useState<any>(() =>
    buildInitialRepoFormData(template),
  );
  const isRustic = isRusticForm(formData);
  const showEngineSelector = rusticAvailable || isRustic;

  const [sftpIdentityFile, setSftpIdentityFile] = useState("");
  const [sftpPort, setSftpPort] = useState<number | null>(null);
  const [sftpKnownHostsPath, setSftpKnownHostsPath] = useState("");
  const [hostKeyDialogOpen, setHostKeyDialogOpen] = useState(false);

  const syncSftpStateFromFlags = (flags: string[]) => {
    const extracted = extractSftpFieldsFromFlags(flags);
    setSftpIdentityFile(extracted.identityFile);
    setSftpPort(extracted.port);
    setSftpKnownHostsPath(extracted.knownHostsPath);
  };

  const isSftpUri = !isRustic && !!getAtPath(formData, ["uri"])?.startsWith("sftp:");
  const prevIsSftpRef = useRef(isSftpUri);

  useEffect(() => {
    setInitError(null);
    setFormData(buildInitialRepoFormData(template));

    const templateIsRustic = template?.engine === Repo_Engine.RUSTIC;
    const templateIsSftp = !templateIsRustic && !!template?.uri?.startsWith("sftp:");
    prevIsSftpRef.current = templateIsSftp;
    if (templateIsSftp) {
      syncSftpStateFromFlags(template!.flags || []);
    } else {
      setSftpIdentityFile("");
      setSftpPort(null);
      setSftpKnownHostsPath("");
    }
  }, [template]);

  useEffect(() => {
    const wasSftp = prevIsSftpRef.current;
    prevIsSftpRef.current = isSftpUri;
    if (!wasSftp && isSftpUri) {
      syncSftpStateFromFlags((getAtPath(formData, ["flags"]) as string[]) || []);
    }
  }, [isSftpUri]);

  const updateField = (path: string[], value: unknown) => {
    setInitError(null);
    setFormData((prev: any) => setAtPath(prev, path, value));
  };

  const getField = (path: string[]) => getAtPath(formData, path);

  const handleEngineChange = (val: string) => {
    setInitError(null);
    setFormData((prev: any) => {
      let next = setAtPath(prev, ["engine"], val);
      if (val === "ENGINE_RUSTIC") {
        next = setAtPath(next, ["autoUnlock"], false);
        next = setAtPath(next, ["flags"], applySftpConfigToFlags(next.flags || [], { identityFile: "", port: null, knownHostsPath: "" }));
      }
      return next;
    });
    if (val === "ENGINE_RUSTIC") {
      setSftpIdentityFile("");
      setSftpPort(null);
      setSftpKnownHostsPath("");
    }
  };

  const handleUpdateSftpConfig = (updates: Partial<SftpFieldsState>) => {
    setInitError(null);
    if (updates.identityFile !== undefined) setSftpIdentityFile(updates.identityFile);
    if (updates.port !== undefined) setSftpPort(updates.port);
    if (updates.knownHostsPath !== undefined) setSftpKnownHostsPath(updates.knownHostsPath);
    setFormData((prev: any) => {
      if (isRusticForm(prev) || !prev?.uri?.startsWith("sftp:")) return prev;
      const flags = prev.flags || [];
      const base = extractSftpFieldsFromFlags(flags);
      const merged: SftpFieldsState = {
        identityFile: updates.identityFile ?? base.identityFile,
        port: updates.port !== undefined ? updates.port : base.port,
        knownHostsPath: updates.knownHostsPath ?? base.knownHostsPath,
      };
      return setAtPath(prev, ["flags"], applySftpConfigToFlags(flags, merged));
    });
  };

  if (!config) return null;

  const hasCustomSftp = hasCustomSftpFlags(
    (getField(["flags"]) as string[]) || [],
  );

  const renderHostKeyUntrustedContent = () => {
    let guidance: string;
    if (isWindows) {
      guidance = m.add_repo_modal_to_proceed_known_hosts_windows();
    } else if (!sftpIdentityFile && !hasCustomSftp) {
      guidance =
        m.add_repo_modal_to_proceed_manually_add_the_correct_host_key_to_your_known_h();
    } else {
      guidance = m.add_repo_modal_to_proceed_known_hosts_manual_unix();
    }
    return (
      <>
        {m.add_repo_modal_the_host_key_for_this_sftp_server_is_not_known_or_does_not_m()}
        <br />
        <br />
        {guidance}
      </>
    );
  };

  const validateLocal = () => {
    const id = getField(["id"]);
    if (!id?.trim()) {
      throw new Error(m.add_repo_modal_error_repo_name_required());
    }
    if (!namePattern.test(id)) {
      throw new Error(m.settings_auth_name_pattern());
    }
    if (!template && config.repos.find((r) => r.id === id)) {
      throw new Error(m.add_repo_modal_error_repo_exists());
    }

    const uri = getField(["uri"]);
    if (!uri?.trim()) {
      throw new Error(m.add_repo_modal_error_uri_required());
    }

    const env = getField(["env"]);
    if (env && env.some((e: string) => !/^[^\s=]+=[\s\S]*$/.test(e))) {
      throw new Error(m.add_repo_modal_error_env_format());
    }

    const flags = getField(["flags"]);
    if (flags && flags.some((f: string) => !flagPattern.test(f.trim()))) {
      throw new Error(m.add_repo_modal_error_flag_format());
    }

    if (isSftpUri && !hasCustomSftp) {
      if (sftpPort != null && !isValidSftpPort(sftpPort)) {
        throw new Error(m.add_repo_modal_error_sftp_port_invalid());
      }
      if (hasUnsupportedSftpQuotes(sftpIdentityFile) || hasUnsupportedSftpQuotes(sftpKnownHostsPath)) {
        throw new Error(m.add_repo_modal_error_sftp_path_quotes());
      }
    }
    if (hasEmptyEdgeTriggers(getField(["hooks"]), capabilities)) {
      throw new Error(m.hooks_trigger_edges_required());
    }
  };

  const handleDestroy = async () => {
    setConfirmLoading(true);
    try {
      setConfig(
        await backrestService.removeRepo(
          create(RemoveRepoRequestSchema, { repoId: template!.id }),
        ),
      );
      showModal(null);
      alerts.success(
        m.add_repo_modal_success_deleted({
          id: template!.id!,
          uri: template!.uri,
        }),
      );
    } catch (e: any) {
      alerts.error(
        formatErrorAlert(e, m.add_plan_modal_error_destroy_prefix()),
      );
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleOk = async () => {
    setConfirmLoading(true);
    setInitError(null);
    try {
      validateLocal();

      const repo = fromJson(RepoSchema, formData, {
        ignoreUnknownFields: true,
      });

      if (onSaveOverride) {
        await onSaveOverride(repo);
        showModal(null);
        alerts.success(m.add_repo_modal_success_updated({ uri: repo.uri }));
        return;
      }

      const req = create(AddRepoRequestSchema, { repo });
      setConfig(await backrestService.addRepo(req));
      showModal(null);
      alerts.success(
        template !== null
          ? m.add_repo_modal_success_updated({ uri: repo.uri })
          : m.add_repo_modal_success_added({ uri: repo.uri }),
      );

      try {
        await backrestService.listSnapshots({ repoId: repo.id });
      } catch (e: any) {
        alerts.error(
          formatErrorAlert(e, m.add_repo_modal_error_list_snapshots()),
        );
      }
    } catch (e: any) {
      if (isHostKeyError(e?.message)) {
        setHostKeyDialogOpen(true);
      } else {
        alerts.error(formatErrorAlert(e, m.settings_error_operation()));
      }
      if (
        !onSaveOverride &&
        canEditCreationFields &&
        isPendingSaveEligibleError(e)
      ) {
        setInitError(
          e instanceof ConnectError
            ? e.rawMessage || e.message
            : String(e?.message || e),
        );
      }
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleSavePending = async () => {
    setConfirmLoading(true);
    try {
      validateLocal();
      const repo = fromJson(RepoSchema, formData, {
        ignoreUnknownFields: true,
      });
      const req = create(AddRepoRequestSchema, { repo, skipInit: true });
      setConfig(await backrestService.addRepo(req));
      showModal(null);
      alerts.success(m.add_repo_modal_success_saved_pending({ id: repo.id }));
      navigate(`/repo/${encodeURIComponent(repo.id)}`);
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.settings_error_operation()));
      if (!isPendingSaveEligibleError(e)) {
        setInitError(null);
      }
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleTest = async () => {
    setConfirmLoading(true);
    try {
      validateLocal();
      const repo = fromJson(RepoSchema, formData, {
        ignoreUnknownFields: true,
      });
      const req = create(CheckRepoExistsRequestSchema, { repo });

      const response = await backrestService.checkRepoExists(req);

      if (response.hostKeyUntrusted || isHostKeyError(response.error)) {
        setHostKeyDialogOpen(true);
        return;
      }

      if (response.error) {
        throw new Error(response.error);
      }

      if (response.exists) {
        setInitError(null);
        alerts.success(
          m.add_repo_modal_test_success_existing({ uri: repo.uri }),
        );
      } else if (template && !isPendingRepo && repo.uri !== template.uri) {
        alerts.error(
          m.add_repo_modal_test_error_not_found_on_edit({ uri: repo.uri }),
        );
      } else {
        setInitError(null);
        alerts.success(m.add_repo_modal_test_success_new({ uri: repo.uri }));
      }
    } catch (e: any) {
      if (isHostKeyError(e?.message)) {
        setHostKeyDialogOpen(true);
      } else {
        alerts.error(formatErrorAlert(e, m.add_repo_modal_test_error()));
      }
    } finally {
      setConfirmLoading(false);
    }
  };

  const ioNiceOptions: EnumOption<string>[] = [
    {
      label: "IO_BEST_EFFORT_LOW",
      value: "IO_BEST_EFFORT_LOW",
      description: m.add_repo_modal_field_io_priority_low(),
    },
    {
      label: "IO_BEST_EFFORT_HIGH",
      value: "IO_BEST_EFFORT_HIGH",
      description: m.add_repo_modal_field_io_priority_high(),
    },
    {
      label: "IO_IDLE",
      value: "IO_IDLE",
      description: m.add_repo_modal_field_io_priority_idle(),
    },
    {
      label: "IO_DEFAULT",
      value: "IO_DEFAULT",
      description: m.add_repo_modal_default_system_priority(),
    },
  ];

  const cpuNiceOptions: EnumOption<string>[] = [
    {
      label: "CPU_DEFAULT",
      value: "CPU_DEFAULT",
      description: m.add_repo_modal_field_cpu_priority_default(),
    },
    {
      label: "CPU_HIGH",
      value: "CPU_HIGH",
      description: m.add_repo_modal_field_cpu_priority_high(),
    },
    {
      label: "CPU_LOW",
      value: "CPU_LOW",
      description: m.add_repo_modal_field_cpu_priority_low(),
    },
  ];

  const engineOptions: EnumOption<string>[] = [
    {
      label: "Restic",
      value: "ENGINE_RESTIC",
      description: m.add_repo_modal_engine_restic_desc(),
    },
    {
      label: m.add_repo_modal_engine_rustic_label(),
      value: "ENGINE_RUSTIC",
      description: m.add_repo_modal_engine_rustic_desc(),
    },
  ];

  const repoHookCount = (getField(["hooks"]) as unknown[] | undefined)?.length ?? 0;

  const sections: SectionDef[] = [
    { id: "identity", label: m.add_repo_modal_identity(), icon: <FiTag size={14} /> },
    { id: "connection", label: m.add_repo_modal_connection(), icon: <FiLink size={14} /> },
    { id: "scheduling", label: m.add_repo_modal_scheduling(), icon: <FiClock size={14} /> },
    {
      id: "hooks",
      label: m.add_repo_modal_hooks(),
      icon: <FiZap size={14} />,
      badge:
        repoHookCount > 0 ? (
          <StatusPill size="xs" tone="neutral">
            {repoHookCount}
          </StatusPill>
        ) : undefined,
    },
    { id: "advanced", label: m.add_plan_modal_advanced(), icon: <FiSliders size={14} /> },
  ];

  return (
    <>
      <DialogRoot
        open={hostKeyDialogOpen}
        onOpenChange={(e) => setHostKeyDialogOpen(e.open)}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{m.add_repo_modal_unknown_sftp_host_key()}</DialogTitle>
          </DialogHeader>
          <DialogBody>{renderHostKeyUntrustedContent()}</DialogBody>
          <DialogFooter>
            <Button size="sm" onClick={() => setHostKeyDialogOpen(false)}>
              {m.button_close()}
            </Button>
          </DialogFooter>
          <DialogCloseTrigger aria-label={m.button_close()} />
        </DialogContent>
      </DialogRoot>

      <TwoPaneModal
        isOpen={true}
        onClose={() => showModal(null)}
        title={
          template
            ? isExternalReadOnly
              ? m.add_repo_modal_title_view()
              : isRustic
                ? m.add_repo_modal_title_edit_rustic()
                : m.add_repo_modal_title_edit()
            : isRustic
              ? m.add_repo_modal_title_add_rustic()
              : m.add_repo_modal_title_add()
        }
        headerIcon={<FiTag size={14} />}
        sections={sections}
        footerMode="submit"
        leftActions={
          template && !isExternalReadOnly ? (
            <ConfirmButton
              danger
              variant="outline"
              size="sm"
              onClickAsync={handleDestroy}
              confirmTitle={m.add_plan_modal_button_confirm_delete()}
            >
              {m.add_plan_modal_button_delete()}
            </ConfirmButton>
          ) : undefined
        }
        extraActions={
          <Button
            variant="outline"
            size="sm"
            loading={confirmLoading}
            onClick={handleTest}
            data-testid="add-repo-test-config"
          >
            {m.add_repo_modal_test_config()}
          </Button>
        }
        onSubmit={initError ? handleSavePending : handleOk}
        submitLabel={
          initError
            ? m.add_repo_modal_save_pending()
            : m.add_plan_modal_button_submit()
        }
        submitColorPalette={initError ? "orange" : undefined}
        submitIcon={initError ? <FiAlertTriangle /> : undefined}
        submitTitle={initError ?? undefined}
        submitting={confirmLoading}
        readOnly={isReadOnly}
        readOnlyBanner={
          isRemoteOrigin ? (
            <StatusBanner status="info">
              <CText>
                {m.add_repo_modal_this_repository_is_managed_by_remote_instance()}{" "}
                <strong>{template?.originInstanceId}</strong>{" "}
                {m.add_repo_modal_and_cannot_be_edited_you_may_delete_it_to_remove_the_local_c()}
              </CText>
            </StatusBanner>
          ) : (
            <StatusBanner
              status="info"
              data-testid="external-config-modal-banner"
            >
              <CText>{m.external_config_modal_notice()}</CText>
            </StatusBanner>
          )
        }
        submitTestId="add-repo-submit"
      >
        <ReadOnlyFieldset disabled={isReadOnly}>
          {/* Identity Section */}
          <TwoPaneSection id="identity">
            <SectionCard
              icon={<FiTag size={16} />}
              title={m.add_repo_modal_identity()}
              description={m.add_repo_modal_display_name_identifiers_and_unlock_behaviour()}
            >
              <Stack gap={4}>
                <Field
                  label={m.add_repo_modal_field_repo_name()}
                  helperText={
                    !template
                      ? m.add_repo_modal_field_repo_name_tooltip()
                      : undefined
                  }
                  required
                  invalid={
                    !!getField(["id"]) &&
                    (!namePattern.test(getField(["id"])) ||
                      (!template &&
                        !!config.repos.find((r) => r.id === getField(["id"]))))
                  }
                  errorText={
                    !!getField(["id"]) && !namePattern.test(getField(["id"]))
                      ? m.settings_auth_name_pattern()
                      : m.add_repo_modal_error_repo_exists()
                  }
                >
                  <Input
                    size="sm"
                    data-testid="add-repo-name"
                    value={getField(["id"])}
                    onChange={(e: React.ChangeEvent<HTMLInputElement>) =>
                      updateField(["id"], e.target.value)
                    }
                    disabled={!!template}
                    placeholder={"repo" + ((config?.repos?.length || 0) + 1)}
                  />
                </Field>

                {showEngineSelector && (
                  <Field
                    label={m.add_repo_modal_field_engine()}
                    helperText={
                      canEditCreationFields
                        ? m.add_repo_modal_field_engine_tooltip()
                        : undefined
                    }
                  >
                    <Box data-testid="add-repo-engine" width="full">
                      <EnumSelector
                        ariaLabel={m.add_repo_modal_field_engine()}
                        options={engineOptions}
                        value={isRustic ? "ENGINE_RUSTIC" : "ENGINE_RESTIC"}
                        disabled={!canEditCreationFields || isReadOnly}
                        portalled={false}
                        onChange={(val) => handleEngineChange(val as string)}
                      />
                    </Box>
                  </Field>
                )}

                {isRustic && (
                  <StatusBanner
                    status="warning"
                    icon={<FiAlertTriangle />}
                    data-testid="add-repo-rustic-experimental-warning"
                  >
                    <CText>{m.add_repo_modal_warning_rustic_experimental()}</CText>
                  </StatusBanner>
                )}

                {isRustic && !rusticAvailable && (
                  <StatusBanner
                    status="warning"
                    icon={<FiAlertTriangle />}
                    data-testid="add-repo-rustic-unavailable"
                  >
                    <CText>{m.add_repo_modal_warning_rustic_unavailable()}</CText>
                  </StatusBanner>
                )}

                {!isRustic && (
                  <ToggleField
                    checked={getField(["autoUnlock"]) || false}
                    onChange={(v) => updateField(["autoUnlock"], v)}
                    label={m.add_repo_modal_field_auto_unlock()}
                    hint={m.add_repo_modal_field_auto_unlock_tooltip()}
                    disabled={isReadOnly}
                  />
                )}

                <ToggleField
                  checked={getField(["shared"]) || false}
                  onChange={(v) => updateField(["shared"], v)}
                  label={m.add_repo_modal_shared()}
                  hint={m.add_repo_modal_shared_hint()}
                  disabled={isReadOnly}
                />
                {getField(["shared"]) && (
                  <StatusBanner status="warning">
                    <CText>{m.add_repo_modal_shared_forget_hint()}</CText>
                  </StatusBanner>
                )}
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* Connection Section */}
          <TwoPaneSection id="connection">
            <SectionCard
              icon={<FiLink size={16} />}
              title={m.add_repo_modal_connection()}
              description={m.add_repo_modal_where_the_repo_lives_and_how_backrest_authenticates()}
            >
              <Stack gap={4}>
                <Field
                  label={m.add_repo_modal_field_uri()}
                  helperText={
                    <>
                      {m.add_repo_modal_field_uri_tooltip_title()}
                      {isRustic ? (
                        <Box as="ul" ml={4} mt={1}>
                          <li>{m.add_repo_modal_field_uri_tooltip_rustic_local()}</li>
                          <li>{m.add_repo_modal_field_uri_tooltip_rustic_opendal()}</li>
                          <li>{m.add_repo_modal_field_uri_tooltip_rustic_rclone()}</li>
                          <li>{m.add_repo_modal_field_uri_tooltip_rustic_rest()}</li>
                          <li>
                            {m.add_repo_modal_guide_text_p1()}{" "}
                            <a
                              href="https://rustic.cli.rs/docs/commands/config/backends.html"
                              target="_blank"
                              style={{ textDecoration: "underline" }}
                            >
                              {m.add_repo_modal_field_uri_tooltip_rustic_docs()}
                            </a>{" "}
                            {m.add_repo_modal_field_uri_tooltip_info()}
                          </li>
                        </Box>
                      ) : (
                        <Box as="ul" ml={4} mt={1}>
                          <li>{m.add_repo_modal_field_uri_tooltip_local()}</li>
                          <li>{m.add_repo_modal_field_uri_tooltip_s3()}</li>
                          <li>{m.add_repo_modal_field_uri_tooltip_sftp()}</li>
                          <li>
                            {m.add_repo_modal_guide_text_p1()}{" "}
                            <a
                              href="https://restic.readthedocs.io/en/latest/030_preparing_a_new_repo.html#preparing-a-new-repository"
                              target="_blank"
                              style={{ textDecoration: "underline" }}
                            >
                              {m.add_plan_modal_field_excludes_tooltip_link()}
                            </a>{" "}
                            {m.add_repo_modal_field_uri_tooltip_info()}
                          </li>
                        </Box>
                      )}
                      {template && !isPendingRepo && !isReadOnly && (
                        <Box mt={2} color="fg.muted">
                          {m.add_repo_modal_field_uri_edit_hint()}
                        </Box>
                      )}
                    </>
                  }
                  required
                >
                  <HighlightedInput
                    autocomplete="path"
                    highlight="uri"
                    highlightSecrets
                    size="sm"
                    disabled={isReadOnly}
                    value={getField(["uri"]) ?? ""}
                    onValueChange={(val: string) => updateField(["uri"], val)}
                    data-testid="add-repo-uri"
                  />
                  <SecretRefHint
                    value={getField(["uri"])}
                    testId="add-repo-uri-secret-hint"
                  />
                </Field>

                {isRustic && isResticSchemeForRustic(getField(["uri"])) && (
                  <StatusBanner
                    status="warning"
                    icon={<FiAlertTriangle />}
                    data-testid="add-repo-rustic-uri-warning"
                  >
                    <CText>{m.add_repo_modal_warning_rustic_restic_scheme()}</CText>
                  </StatusBanner>
                )}

                {!!template &&
                  !isPendingRepo &&
                  !isReadOnly &&
                  (getField(["uri"]) || "") !== template.uri && (
                    <StatusBanner
                      status="warning"
                      icon={<FiAlertTriangle />}
                      data-testid="add-repo-uri-change-warning"
                    >
                      <CText>{m.add_repo_modal_warning_uri_change()}</CText>
                    </StatusBanner>
                  )}

                {isSftpUri && (
                  <SftpConfigSection
                    uri={getField(["uri"])}
                    identityFile={sftpIdentityFile}
                    port={sftpPort}
                    knownHostsPath={sftpKnownHostsPath}
                    hasCustomSftpFlags={hasCustomSftp}
                    onUpdateSftpConfig={handleUpdateSftpConfig}
                    isWindows={isWindows}
                  />
                )}

                <Field
                  label={m.login_password_placeholder()}
                  helperText={
                    canEditCreationFields ? (
                      <>
                        {m.add_repo_modal_field_password_tooltip_intro()}
                        <Box as="ul" ml={4} mt={1}>
                          <li>
                            {m.add_repo_modal_field_password_tooltip_entropy()}
                          </li>
                          <li>
                            {isRustic
                              ? m.add_repo_modal_field_password_tooltip_env_rustic()
                              : m.add_repo_modal_field_password_tooltip_env()}
                          </li>
                          <li>
                            {m.add_repo_modal_field_password_tooltip_generate()}
                          </li>
                        </Box>
                      </>
                    ) : undefined
                  }
                >
                  <Flex gap={2} width="full" align="flex-start">
                    <Box flex={1}>
                      <PasswordInput
                        size="sm"
                        data-testid="add-repo-password"
                        value={getField(["password"])}
                        onChange={(e: React.ChangeEvent<HTMLInputElement>) =>
                          updateField(["password"], e.target.value)
                        }
                        disabled={!canEditCreationFields || isReadOnly}
                        showSecretRefHint
                        secretRefTestId="add-repo-password-secret-hint"
                      />
                    </Box>
                    {canEditCreationFields && !isReadOnly && (
                      <Button
                        size="sm"
                        variant="ghost"
                        onClick={() =>
                          updateField(["password"], cryptoRandomPassword())
                        }
                      >
                        {m.add_repo_modal_button_generate()}
                      </Button>
                    )}
                  </Flex>
                </Field>

                {!hasLocalPasswordConfig(formData) && (
                  <StatusBanner
                    status="warning"
                    data-testid="add-repo-password-env-hint"
                  >
                    <CText>
                      {isRustic
                        ? m.add_repo_modal_warning_missing_password_rustic()
                        : m.add_repo_modal_warning_missing_password()}
                    </CText>
                  </StatusBanner>
                )}

                <DynamicList
                  label={m.add_repo_modal_field_env_vars()}
                  items={getField(["env"]) || []}
                  onUpdate={(items: string[]) => updateField(["env"], items)}
                  tooltip={
                    <Stack gap={2}>
                      <CText>
                        {isRustic
                          ? m.add_repo_modal_field_env_vars_tooltip_rustic()
                          : m.add_repo_modal_field_env_vars_tooltip()}
                      </CText>
                      <EnvVarTooltip uri={getField(["uri"])} isRustic={isRustic} />
                    </Stack>
                  }
                  placeholder={"KEY=VALUE"}
                  highlightMode="env-entry"
                  showSecretRefHint
                  testId="add-repo-env"
                />

                {(() => {
                  const missingSchemeEnvHint =
                    getMissingSchemeEnvVarsHint(formData);
                  return missingSchemeEnvHint ? (
                    <StatusBanner
                      status="info"
                      data-testid="add-repo-scheme-env-hint"
                    >
                      <CText>
                        {missingSchemeEnvHint}.{" "}
                        {m.add_repo_modal_hint_external_env_vars()}
                      </CText>
                    </StatusBanner>
                  ) : null;
                })()}
              </Stack>
            </SectionCard>
          </TwoPaneSection>

          {/* Scheduling Section */}
          <TwoPaneSection id="scheduling">
            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_prune_policy()}
              description={m.add_repo_modal_field_prune_policy_help()}
            >
              <Stack gap={4}>
                <NumberInputField
                  label={m.add_repo_modal_field_max_unused()}
                  helperText={m.add_repo_modal_field_max_unused_tooltip()}
                  value={getField(["prunePolicy", "maxUnusedPercent"])}
                  min={0}
                  max={100}
                  onValueChange={(e: {
                    value: string;
                    valueAsNumber: number;
                  }) =>
                    updateField(
                      ["prunePolicy", "maxUnusedPercent"],
                      clampPercent(e.valueAsNumber),
                    )
                  }
                />
                <ScheduleFormItem
                  value={getField(["prunePolicy", "schedule"])}
                  onChange={(val: any) =>
                    updateField(["prunePolicy", "schedule"], val)
                  }
                  defaults={pruneScheduleDefaults}
                />
              </Stack>
            </SectionCard>

            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_check_policy()}
              description={m.add_repo_modal_field_check_policy_help()}
            >
              <Stack gap={4}>
                <NumberInputField
                  label={m.add_repo_modal_field_read_data()}
                  helperText={m.add_repo_modal_field_read_data_tooltip()}
                  value={getField(["checkPolicy", "readDataSubsetPercent"])}
                  min={0}
                  max={100}
                  onValueChange={(e: {
                    value: string;
                    valueAsNumber: number;
                  }) =>
                    updateField(
                      ["checkPolicy", "readDataSubsetPercent"],
                      clampPercent(e.valueAsNumber),
                    )
                  }
                />
                <ScheduleFormItem
                  value={getField(["checkPolicy", "schedule"])}
                  onChange={(val: any) =>
                    updateField(["checkPolicy", "schedule"], val)
                  }
                  defaults={checkScheduleDefaults}
                />
              </Stack>
            </SectionCard>

            <SectionCard
              icon={<FiClock size={16} />}
              title={m.add_repo_modal_field_forget_policy()}
              description={m.add_repo_modal_field_forget_policy_help()}
            >
              <Stack gap={4}>
                <ScheduleFormItem
                  value={getField(["forgetPolicy", "schedule"])}
                  onChange={(val: any) => {
                    if (!getField(["forgetPolicy"]) && val && !val.disabled && !isScheduleEnabled(val)) return;
                    updateField(["forgetPolicy", "schedule"], val);
                  }}
                  defaults={forgetScheduleDefaults}
                />
                {(() => {
                  const sched = getField(["forgetPolicy", "schedule"]);
                  return isScheduleEnabled(sched) ? (
                    <Field
                      label={m.add_repo_modal_retention_policy_label()}
                      helperText={m.add_repo_modal_retention_policy_help()}
                    >
                      <RetentionPolicyView
                        schedule={sched}
                        retention={getField(["forgetPolicy", "retention"])}
                        onChange={(v: any) =>
                          updateField(["forgetPolicy", "retention"], v)
                        }
                      />
                    </Field>
                  ) : null;
                })()}
              </Stack>
            </SectionCard>
          </TwoPaneSection>
        </ReadOnlyFieldset>

        {/* Hooks Section (outside outer ReadOnlyFieldset so expand/options toggles stay interactive) */}
        <TwoPaneSection id="hooks">
          <SectionCard
            icon={<FiZap size={16} />}
            title={m.add_repo_modal_hooks()}
            description={m.add_repo_modal_run_commands_or_send_notifications_on_operation_events()}
          >
            <CText fontSize="xs" color="fg.muted" mb={3}>
              {hooksListTooltipText}
            </CText>
            <HooksFormList
              key={template?.id ?? "__new__"}
              context="repo"
              readOnly={isReadOnly}
              value={getField(["hooks"])}
              onChange={(v: any) => updateField(["hooks"], v)}
            />
          </SectionCard>
        </TwoPaneSection>

        <ReadOnlyFieldset disabled={isReadOnly}>
          {/* Advanced Section */}
          <TwoPaneSection id="advanced">
            <SectionCard
              icon={<FiSliders size={16} />}
              title={m.add_plan_modal_advanced()}
              description={
                isRustic
                  ? m.add_repo_modal_command_priority_extra_flags_and_raw_rustic_options()
                  : m.add_repo_modal_command_priority_extra_flags_and_raw_restic_options()
              }
            >
              <Stack gap={4} width="full">
                {!isWindows && (
                  <Grid
                    templateColumns={{ base: "1fr", sm: "1fr 1fr" }}
                    gap={4}
                    width="full"
                  >
                    <Field
                      label={m.add_repo_modal_field_io_priority().replace(/[:：]\s*$/, "")}
                      helperText={m.add_repo_modal_field_io_priority_tooltip_intro()}
                    >
                      <EnumSelector
                        options={ioNiceOptions}
                        size="sm"
                        value={getField(["commandPrefix", "ioNice"])}
                        onChange={(val) =>
                          updateField(
                            ["commandPrefix", "ioNice"],
                            val as string,
                          )
                        }
                        placeholder={m.add_repo_modal_field_io_priority_placeholder()}
                      />
                    </Field>
                    <Field
                      label={m.add_repo_modal_field_cpu_priority().replace(/[:：]\s*$/, "")}
                      helperText={m.add_repo_modal_field_cpu_priority_tooltip_intro()}
                    >
                      <EnumSelector
                        options={cpuNiceOptions}
                        size="sm"
                        value={getField(["commandPrefix", "cpuNice"])}
                        onChange={(val) =>
                          updateField(
                            ["commandPrefix", "cpuNice"],
                            val as string,
                          )
                        }
                        placeholder={m.add_repo_modal_field_cpu_priority_placeholder()}
                      />
                    </Field>
                  </Grid>
                )}

                <DynamicList
                  label={m.add_repo_modal_field_flags()}
                  items={getField(["flags"]) || []}
                  onUpdate={(items: string[]) => {
                    updateField(["flags"], items);
                    if (isSftpUri) {
                      syncSftpStateFromFlags(items);
                    }
                  }}
                  placeholder="--flag"
                  autocomplete={isRustic ? undefined : "flag"}
                  highlightMode="flag"
                  showSecretRefHint
                  testId="add-repo-flags"
                />
              </Stack>
            </SectionCard>
          </TwoPaneSection>
        </ReadOnlyFieldset>

        {/* JSON Preview (kept outside disabled fieldset so remote-origin configs remain inspectable) */}
        <AccordionRoot collapsible variant="plain">
          <AccordionItem value="json-preview">
            <AccordionItemTrigger>
              <CText fontSize="sm" color="fg.muted">
                {m.add_repo_modal_preview_json()}
              </CText>
            </AccordionItemTrigger>
            <AccordionItemContent>
              <HighlightedCode
                code={JSON.stringify(formData, null, 2)}
                language="json"
                p={2}
                borderRadius="md"
                fontSize="xs"
              />
            </AccordionItemContent>
          </AccordionItem>
        </AccordionRoot>
      </TwoPaneModal>
    </>
  );
};

// Utils
const PASSWORD_ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
const PASSWORD_LENGTH = 48;
// Largest multiple of alphabet length (62) fitting in a byte (256): 62 * 4 = 248.
const UNBIASED_BYTE_LIMIT =
  Math.floor(256 / PASSWORD_ALPHABET.length) * PASSWORD_ALPHABET.length;

export const cryptoRandomPassword = (length = PASSWORD_LENGTH): string => {
  const chars: string[] = [];
  const buf = new Uint8Array(Math.max(length * 2, 16));
  while (chars.length < length) {
    crypto.getRandomValues(buf);
    for (let i = 0; i < buf.length && chars.length < length; i++) {
      if (buf[i] < UNBIASED_BYTE_LIMIT) {
        chars.push(PASSWORD_ALPHABET[buf[i] % PASSWORD_ALPHABET.length]);
      }
    }
  }
  return chars.join("");
};

// Validation Logic
const expectedEnvVars: { [scheme: string]: string[][] } = {
  s3: [
    ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"],
    ["AWS_SHARED_CREDENTIALS_FILE"],
  ],
  b2: [["B2_ACCOUNT_ID", "B2_ACCOUNT_KEY"]],
  azure: [
    ["AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_KEY"],
    ["AZURE_ACCOUNT_NAME", "AZURE_ACCOUNT_SAS"],
  ],
  gs: [
    ["GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_PROJECT_ID"],
    ["GOOGLE_ACCESS_TOKEN"],
  ],
};

const PASSWORD_ENV_VARS = new Set([
  "RESTIC_PASSWORD",
  "RESTIC_PASSWORD_COMMAND",
  "RESTIC_PASSWORD_FILE",
]);

const RUSTIC_PASSWORD_ENV_VARS = new Set([
  "RUSTIC_PASSWORD",
  "RUSTIC_PASSWORD_COMMAND",
  "RUSTIC_PASSWORD_FILE",
  "RUSTIC_KEY",
  "RUSTIC_KEY_COMMAND",
  "RUSTIC_KEY_FILE",
  "RUSTIC_USE_PROFILE",
]);

export const isRusticForm = (formData: any): boolean =>
  formData?.engine === "ENGINE_RUSTIC" ||
  formData?.engine === Repo_Engine.RUSTIC;

const isResticSchemeForRustic = (uri: string | undefined): boolean =>
  !!uri && /^(s3|b2|sftp|azure|gs|swift):/i.test(uri.trim());

const hasFlagWithValue = (
  flagTokens: string[],
  longFlags: string[],
  shortFlags: string[],
): boolean => {
  for (let i = 0; i < flagTokens.length; i++) {
    const arg = flagTokens[i];
    for (const longFlag of longFlags) {
      if (arg === longFlag && i + 1 < flagTokens.length && flagTokens[i + 1].length > 0) {
        return true;
      }
      if (arg.startsWith(`${longFlag}=`) && arg.length > longFlag.length + 1) {
        return true;
      }
    }
    for (const shortFlag of shortFlags) {
      if (arg === shortFlag && i + 1 < flagTokens.length && flagTokens[i + 1].length > 0) {
        return true;
      }
      if (arg.startsWith(`${shortFlag}=`) && arg.length > shortFlag.length + 1) {
        return true;
      }
      if (
        arg.startsWith(shortFlag) &&
        arg.length > shortFlag.length &&
        !arg.startsWith(`${shortFlag}=`)
      ) {
        return true;
      }
    }
  }
  return false;
};

export const hasLocalPasswordConfig = (formData: any): boolean => {
  const password = formData?.password;
  if (typeof password === "string" && password.length > 0) {
    return true;
  }

  const isRustic = isRusticForm(formData);
  const allowedEnvVars = isRustic ? RUSTIC_PASSWORD_ENV_VARS : PASSWORD_ENV_VARS;

  const envVars: string[] = Array.isArray(formData?.env) ? formData.env : [];
  for (const entry of envVars) {
    if (!entry) continue;
    const idx = entry.indexOf("=");
    if (idx === -1) continue;
    const name = entry.substring(0, idx);
    const val = entry.substring(idx + 1);
    if (allowedEnvVars.has(name) && val.length > 0) {
      return true;
    }
  }

  const flags: string[] = Array.isArray(formData?.flags) ? formData.flags : [];
  const flagTokens: string[] = [];
  for (const f of flags) {
    if (!f) continue;
    for (const token of splitShellTokens(f)) {
      if (token) flagTokens.push(token);
    }
  }

  if (isRustic) {
    return hasFlagWithValue(
      flagTokens,
      [
        "--password",
        "--password-file",
        "--password-command",
        "--key",
        "--key-file",
        "--key-command",
        "--use-profile",
      ],
      ["-p", "-P"],
    );
  }

  for (const arg of flagTokens) {
    if (arg === "--insecure-no-password") {
      return true;
    }
  }
  return hasFlagWithValue(
    flagTokens,
    ["--password-file", "--password-command"],
    ["-p"],
  );
};

export const getMissingSchemeEnvVarsHint = (formData: any): string | null => {
  if (isRusticForm(formData)) {
    return null;
  }
  const uri = formData?.uri;
  if (typeof uri !== "string" || !uri) {
    return null;
  }

  const schemeIdx = uri.indexOf(":");
  if (schemeIdx === -1) {
    return null;
  }

  const scheme = uri.substring(0, schemeIdx);
  const expected = expectedEnvVars[scheme];
  if (!expected) {
    return null;
  }

  const envVars: string[] = Array.isArray(formData?.env) ? formData.env : [];
  const envVarNames = new Set<string>();
  for (const entry of envVars) {
    if (!entry) continue;
    const idx = entry.indexOf("=");
    if (idx <= 0) continue;
    const name = entry.substring(0, idx);
    const val = entry.substring(idx + 1);
    if (name.length > 0 && val.length > 0) {
      envVarNames.add(name);
    }
  }

  const missingVarsCollection: string[][] = [];
  for (const possibility of expected) {
    const missingVars = possibility.filter(
      (envVar) => !envVarNames.has(envVar),
    );

    if (missingVars.length === 0) {
      return null;
    }

    if (missingVars.length < possibility.length) {
      missingVarsCollection.push(missingVars);
    }
  }

  if (!missingVarsCollection.length) {
    missingVarsCollection.push(...expected);
  }

  return m.add_repo_modal_missing_env_vars_for_scheme({
    missing: formatMissingEnvVars(missingVarsCollection),
    scheme,
  });
};

const formatMissingEnvVars = (partialMatches: string[][]): string => {
  return partialMatches
    .map((x) => {
      if (x.length > 1) {
        return `[ ${x.join(", ")} ]`;
      }
      return x[0];
    })
    .join(" or ");
};

const rusticExpectedEnvVars: { [scheme: string]: string[][] } = {
  "opendal:s3": [
    [
      "OPENDAL_BUCKET",
      "OPENDAL_REGION",
      "OPENDAL_ACCESS_KEY_ID",
      "OPENDAL_SECRET_ACCESS_KEY",
    ],
  ],
  "opendal:sftp": [
    ["OPENDAL_ENDPOINT", "OPENDAL_ROOT", "OPENDAL_USER", "OPENDAL_KEY"],
  ],
  "opendal:b2": [
    ["OPENDAL_BUCKET", "OPENDAL_APPLICATION_KEY_ID", "OPENDAL_APPLICATION_KEY"],
  ],
  "opendal:gcs": [["OPENDAL_BUCKET", "OPENDAL_CREDENTIAL"]],
  "opendal:azblob": [
    ["OPENDAL_CONTAINER", "OPENDAL_ACCOUNT_NAME", "OPENDAL_ACCOUNT_KEY"],
  ],
};

const EnvVarTooltip = ({
  uri,
  isRustic,
}: {
  uri: string;
  isRustic: boolean;
}) => {
  if (!uri) return null;
  let scheme = uri.split(":")[0];
  let expected = expectedEnvVars[scheme];
  if (isRustic) {
    const parts = uri.toLowerCase().split(":");
    scheme = parts.length >= 2 ? `${parts[0]}:${parts[1]}` : parts[0];
    expected = rusticExpectedEnvVars[scheme];
  }
  if (!expected) return null;
  return (
    <Box mt={2} p={2} bg="bg.muted" borderRadius="md" borderWidth="1px">
      <CText fontWeight="bold" mb={1}>
        {m.add_repo_modal_recommended_for()} {scheme}:
      </CText>
      <ul style={{ paddingLeft: "1.2em" }}>
        {expected.map((set, i) => (
          <li key={i}>
            {i > 0 && "or "}
            {set.join(" + ")}
          </li>
        ))}
      </ul>
    </Box>
  );
};
