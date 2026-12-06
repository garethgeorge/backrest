import React, { Suspense } from "react";
import { create } from "@bufbuild/protobuf";
import { Box, Heading } from "@chakra-ui/react";
import {
  DoRepoTaskRequest_Task,
  DoRepoTaskRequestSchema,
  GetOperationsRequestSchema,
  OpSelectorSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { useConfig } from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import { ResourceActionHeader } from "../../components/common/ResourceActionHeader";
import { MenuItem } from "../../components/ui/menu";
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

const StatsPanel = React.lazy(() => import("../dashboard/StatsPanel"));

export const RepoView = ({
  repo,
}: React.PropsWithChildren<{ repo: RepoProps }>) => {
  const [config] = useConfig();
  const showModal = useShowModal();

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
      alerts.info(m.repo_info_unlocking());
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.UNLOCK,
        }),
      );
      alerts.success(m.repo_success_unlocked());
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
    try {
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: repo.id!,
          task: DoRepoTaskRequest_Task.FORGET,
        }),
      );
    } catch (e: any) {
      alerts.error(formatErrorAlert(e, m.repo_error_forget()));
    }
  };

  // Gracefully handle deletions by checking if the repo is still in the config.
  const repoInConfig = config?.repos?.find((r) => r.id === repo.id);
  // Memoize the operations request so its identity is stable across unrelated
  // re-renders; a fresh protobuf per render cascaded into OperationTreeView
  // re-renders and full tree remounts.
  const repoGuid = (repoInConfig ?? repo).guid;
  const operationsReq = React.useMemo(
    () =>
      create(GetOperationsRequestSchema, {
        selector: {
          repoGuid,
        },
        lastN: BigInt(MAX_OPERATION_HISTORY),
      }),
    [repoGuid],
  );
  if (!repoInConfig) {
    return (
      <Box>
        {m.repo_deleted_message()}
        <Box as="pre" p={2} bg="bg.muted" borderRadius="md" overflowX="auto">
          {JSON.stringify(config, null, 2)}
        </Box>
      </Box>
    );
  }
  repo = repoInConfig;

  return (
    <Box>
      <ResourceActionHeader
        title={repo.id}
        primaryLabel={m.repo_button_index()}
        onPrimaryClick={handleIndexNow}
        menuItems={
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
            <MenuItem value="unlock" onClick={handleUnlockNow}>
              {m.repo_button_unlock()}
            </MenuItem>
            <MenuItem value="prune" onClick={handlePruneNow}>
              {m.repo_button_prune()}
            </MenuItem>
            {repoInConfig.forgetPolicy && (
              <MenuItem value="forget" onClick={handleForgetNow}>
                {m.repo_button_forget()}
              </MenuItem>
            )}
            <MenuItem value="check" onClick={handleCheckNow}>
              {m.repo_button_check()}
            </MenuItem>
            <MenuItem value="stats" onClick={handleStatsNow}>
              {m.repo_button_stats()}
            </MenuItem>
          </>
        }
      />

      <TabsRoot defaultValue="tree" lazyMount>
        <TabsList>
          <TabsTrigger value="tree" data-testid="view-tab-tree">
            {m.repo_tab_tree()}
          </TabsTrigger>
          <TabsTrigger value="list" data-testid="view-tab-list">
            {m.repo_tab_list()}
          </TabsTrigger>
          <TabsTrigger value="stats" data-testid="view-tab-stats">
            {m.op_type_stats()}
          </TabsTrigger>
        </TabsList>

        <TabsContent value="tree">
          <OperationTreeView req={operationsReq} />
        </TabsContent>

        <TabsContent value="list">
          <Heading size="md" mb={4}>
            {m.repo_history_title()}
          </Heading>
          <OperationListView
            req={operationsReq}
            showPlan={true}
            showDelete={true}
          />
        </TabsContent>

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
      </TabsRoot>
    </Box>
  );
};
