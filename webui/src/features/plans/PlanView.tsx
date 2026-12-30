import React, { useCallback, useMemo, useState } from "react";
import { create } from "@bufbuild/protobuf";
import { Box, Flex, Heading } from "@chakra-ui/react";
import cronstrue from "cronstrue";
import {
  FiClock,
  FiDatabase,
  FiEdit2,
  FiEye,
  FiPauseCircle,
  FiPlay,
} from "react-icons/fi";
import {
  Plan,
  RetentionPolicy,
  Schedule,
} from "../../../gen/ts/v1/config_pb";
import {
  BackupRequestSchema,
  ClearHistoryRequestSchema,
  DoRepoTaskRequest_Task,
  DoRepoTaskRequestSchema,
  GetOperationsRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import type { DockerContainer } from "../../../gen/ts/v1/uiservice_pb";
import { backrestService } from "../../api/client";
import {
  canMutateConfig,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import { ResourceActionHeader } from "../../components/common/ResourceActionHeader";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import { Button } from "../../components/ui/button";
import { Link } from "../../components/ui/link";
import { MenuItem, MenuSeparator } from "../../components/ui/menu";
import {
  TabsContent,
  TabsList,
  TabsRoot,
  TabsTrigger,
} from "../../components/ui/tabs";
import { MAX_OPERATION_HISTORY } from "../../constants";
import { formatTime } from "../../lib/formatting";
import * as m from "../../paraglide/messages";
import { OperationListView } from "../operations/OperationListView";
import { OperationTreeView } from "../operations/OperationTreeView";
import {
  DisplayType,
  FlowDisplayInfo,
  getTypeForDisplay,
} from "../../api/flowDisplayAggregator";
import { Operation } from "../../../gen/ts/v1/operations_pb";
import { OperationFilter } from "../operations/OperationFilter";
import { DockerContainerBanner } from "../containers/DockerPlanControls";
import {
  normalizeContainerName,
  unionPlanDirectPaths,
} from "../containers/dockerPlanUtils";
import { useDockerContainers } from "../containers/useDockerContainers";
import {
  estimatedServerNowMs,
  setPlanPause,
  useRuntimeState,
} from "../../state/runtimeState";

/** Formats a Schedule proto into a concise human-readable summary. */
export const formatScheduleSummary = (schedule?: Schedule): string | null => {
  if (!schedule) return null;
  switch (schedule.schedule.case) {
    case "disabled":
      return m.add_plan_modal_schedule_disabled_label();
    case "cron": {
      const expr = schedule.schedule.value;
      if (!expr) return null;
      try {
        return cronstrue.toString(expr);
      } catch {
        return expr;
      }
    }
    case "maxFrequencyHours": {
      const hours = schedule.schedule.value;
      if (!hours) return null;
      if (hours < 1) {
        return m.dashboard_schedule_every_minutes({
          count: Math.round(hours * 60),
        });
      }
      if (hours === 1) return m.dashboard_schedule_hourly();
      if (hours === 24) return m.dashboard_schedule_daily();
      return m.dashboard_schedule_every_hours({ count: hours });
    }
    case "maxFrequencyDays": {
      const days = schedule.schedule.value;
      if (!days) return null;
      if (days === 1) return m.dashboard_schedule_daily();
      return m.dashboard_schedule_every_hours({ count: days * 24 });
    }
    default:
      return null;
  }
};

/** Formats a RetentionPolicy proto into a concise human-readable summary. */
export const formatRetentionSummary = (
  policy?: RetentionPolicy,
): string | null => {
  if (!policy) return null;
  switch (policy.policy.case) {
    case "policyTimeBucketed": {
      const r = policy.policy.value;
      const buckets: [number, (p: { count: number }) => string][] = [
        [r.hourly, m.dashboard_retention_hourly],
        [r.daily, m.dashboard_retention_daily],
        [r.weekly, m.dashboard_retention_weekly],
        [r.monthly, m.dashboard_retention_monthly],
        [r.yearly, m.dashboard_retention_yearly],
        [r.keepLastN, m.dashboard_retention_latest],
      ];
      const parts = buckets
        .filter(([count]) => count > 0)
        .map(([count, fmt]) => fmt({ count }));
      return parts.length
        ? m.dashboard_card_retention({ parts: parts.join(", ") })
        : null;
    }
    case "policyKeepLastN":
      if (policy.policy.value <= 0) return null;
      return policy.policy.value === 1
        ? m.dashboard_retention_keep_last_one()
        : m.dashboard_retention_keep_last_n({ count: policy.policy.value });
    case "policyKeepAll":
      return policy.policy.value ? m.dashboard_retention_keep_all() : null;
    default:
      return null;
  }
};

const FILTER_TYPES = [
  DisplayType.BACKUP,
  DisplayType.BACKUP_DRYRUN,
  DisplayType.SNAPSHOT,
  DisplayType.FORGET,
  DisplayType.PRUNE,
  DisplayType.CHECK,
  DisplayType.RESTORE,
  DisplayType.STATS,
  DisplayType.RUNHOOK,
  DisplayType.RUNCOMMAND,
];

export const PlanView = ({ plan }: React.PropsWithChildren<{ plan: Plan }>) => {
  const [config] = useConfig();
  const configMutable = canMutateConfig(useCapabilities());
  const showModal = useShowModal();
  const repo = config?.repos.find((r) => r.id === plan.repo);

  const [activeTypes, setActiveTypes] = useState<Set<DisplayType>>(
    new Set(FILTER_TYPES),
  );

  const toggleType = (type: DisplayType) => {
    setActiveTypes((prev) => {
      const next = new Set(prev);
      if (next.has(type)) {
        next.delete(type);
      } else {
        next.add(type);
      }
      return next;
    });
  };

  const selectAll = () => {
    setActiveTypes(new Set(FILTER_TYPES));
  };

  const selectNone = () => {
    setActiveTypes(new Set());
  };

  const treeFilter = useCallback(
    (flow: FlowDisplayInfo) => activeTypes.has(flow.type),
    [activeTypes],
  );

  const listFilter = useCallback(
    (op: Operation) => activeTypes.has(getTypeForDisplay(op)),
    [activeTypes],
  );
  const runtimeState = useRuntimeState();
  const pausedUntilMs = runtimeState.pausedPlansUntilMs[plan.id] ?? 0;
  const isPaused = pausedUntilMs > estimatedServerNowMs(runtimeState);
  const hasActiveSchedule = Boolean(
    plan.schedule &&
      plan.schedule.schedule.case !== undefined &&
      plan.schedule.schedule.case !== "disabled",
  );
  const { containers } = useDockerContainers(Boolean(plan.docker));
  const containersByName = useMemo(() => {
    const map: Record<string, DockerContainer> = {};
    for (const c of containers) {
      map[normalizeContainerName(c.name)] = c;
    }
    return map;
  }, [containers]);

  const handleBackupNow = async () => {
    try {
      await backrestService.backup(
        create(BackupRequestSchema, { value: plan.id }),
      );
      alerts.success(m.plan_backup_scheduled());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.plan_error_backup()));
    }
  };

  const handleDryRunBackup = async () => {
    try {
      await backrestService.backup(
        create(BackupRequestSchema, { value: plan.id, dryRun: true }),
      );
      alerts.success(m.plan_dry_run_scheduled());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.plan_dry_run_error()));
    }
  };

  const handleUnlockNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: plan.repo!,
          task: DoRepoTaskRequest_Task.UNLOCK,
        }),
      );
      alerts.success(m.repo_unlock_scheduled());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_unlock()));
    }
  };

  const handleClearErrorHistory = async () => {
    try {
      alerts.info(m.plan_clearing_history());
      await backrestService.clearHistory(
        create(ClearHistoryRequestSchema, {
          selector: {
            planId: plan.id,
            repoGuid: repo!.guid,
            repoId: repo!.guid ? undefined : repo!.id,
            originalInstanceKeyid: "",
          },
          onlyFailed: true,
        }),
      );
      alerts.success(m.plan_history_cleared());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.plan_error_clear_history()));
    }
  };

  const handleEditPlan = async () => {
    const { AddPlanModal } = await import("./AddPlanModal");
    showModal(
      <AddPlanModal template={plan} dockerMode={Boolean(plan.docker)} />,
    );
  };

  const handlePausePlan = async (durationSeconds: number) => {
    try {
      const untilMs = await setPlanPause(plan.id, durationSeconds);
      alerts.success(
        m.plan_paused_toast({
          time: formatTime(
            untilMs ||
              estimatedServerNowMs(runtimeState) + durationSeconds * 1000,
          ),
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.plan_error_pause()));
    }
  };

  const handleResumePlan = async () => {
    try {
      await setPlanPause(plan.id, 0);
      alerts.success(m.plan_resumed_toast());
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.plan_error_resume()));
    }
  };

  if (!repo) {
    return (
      <Flex gap={4} align="center" wrap="wrap">
        <Heading size="lg" color="fg.error" minW={0} overflowWrap="anywhere">
          {m.plan_repo_not_found({ repo: plan.repo!, planId: plan.id! })}
        </Heading>
        <Button
          variant="outline"
          onClick={handleEditPlan}
          data-testid="plan-edit"
        >
          {configMutable ? <FiEdit2 /> : <FiEye />}
          {configMutable ? m.app_menu_edit_plan() : m.app_menu_view_plan()}
        </Button>
      </Flex>
    );
  }

  const isRepoPending = !repo.guid;
  const repoHref = `#/repo/${encodeURIComponent(repo.id)}`;
  const dockerPaths = plan.docker ? unionPlanDirectPaths(plan.docker) : [];
  const effectivePaths = plan.docker
    ? dockerPaths.length > 0
      ? dockerPaths
      : (plan.paths ?? [])
    : (plan.paths ?? []);
  const pathCount = effectivePaths.length;
  const hookCount = plan.hooks?.length ?? 0;
  const scheduleSummary = formatScheduleSummary(plan.schedule);
  const repoHasScheduledForget =
    !!repo.forgetPolicy?.schedule &&
    repo.forgetPolicy.schedule.schedule.case !== undefined &&
    repo.forgetPolicy.schedule.schedule.case !== "disabled";
  const rawRetention = formatRetentionSummary(
    repoHasScheduledForget ? repo.forgetPolicy?.retention : plan.retention,
  );
  const retentionSummary =
    rawRetention && repoHasScheduledForget
      ? m.dashboard_card_retention_repo({ policy: rawRetention })
      : rawRetention;

  return (
    <Box>
      <ResourceActionHeader
        title={plan.id}
        secondaryAction={
          <Flex gap={2} align="center">
            {isPaused && (
              <Button
                variant="outline"
                colorPalette="orange"
                onClick={handleResumePlan}
                disabled={isRepoPending}
                data-testid="plan-resume"
              >
                <FiPlay />
                {m.plan_action_resume()}
              </Button>
            )}
            <Button
              variant="outline"
              onClick={handleEditPlan}
              data-testid="plan-edit"
            >
              {configMutable ? <FiEdit2 /> : <FiEye />}
              {configMutable ? m.app_menu_edit_plan() : m.app_menu_view_plan()}
            </Button>
          </Flex>
        }
        primaryLabel={m.plan_button_backup()}
        onPrimaryClick={handleBackupNow}
        primaryTestId="plan-backup-now"
        primaryDisabled={isRepoPending}
        metadata={
          <>
            <Link
              href={repoHref}
              display="inline-flex"
              alignItems="center"
              gap={1}
              color="fg.muted"
              _hover={{ color: "fg", textDecoration: "underline" }}
            >
              <FiDatabase />
              {repo.id}
            </Link>
            {isRepoPending && (
              <StatusPill size="xs" tone="warn" icon={<FiClock />}>
                {m.repo_badge_pending_initialization()}
              </StatusPill>
            )}
            {pathCount > 0 && (
              <StatusPill size="xs" tone="neutral">
                {pathCount === 1
                  ? m.resource_metadata_path_one()
                  : m.resource_metadata_paths({ count: pathCount })}
              </StatusPill>
            )}
            {scheduleSummary && (
              <StatusPill size="xs" tone="neutral">
                {scheduleSummary}
              </StatusPill>
            )}
            {isPaused && (
              <StatusPill size="xs" tone="warn" icon={<FiPauseCircle />}>
                {m.plan_paused_until({ time: formatTime(pausedUntilMs) })}
              </StatusPill>
            )}
            {retentionSummary && (
              <StatusPill size="xs" tone="neutral">
                {retentionSummary}
              </StatusPill>
            )}
            {hookCount > 0 && (
              <StatusPill size="xs" tone="neutral">
                {hookCount === 1
                  ? m.resource_metadata_hook_one()
                  : m.resource_metadata_hooks({ count: hookCount })}
              </StatusPill>
            )}
          </>
        }
        menuItems={
          <>
            <MenuItem
              value="dry-run-backup"
              disabled={isRepoPending}
              onClick={handleDryRunBackup}
            >
              {m.op_type_dry_run_backup()}
            </MenuItem>
            <MenuItem
              value="run-command"
              disabled={isRepoPending}
              onClick={async () => {
                const { RunCommandModal } =
                  await import("../operations/RunCommandModal");
                showModal(<RunCommandModal repo={repo} />);
              }}
            >
              {m.op_type_run_command()}
            </MenuItem>
            <MenuItem
              value="unlock"
              disabled={isRepoPending}
              onClick={handleUnlockNow}
            >
              {m.repo_button_unlock()}
            </MenuItem>
            <MenuItem value="clear-history" onClick={handleClearErrorHistory}>
              {m.plan_button_clear_history()}
            </MenuItem>
            {(hasActiveSchedule || isPaused) && (
              <>
                <MenuSeparator />
                {isPaused && (
                  <MenuItem
                    value="resume-plan"
                    disabled={isRepoPending}
                    onClick={handleResumePlan}
                  >
                    {m.plan_action_resume()}
                  </MenuItem>
                )}
                {hasActiveSchedule && (
                  <>
                    <MenuItem
                      value="pause-1h"
                      disabled={isRepoPending}
                      onClick={() => handlePausePlan(3600)}
                    >
                      {m.plan_action_pause_1h()}
                    </MenuItem>
                    <MenuItem
                      value="pause-6h"
                      disabled={isRepoPending}
                      onClick={() => handlePausePlan(21600)}
                    >
                      {m.plan_action_pause_6h()}
                    </MenuItem>
                    <MenuItem
                      value="pause-24h"
                      disabled={isRepoPending}
                      onClick={() => handlePausePlan(86400)}
                    >
                      {m.plan_action_pause_24h()}
                    </MenuItem>
                    <MenuItem
                      value="pause-7d"
                      disabled={isRepoPending}
                      onClick={() => handlePausePlan(604800)}
                    >
                      {m.plan_action_pause_7d()}
                    </MenuItem>
                  </>
                )}
              </>
            )}
          </>
        }
      />

      {isRepoPending && (
        <StatusBanner
          status="warning"
          icon={<FiClock />}
          mb={4}
          data-testid="plan-repo-pending-banner"
        >
          {m.plan_repo_pending_banner({ repo: repo.id })}{" "}
          <Link
            href={repoHref}
            fontWeight="semibold"
            textDecoration="underline"
            data-testid="plan-repo-pending-link"
          >
            {m.plan_repo_pending_view_repo()}
          </Link>
        </StatusBanner>
      )}

      {plan.docker && (
        <Box mb={4}>
          <DockerContainerBanner
            dockerCfg={plan.docker}
            containersByName={containersByName}
            paths={effectivePaths}
            showMounts
          />
        </Box>
      )}

      <TabsRoot defaultValue="tree" lazyMount unmountOnExit>
        <TabsList>
          <TabsTrigger value="tree" data-testid="view-tab-tree">
            {m.repo_tab_tree()}
          </TabsTrigger>
          <TabsTrigger value="list" data-testid="view-tab-list">
            {m.repo_tab_list()}
          </TabsTrigger>
        </TabsList>

        <TabsContent value="tree">
          <Box mb={2}>
            <OperationFilter
              types={FILTER_TYPES}
              activeTypes={activeTypes}
              onToggle={toggleType}
              onSelectAll={selectAll}
              onSelectNone={selectNone}
            />
          </Box>
          <OperationTreeView
            req={create(GetOperationsRequestSchema, {
              selector: {
                instanceId: config?.instance,
                repoGuid: repo.guid,
                repoId: isRepoPending ? repo.id : undefined,
                planId: plan.id!,
              },
              lastN: BigInt(MAX_OPERATION_HISTORY),
            })}
            isPlanView={true}
            filter={treeFilter}
          />
        </TabsContent>

        <TabsContent value="list">
          <Box mb={2}>
            <OperationFilter
              types={FILTER_TYPES}
              activeTypes={activeTypes}
              onToggle={toggleType}
              onSelectAll={selectAll}
              onSelectNone={selectNone}
            />
          </Box>
          <OperationListView
            req={create(GetOperationsRequestSchema, {
              selector: {
                instanceId: config?.instance,
                repoGuid: repo.guid,
                repoId: isRepoPending ? repo.id : undefined,
                planId: plan.id!,
              },
              lastN: BigInt(MAX_OPERATION_HISTORY),
            })}
            filter={listFilter}
            showDelete={true}
          />
        </TabsContent>
      </TabsRoot>
    </Box>
  );
};
