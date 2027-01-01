import React, { Suspense, useCallback, useState } from "react";
import { create } from "@bufbuild/protobuf";
import { Box, Code, Flex, Stack, Text } from "@chakra-ui/react";
import { FiAlertTriangle, FiClock, FiEdit2, FiEye } from "react-icons/fi";
import { Repo_Engine } from "../../../gen/ts/v1/config_pb";
import {
  DoRepoTaskRequest_Task,
  DoRepoTaskRequestSchema,
  GetOperationsRequestSchema,
  OpSelectorSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import {
  canMutateConfig,
  isEngineAvailable,
  useCapabilities,
  useConfig,
} from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { FormModal } from "../../components/common/FormModal";
import { useShowModal } from "../../components/common/ModalManager";
import { ResourceActionHeader } from "../../components/common/ResourceActionHeader";
import { StatusBanner } from "../../components/common/StatusBanner";
import { StatusPill } from "../../components/common/StatusPill";
import { Button } from "../../components/ui/button";
import { MenuItem, MenuSeparator } from "../../components/ui/menu";
import {
  TabsContent,
  TabsList,
  TabsRoot,
  TabsTrigger,
} from "../../components/ui/tabs";
import { MAX_OPERATION_HISTORY } from "../../constants";
import * as m from "../../paraglide/messages";
import { RepoProps } from "../../state/peerStates";
import { OperationListView } from "../operations/OperationListView";
import { OperationTreeView } from "../operations/OperationTreeView";
import { formatRetentionSummary, formatScheduleSummary } from "../plans/PlanView";
import {
  DisplayType,
  FlowDisplayInfo,
  getTypeForDisplay,
} from "../../api/flowDisplayAggregator";
import { Operation } from "../../../gen/ts/v1/operations_pb";
import { OperationFilter } from "../operations/OperationFilter";

const StatsPanel = React.lazy(() => import("../dashboard/StatsPanel"));

const FILTER_TYPES = [
  DisplayType.BACKUP,
  DisplayType.BACKUP_DRYRUN,
  DisplayType.SNAPSHOT,
  DisplayType.FORGET,
  DisplayType.PRUNE,
  DisplayType.CHECK,
  DisplayType.UNLOCK,
  DisplayType.INITIALIZE,
  DisplayType.RESTORE,
  DisplayType.STATS,
  DisplayType.RUNHOOK,
  DisplayType.RUNCOMMAND,
];

export const RepoView = ({
  repo,
}: React.PropsWithChildren<{ repo: RepoProps }>) => {
  const [config] = useConfig();
  const capabilities = useCapabilities();
  const configMutable = canMutateConfig(capabilities);
  const rusticAvailable = isEngineAvailable(capabilities, Repo_Engine.RUSTIC);
  const showModal = useShowModal();
  const [confirmForgetOpen, setConfirmForgetOpen] = React.useState(false);
  const [forgetLoading, setForgetLoading] = React.useState(false);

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

  const handleIndexNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.INDEX_SNAPSHOTS,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_index()));
    }
  };

  const handleUnlockNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.UNLOCK,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_unlock()));
    }
  };

  const handleStatsNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.STATS,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_stats()));
    }
  };

  const handlePruneNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.PRUNE,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_prune()));
    }
  };

  const handleCheckNow = async () => {
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.CHECK,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_check()));
    }
  };

  const handleForgetNow = async () => {
    setForgetLoading(true);
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.FORGET,
        }),
      );
      setConfirmForgetOpen(false);
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_forget()));
    } finally {
      setForgetLoading(false);
    }
  };

  // Gracefully handle deletions by checking if the repo is still in the config.
  const repoInConfig = config?.repos?.find((r) => r.id === repo.id);
  // Memoize the operations request so its identity is stable across unrelated
  // re-renders; a fresh protobuf per render cascaded into OperationTreeView
  // re-renders and full tree remounts.
  const targetRepo = repoInConfig ?? repo;
  const repoGuid = targetRepo.guid;
  const repoId = targetRepo.id;
  const isPending = !repoGuid;
  const instanceId = config?.instance;
  const operationsReq = React.useMemo(
    () =>
      create(GetOperationsRequestSchema, {
        selector: isPending
          ? {
              instanceId,
              repoGuid: "",
              repoId,
            }
          : {
              repoGuid,
            },
        lastN: BigInt(MAX_OPERATION_HISTORY),
      }),
    [isPending, instanceId, repoGuid, repoId],
  );
  if (!repoInConfig) {
    return <Box>{m.repo_deleted_message()}</Box>;
  }
  repo = repoInConfig;
  const isRustic = repo.engine === Repo_Engine.RUSTIC;

  const handleEditRepo = async () => {
    const { AddRepoModal } = await import("./AddRepoModal");
    showModal(<AddRepoModal template={repoInConfig} />);
  };

  const linkedPlansCount =
    config?.plans.filter((p) => p.repo === repoInConfig.id).length ?? 0;
  const pruneSchedule = formatScheduleSummary(
    repoInConfig.prunePolicy?.schedule,
  );
  const checkSchedule = formatScheduleSummary(
    repoInConfig.checkPolicy?.schedule,
  );
  const forgetScheduleEnabled = Boolean(repoInConfig.forgetPolicy?.schedule?.schedule.case) && repoInConfig.forgetPolicy?.schedule?.schedule.case !== "disabled";
  const forgetSchedule = forgetScheduleEnabled ? formatScheduleSummary(repoInConfig.forgetPolicy!.schedule) : null;
  const forgetRetentionSummary = formatRetentionSummary(repoInConfig.forgetPolicy?.retention);
  const canRunForget = forgetScheduleEnabled && Boolean(repoInConfig.forgetPolicy?.retention?.policy.case);
  const hookCount = repoInConfig.hooks?.length ?? 0;

  return (
    <Box>
      <ResourceActionHeader
        title={repoInConfig.id}
        secondaryAction={
          <Button
            variant="outline"
            onClick={handleEditRepo}
            data-testid="repo-edit"
          >
            {configMutable ? <FiEdit2 /> : <FiEye />}
            {configMutable ? m.app_menu_edit_repo() : m.app_menu_view_repo()}
          </Button>
        }
        primaryLabel={isPending ? undefined : m.repo_button_index()}
        onPrimaryClick={isPending ? undefined : handleIndexNow}
        metadata={
          <>
            {isPending && (
              <StatusPill size="xs" tone="warn" icon={<FiClock />}>
                {m.repo_badge_pending_initialization()}
              </StatusPill>
            )}
            {isRustic && (
              <StatusPill size="xs" tone="warn">
                {m.repo_badge_rustic_experimental()}
              </StatusPill>
            )}
            <Code
              fontSize="xs"
              maxW="320px"
              minW={0}
              truncate
              title={repoInConfig.uri}
            >
              {repoInConfig.uri}
            </Code>
            <StatusPill size="xs" tone="neutral">
              {linkedPlansCount === 1
                ? m.repo_metadata_plan_one()
                : m.repo_metadata_plans({ count: linkedPlansCount })}
            </StatusPill>
            {pruneSchedule && (
              <StatusPill size="xs" tone="neutral">
                {m.repo_metadata_prune({ schedule: pruneSchedule })}
              </StatusPill>
            )}
            {checkSchedule && (
              <StatusPill size="xs" tone="neutral">
                {m.repo_metadata_check({ schedule: checkSchedule })}
              </StatusPill>
            )}
            {forgetSchedule && (
              <StatusPill size="xs" tone="neutral">
                {m.repo_metadata_forget({ schedule: forgetSchedule })}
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
          isPending ? undefined : (
            <>
              <MenuItem
                value="run-command"
                onClick={async () => {
                  const { RunCommandModal } =
                    await import("../operations/RunCommandModal");
                  showModal(<RunCommandModal repo={repo} />);
                }}
              >
                {m.op_type_run_command()}
              </MenuItem>
              {!isRustic && (
                <MenuItem value="unlock" onClick={handleUnlockNow}>
                  {m.repo_button_unlock()}
                </MenuItem>
              )}
              <MenuItem value="prune" onClick={handlePruneNow}>
                {m.repo_button_prune()}
              </MenuItem>
              <MenuItem value="check" onClick={handleCheckNow}>
                {m.repo_button_check()}
              </MenuItem>
              <MenuItem value="stats" onClick={handleStatsNow}>
                {m.repo_button_stats()}
              </MenuItem>
              {canRunForget && (
                <>
                  <MenuSeparator />
                  <MenuItem
                    value="forget"
                    onClick={() => setConfirmForgetOpen(true)}
                    color="fg.error"
                  >
                    {m.repo_button_forget()}
                  </MenuItem>
                </>
              )}
            </>
          )
        }
      />

      {isPending && (
        <StatusBanner
          status="warning"
          icon={<FiClock />}
          mb={4}
          data-testid="repo-pending-banner"
        >
          <Text fontWeight="semibold">{m.repo_pending_banner_title()}</Text>
          <Text mt={1}>
            {configMutable
              ? m.repo_pending_banner_body_mutable()
              : m.repo_pending_banner_body_readonly()}
          </Text>
        </StatusBanner>
      )}

      {isRustic && !rusticAvailable && (
        <StatusBanner
          status="warning"
          icon={<FiAlertTriangle />}
          mb={4}
          data-testid="repo-rustic-unavailable"
        >
          {m.add_repo_modal_warning_rustic_unavailable()}
        </StatusBanner>
      )}

      <TabsRoot defaultValue="tree" lazyMount unmountOnExit>
        <TabsList>
          <TabsTrigger value="tree" data-testid="view-tab-tree">
            {m.repo_tab_tree()}
          </TabsTrigger>
          <TabsTrigger value="list" data-testid="view-tab-list">
            {m.repo_tab_list()}
          </TabsTrigger>
          {!isPending && (
            <TabsTrigger value="stats" data-testid="view-tab-stats">
              {m.op_type_stats()}
            </TabsTrigger>
          )}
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
          <OperationTreeView req={operationsReq} filter={treeFilter} />
        </TabsContent>

        <TabsContent value="list">
          <Flex mb={2} align="center" justify="flex-start" wrap="wrap">
            <OperationFilter
              types={FILTER_TYPES}
              activeTypes={activeTypes}
              onToggle={toggleType}
              onSelectAll={selectAll}
              onSelectNone={selectNone}
            />
          </Flex>
          <OperationListView
            req={operationsReq}
            filter={listFilter}
            showPlan={true}
            showDelete={true}
          />
        </TabsContent>

        {!isPending && (
          <TabsContent value="stats">
            <Suspense fallback={<div>{m.loading()}</div>}>
              <StatsPanel
                selector={create(OpSelectorSchema, {
                  repoGuid: repo.guid,
                  instanceId: config?.instance,
                })}
              />
            </Suspense>
          </TabsContent>
        )}
      </TabsRoot>
      {confirmForgetOpen && (
        <FormModal
          isOpen={confirmForgetOpen}
          onClose={() => !forgetLoading && setConfirmForgetOpen(false)}
          title={m.repo_forget_confirm_title()}
          size="md"
          footer={
            <>
              <Button variant="ghost" disabled={forgetLoading} onClick={() => setConfirmForgetOpen(false)}>
                {m.button_cancel()}
              </Button>
              <Button colorPalette="red" loading={forgetLoading} data-testid="repo-forget-confirm" onClick={handleForgetNow}>
                {m.repo_button_forget()}
              </Button>
            </>
          }
        >
          <Stack gap={3}>
            <Text>{m.repo_forget_confirm_message({ repo: repoInConfig.id })}</Text>
            {forgetRetentionSummary && <Code p={2} borderRadius="md" fontSize="sm">{forgetRetentionSummary}</Code>}
          </Stack>
        </FormModal>
      )}
    </Box>
  );
};
