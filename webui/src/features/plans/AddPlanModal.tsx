import {
  Flex,
  Stack,
  Input,
  createListCollection,
  SelectContent,
  SelectItem,
  SelectRoot,
  SelectTrigger,
  SelectValueText,
  Text as CText,
} from "@chakra-ui/react";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
  AccordionRoot,
} from "../../components/ui/accordion";
import { useEffect, useMemo, useState } from "react";
import { useShowModal } from "../../components/common/ModalManager";
import {
  ConfigSchema,
  PlanSchema,
  Repo_Engine,
  RetentionPolicySchema,
  type Plan,
} from "../../../gen/ts/v1/config_pb";
import type { DockerContainer } from "../../../gen/ts/v1/uiservice_pb";
import {
  FiFileText,
  FiFolder,
  FiClock,
  FiArchive,
  FiSliders,
  FiZap,
} from "react-icons/fi";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { flagPattern, getAtPath, namePattern, setAtPath } from "../../lib/util";
import { isSubHourlyCron } from "../../lib/cronUtil";
import { ConfirmButton } from "../../components/common/SpinButton";
import {
  canMutateConfig,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { backrestService } from "../../api/client";
import { clone, create, equals, fromJson, toJson } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";
import { Field } from "../../components/ui/field";
import { RetentionPolicyView } from "../../components/common/RetentionPolicyView";
import {
  ScheduleFormItem,
  ScheduleDefaultsDaily,
} from "../../components/common/ScheduleFormItem";
import {
  HooksFormList,
  hooksListTooltipText,
} from "../../components/common/HooksFormList";
import {
  hasEmptyEdgeTriggers,
  normalizeLoadedHooks,
} from "../../lib/hookSpec";
import { DynamicList } from "../../components/common/DynamicList";
import {
  HighlightedCode,
  type InputValidator,
} from "../../components/common/HighlightedField";
import { backupFlagAutocompleteProvider } from "../../lib/autocompleteProviders";
import {
  ReadOnlyFieldset,
  TwoPaneModal,
  TwoPaneSection,
  type SectionDef,
} from "../../components/common/TwoPaneModal";
import { SectionCard } from "../../components/common/SectionCard";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import {
  DockerContainerBanner,
  DockerHookPresets,
  DockerMountScopeSection,
} from "../containers/DockerPlanControls";
import {
  defaultDockerPlanId,
  normalizeContainerName,
  recomputeTargetDirectPaths,
  targetFromContainer,
  type DockerPlanJson,
} from "../containers/dockerPlanUtils";
import {
  refreshDockerContainers,
  useDockerContainers,
} from "../containers/useDockerContainers";

// Default Plan
const planDefaults = create(PlanSchema, {
  schedule: {
    schedule: {
      case: "cron",
      value: ScheduleDefaultsDaily.cron,
    },
    clock: ScheduleDefaultsDaily.clock,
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
});

const buildInitialPlanFormData = (
  template: Plan | null,
  dockerMode: boolean | undefined,
  initialContainers: DockerContainer[] | undefined,
  existingPlanIds: string[],
) => {
  if (template) {
    const data = toJson(PlanSchema, template, {
      alwaysEmitImplicit: true,
    }) as any;
    data.hooks = normalizeLoadedHooks(data.hooks);
    return data;
  }
  const base = toJson(PlanSchema, planDefaults, {
    alwaysEmitImplicit: true,
  }) as any;
  const seeded = initialContainers ?? [];
  if (dockerMode || seeded.length > 0) {
    const dockerCfg: DockerPlanJson = {
      containers: seeded.map(targetFromContainer),
    };
    base.id = defaultDockerPlanId(seeded, existingPlanIds);
    base.docker = dockerCfg;
  }
  return base;
};

const warnOuterWhitespace: InputValidator = (value) =>
  value !== value.trim()
    ? {
        severity: "warning",
        message: m.add_plan_modal_whitespace_warning(),
      }
    : null;

export const AddPlanModal = ({
  template,
  dockerMode,
  initialContainers,
  onSaveOverride,
}: {
  template: Plan | null;
  dockerMode?: boolean;
  initialContainers?: DockerContainer[];
  onSaveOverride?: (plan: Plan) => Promise<void>;
}) => {
  const [confirmLoading, setConfirmLoading] = useState(false);
  const [submitted, setSubmitted] = useState(false);
  const showModal = useShowModal();
  const [config, setConfig] = useConfig();
  const capabilities = useCapabilities();
  const isExternalReadOnly = !onSaveOverride && !canMutateConfig(capabilities);

  const [formData, setFormData] = useState<any>(() =>
    buildInitialPlanFormData(
      template,
      dockerMode,
      initialContainers,
      (config?.plans ?? []).map((p) => p.id),
    ),
  );

  const isRemoteEdit = Boolean(onSaveOverride);
  const isDockerPlan = Boolean(
    dockerMode ||
      (initialContainers && initialContainers.length > 0) ||
      template?.docker ||
      formData?.docker,
  );

  const { containers: discoveredContainers } = useDockerContainers(
    isDockerPlan && !isRemoteEdit,
  );

  const { availableContainers, containersByName } = useMemo(() => {
    if (isRemoteEdit) {
      return {
        availableContainers: [] as DockerContainer[],
        containersByName: {} as Record<string, DockerContainer>,
      };
    }
    const byName: Record<string, DockerContainer> = {};
    for (const c of initialContainers ?? []) {
      byName[normalizeContainerName(c.name)] = c;
    }
    for (const c of discoveredContainers) {
      byName[normalizeContainerName(c.name)] = c;
    }
    const list = Object.values(byName).sort((a, b) =>
      normalizeContainerName(a.name).localeCompare(
        normalizeContainerName(b.name),
      ),
    );
    return { availableContainers: list, containersByName: byName };
  }, [discoveredContainers, initialContainers, isRemoteEdit]);

  const otherPlansByContainer = useMemo(() => {
    if (isRemoteEdit) {
      return {} as Record<string, string[]>;
    }
    const map: Record<string, string[]> = {};
    for (const p of config?.plans ?? []) {
      if (template && p.id === template.id) continue;
      for (const t of p.docker?.containers ?? []) {
        const name = normalizeContainerName(t.containerName);
        if (!name) continue;
        if (!map[name]) map[name] = [];
        if (!map[name].includes(p.id)) {
          map[name].push(p.id);
        }
      }
    }
    for (const name of Object.keys(map)) {
      map[name].sort();
    }
    return map;
  }, [config?.plans, template, isRemoteEdit]);

  const selectedRepo = config?.repos.find(
    (r) => r.id === (template?.repo || formData?.repo),
  );
  const repoHasScheduledForget =
    !!selectedRepo?.forgetPolicy?.schedule &&
    selectedRepo.forgetPolicy.schedule.schedule.case !== undefined &&
    selectedRepo.forgetPolicy.schedule.schedule.case !== "disabled";

  useEffect(() => {
    setSubmitted(false);
    setFormData(
      buildInitialPlanFormData(
        template,
        dockerMode,
        initialContainers,
        (config?.plans ?? []).map((p) => p.id),
      ),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [template, dockerMode, initialContainers]);

  const updateField = (path: string[], value: unknown) => {
    setFormData((prev: any) => setAtPath(prev, path, value));
  };

  const getField = (path: string[]) => getAtPath(formData, path);

  if (!config) return null;

  const handleDestroy = async () => {
    setConfirmLoading(true);
    try {
      if (!template)
        throw new Error(m.add_plan_modal_error_template_not_found());

      const configCopy = clone(ConfigSchema, config);
      const idx = configCopy.plans.findIndex((r) => r.id === template.id);
      if (idx === -1)
        throw new Error(m.add_plan_modal_error_plan_delete_not_found());

      configCopy.plans.splice(idx, 1);
      setConfig(await backrestService.setConfig(configCopy));
      if (isDockerPlan) {
        void refreshDockerContainers(true);
      }
      showModal(null);
      alerts.success(m.add_plan_modal_success_plan_deleted());
    } catch (e: any) {
      alerts.error(
        formatErrorAlert(e, m.add_plan_modal_error_destroy_prefix()),
      );
    } finally {
      setConfirmLoading(false);
    }
  };

  const handleOk = async () => {
    setSubmitted(true);
    setConfirmLoading(true);
    try {
      if (!formData.id?.trim()) {
        throw new Error(m.add_plan_modal_validation_plan_name_required());
      }
      if (!namePattern.test(formData.id)) {
        throw new Error(m.settings_auth_name_pattern());
      }
      if (!template && config.plans.find((p) => p.id === formData.id)) {
        throw new Error(m.add_plan_modal_validation_plan_exists());
      }
      if (!formData.repo) {
        throw new Error(m.add_plan_modal_validation_repository_required());
      }
      if (
        formData.backup_flags &&
        formData.backup_flags.some((f: string) => !flagPattern.test(f.trim()))
      ) {
        throw new Error(m.add_plan_modal_validation_flag_pattern());
      }

      const cronExpr =
        typeof formData.schedule?.cron === "string"
          ? formData.schedule.cron
          : formData.schedule?.schedule?.case === "cron"
            ? formData.schedule.schedule.value
            : undefined;
      const isSubHourly = isSubHourlyCron(
        typeof cronExpr === "string" ? cronExpr : undefined,
      );

      if (
        !repoHasScheduledForget &&
        isSubHourly &&
        formData.retention?.policyTimeBucketed &&
        !(formData.retention.policyTimeBucketed.keepLastN > 1)
      ) {
        throw new Error(
          m.add_plan_modal_your_schedule_runs_more_than_once_per_hour_please_specify_a({ count: 1 }),
        );
      }

      let submissionData = formData;
      if (isDockerPlan) {
        const dockerCfg = (formData.docker ?? {}) as DockerPlanJson;
        const targets = dockerCfg.containers ?? [];
        if (targets.length === 0) {
          throw new Error(m.containers_validation_container_required());
        }
        for (const target of targets) {
          if (
            !target.autoSyncMounts &&
            (!target.mountDestinations ||
              target.mountDestinations.length === 0)
          ) {
            throw new Error(
              m.containers_validation_mount_required({
                name: target.containerName,
              }),
            );
          }
        }
        if (!isRemoteEdit) {
          const syncedTargets = targets.map((t) =>
            recomputeTargetDirectPaths(
              t,
              containersByName[normalizeContainerName(t.containerName)],
            ),
          );
          const syncedDocker: DockerPlanJson = {
            ...dockerCfg,
            containers: syncedTargets,
          };
          submissionData = {
            ...formData,
            docker: syncedDocker,
          };
        }
      }

      if (hasEmptyEdgeTriggers(submissionData.hooks, capabilities)) {
        throw new Error(m.hooks_trigger_edges_required());
      }

      const plan = fromJson(PlanSchema, submissionData, {
        ignoreUnknownFields: true,
      });

      if (
        plan.retention &&
        equals(
          RetentionPolicySchema,
          plan.retention,
          create(RetentionPolicySchema, {}),
        )
      ) {
        delete plan.retention;
      }

      if (onSaveOverride) {
        await onSaveOverride(plan);
        showModal(null);
        return;
      }

      const configCopy = clone(ConfigSchema, config);

      if (template) {
        const idx = configCopy.plans.findIndex((r) => r.id === template.id);
        if (idx === -1) throw new Error(m.add_plan_modal_failed_to_update_plan_not_found());
        configCopy.plans[idx] = plan;
      } else {
        configCopy.plans.push(plan);
      }

      setConfig(await backrestService.setConfig(configCopy));
      if (isDockerPlan) {
        void refreshDockerContainers(true);
      }
      showModal(null);
    } catch (e: any) {
      alerts.error(
        formatErrorAlert(e, m.settings_error_operation()),
      );
    } finally {
      setConfirmLoading(false);
    }
  };

  const allRepos = config?.repos || [];
  const localRepos = allRepos.filter((r) => !r.originInstanceId);
  const remoteRepos = allRepos.filter((r) => !!r.originInstanceId);
  const repoOptions = createListCollection({
    items: [
      ...localRepos.map((r) => ({
        label: r.id,
        value: r.id,
        pending: !r.guid,
      })),
      ...remoteRepos.map((r) => ({
        label: `${r.id} (from ${r.originInstanceId})`,
        value: r.id,
        pending: !r.guid,
      })),
    ],
  });

  const renderRepoSelectItem = (item: {
    label: string;
    value: string;
    pending: boolean;
  }) => (
    <SelectItem item={item} key={item.value}>
      <Flex align="center" justify="space-between" gap={2} width="full">
        <span>{item.label}</span>
        {item.pending && (
          <StatusPill size="xs" tone="warn">
            {m.repo_badge_pending_initialization()}
          </StatusPill>
        )}
      </Flex>
    </SelectItem>
  );

  const planHookCount = (getField(["hooks"]) as unknown[] | undefined)?.length ?? 0;

  const sections: SectionDef[] = [
    { id: "details", label: m.op_row_details(), icon: <FiFileText size={14} /> },
    { id: "scope", label: m.add_plan_modal_scope(), icon: <FiFolder size={14} /> },
    { id: "schedule", label: m.add_plan_modal_schedule(), icon: <FiClock size={14} /> },
    { id: "retention", label: m.add_plan_modal_retention(), icon: <FiArchive size={14} /> },
    {
      id: "hooks",
      label: m.add_repo_modal_hooks(),
      icon: <FiZap size={14} />,
      badge:
        planHookCount > 0 ? (
          <StatusPill size="xs" tone="neutral">
            {planHookCount}
          </StatusPill>
        ) : undefined,
    },
    { id: "advanced", label: m.add_plan_modal_advanced(), icon: <FiSliders size={14} /> },
  ];

  return (
    <TwoPaneModal
      isOpen={true}
      onClose={() => showModal(null)}
      title={
        template
          ? isExternalReadOnly
            ? m.add_plan_modal_title_view()
            : isDockerPlan
              ? m.containers_modal_title_edit()
              : m.add_plan_modal_title_update()
          : isDockerPlan
            ? m.containers_modal_title_create()
            : m.app_menu_add_plan()
      }
      headerIcon={<FiFileText size={14} />}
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
      onSubmit={handleOk}
      submitLabel={m.add_plan_modal_button_submit()}
      submitting={confirmLoading}
      readOnly={isExternalReadOnly}
      readOnlyBanner={
        <StatusBanner
          status="info"
          data-testid="external-config-modal-banner"
        >
          <CText>{m.external_config_modal_notice()}</CText>
        </StatusBanner>
      }
      submitTestId="add-plan-submit"
    >
      <ReadOnlyFieldset disabled={isExternalReadOnly}>
        {/* Details Section */}
      <TwoPaneSection id="details">
        <SectionCard
          icon={<FiFileText size={16} />}
          title={m.op_row_backup_details()}
          description={m.add_plan_modal_plan_name_and_target_repository()}
        >
          <Stack gap={4}>
            {isDockerPlan && (
              <DockerContainerBanner
                dockerCfg={getField(["docker"]) as DockerPlanJson | undefined}
                containersByName={containersByName}
                paths={getField(["paths"]) as string[] | undefined}
                showDbHint
              />
            )}
            <Field
              label={m.add_plan_modal_field_plan_name()}
              helperText={m.add_plan_modal_field_plan_name_tooltip()}
              required
              invalid={
                !!formData.id &&
                (!namePattern.test(formData.id) ||
                  (!template &&
                    !!config.plans.find((p) => p.id === formData.id)))
              }
              errorText={
                !!formData.id && !namePattern.test(formData.id)
                  ? m.settings_auth_name_pattern()
                  : m.add_plan_modal_validation_plan_exists()
              }
            >
              <Input
                size="sm"
                data-testid="add-plan-name"
                value={getField(["id"])}
                onChange={(e) => updateField(["id"], e.target.value)}
                disabled={!!template}
                placeholder={"plan" + ((config?.plans?.length || 0) + 1)}
              />
            </Field>

            <Field
              label={m.add_plan_modal_field_repository()}
              helperText={m.add_plan_modal_field_repository_tooltip()}
              required
              invalid={submitted && !getField(["repo"])}
              errorText={submitted && !getField(["repo"]) ? m.add_plan_modal_validation_repository_required() : undefined}
            >
              <SelectRoot
                collection={repoOptions}
                size="sm"
                value={getField(["repo"]) ? [getField(["repo"])] : []}
                onValueChange={(e: any) => updateField(["repo"], e.value[0])}
                disabled={!!template}
                width="full"
              >
                {/* @ts-ignore */}
                <SelectTrigger data-testid="add-plan-repo-select">
                  {/* @ts-ignore */}
                  <SelectValueText
                    placeholder={m.add_plan_modal_field_repository_select()}
                  />
                </SelectTrigger>
                {/* @ts-ignore */}
                <SelectContent>
                  {localRepos.length > 0 && remoteRepos.length > 0 && (
                    <CText
                      fontSize="xs"
                      fontWeight="bold"
                      color="fg.muted"
                      px={2}
                      py={1}
                    >
                      {m.add_plan_modal_local()}
                    </CText>
                  )}
                  {repoOptions.items
                    .slice(0, localRepos.length)
                    .map(renderRepoSelectItem)}
                  {remoteRepos.length > 0 && (
                    <CText
                      fontSize="xs"
                      fontWeight="bold"
                      color="fg.muted"
                      px={2}
                      py={1}
                      mt={1}
                      borderTopWidth="1px"
                      borderColor="border"
                    >
                      {m.app_remote()}
                    </CText>
                  )}
                  {repoOptions.items
                    .slice(localRepos.length)
                    .map(renderRepoSelectItem)}
                </SelectContent>
              </SelectRoot>
            </Field>

            {selectedRepo && !selectedRepo.guid && (
              <StatusBanner
                status="warning"
                icon={<FiClock />}
                data-testid="add-plan-pending-repo-hint"
              >
                <CText>
                  {m.plan_repo_pending_banner({ repo: selectedRepo.id })}
                </CText>
              </StatusBanner>
            )}
          </Stack>
        </SectionCard>
      </TwoPaneSection>

      {/* Scope Section */}
      <TwoPaneSection id="scope">
        <SectionCard
          icon={<FiFolder size={16} />}
          title={m.settings_peer_permission_scopes()}
          description={m.add_plan_modal_directories_and_exclusion_patterns()}
        >
          <Stack gap={4}>
            {isDockerPlan ? (
              <DockerMountScopeSection
                dockerCfg={
                  (getField(["docker"]) || { containers: [] }) as DockerPlanJson
                }
                availableContainers={availableContainers}
                containersByName={containersByName}
                otherPlansByContainer={otherPlansByContainer}
                hidePicker={isRemoteEdit}
                onChange={(nextDocker) => {
                  setFormData((prev: any) => ({
                    ...prev,
                    docker: nextDocker,
                  }));
                }}
              />
            ) : (
              <DynamicList
                label={m.add_plan_modal_field_paths()}
                tooltip={m.add_plan_modal_field_paths_tooltip()}
                items={getField(["paths"]) || []}
                onUpdate={(items: string[]) => updateField(["paths"], items)}
                validateItem={warnOuterWhitespace}
                required
                autocomplete="path"
                placeholder={m.add_plan_modal_field_paths()}
                testId="add-plan-path"
              />
            )}

            <DynamicList
              label={m.add_plan_modal_field_excludes()}
              items={getField(["excludes"]) || []}
              onUpdate={(items: string[]) => updateField(["excludes"], items)}
              validateItem={warnOuterWhitespace}
              autocomplete="path"
              highlightMode="glob"
              tooltip={
                <>
                  {m.add_plan_modal_field_excludes_tooltip_prefix()}{" "}
                  <a
                    href="https://restic.readthedocs.io/en/latest/040_backup.html#excluding-files"
                    target="_blank"
                    style={{ textDecoration: "underline" }}
                  >
                    {m.add_plan_modal_field_excludes_tooltip_link()}
                  </a>{" "}
                  {m.add_repo_modal_field_uri_tooltip_info()}
                </>
              }
              placeholder={m.add_plan_modal_field_excludes()}
            />

            <DynamicList
              label={m.add_plan_modal_field_iexcludes()}
              items={getField(["iexcludes"]) || []}
              onUpdate={(items: string[]) => updateField(["iexcludes"], items)}
              validateItem={warnOuterWhitespace}
              autocomplete="path"
              highlightMode="glob"
              tooltip={
                <>
                  {m.add_plan_modal_field_iexcludes_tooltip_prefix()}{" "}
                  <a
                    href="https://restic.readthedocs.io/en/latest/040_backup.html#excluding-files"
                    target="_blank"
                    style={{ textDecoration: "underline" }}
                  >
                    {m.add_plan_modal_field_excludes_tooltip_link()}
                  </a>{" "}
                  {m.add_repo_modal_field_uri_tooltip_info()}
                </>
              }
              placeholder={m.add_plan_modal_field_iexcludes()}
            />
          </Stack>
        </SectionCard>
      </TwoPaneSection>

      {/* Schedule Section */}
      <TwoPaneSection id="schedule">
        <SectionCard
          icon={<FiClock size={16} />}
          title={m.add_plan_modal_field_schedule()}
          description={m.add_plan_modal_when_backups_run_automatically()}
        >
          <ScheduleFormItem
            value={getField(["schedule"])}
            onChange={(v: any) => updateField(["schedule"], v)}
            defaults={ScheduleDefaultsDaily}
          />
        </SectionCard>
      </TwoPaneSection>

      {/* Retention Section */}
      <TwoPaneSection id="retention">
        <SectionCard
          icon={<FiArchive size={16} />}
          title={m.add_plan_modal_retention_policy_label()}
          description={m.add_plan_modal_how_long_to_keep_snapshots_before_forgetting_them()}
        >
          {repoHasScheduledForget ? (
            <CText color="fg.muted" fontStyle="italic">
              {m.add_plan_modal_retention_managed_by_repo()}
            </CText>
          ) : (
            <RetentionPolicyView
              schedule={getField(["schedule"])}
              retention={getField(["retention"])}
              onChange={(v: any) => updateField(["retention"], v)}
            />
          )}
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
          <Stack gap={4}>
            {isDockerPlan && (
              <ReadOnlyFieldset disabled={isExternalReadOnly}>
                <DockerHookPresets
                  containerNames={(
                    (getField(["docker", "containers"]) ?? []) as {
                      containerName: string;
                    }[]
                  )
                    .map((t) => normalizeContainerName(t.containerName))
                    .filter(Boolean)}
                  hooks={getField(["hooks"]) || []}
                  onChange={(v) => updateField(["hooks"], v)}
                />
              </ReadOnlyFieldset>
            )}

            <Stack gap={1.5} width="full">
              <CText fontSize="xs" color="fg.muted">
                {hooksListTooltipText}
              </CText>
              <HooksFormList
                key={template?.id ?? "__new__"}
                context="plan"
                readOnly={isExternalReadOnly}
                inheritedRepoHookCount={
                  selectedRepo?.hooks?.length
                    ? {
                        repoId: selectedRepo.id,
                        count: selectedRepo.hooks.length,
                      }
                    : undefined
                }
                value={getField(["hooks"])}
                onChange={(v: any) => updateField(["hooks"], v)}
              />
            </Stack>
          </Stack>
        </SectionCard>
      </TwoPaneSection>

      <ReadOnlyFieldset disabled={isExternalReadOnly}>
      {/* Advanced Section */}
      <TwoPaneSection id="advanced">
        <SectionCard
          icon={<FiSliders size={16} />}
          title={m.add_plan_modal_advanced()}
          description={m.add_plan_modal_extra_flags_desc()}
        >
          <Stack gap={4}>
            <DynamicList
              label={m.add_plan_modal_field_backup_flags()}
              items={getField(["backup_flags"]) || []}
              onUpdate={(items: string[]) =>
                updateField(["backup_flags"], items)
              }
              tooltip={m.add_plan_modal_field_backup_flags_tooltip()}
              placeholder="--flag"
              autocomplete={
                selectedRepo?.engine === Repo_Engine.RUSTIC
                  ? undefined
                  : backupFlagAutocompleteProvider
              }
              highlightMode="flag"
            />
          </Stack>
        </SectionCard>
      </TwoPaneSection>
      </ReadOnlyFieldset>

      {/* JSON Preview */}
      <AccordionRoot collapsible variant="plain">
        <AccordionItem value="json-preview">
          <AccordionItemTrigger>
            <CText fontSize="sm" color="fg.muted">
              {m.add_plan_modal_preview_json()}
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
  );
};
