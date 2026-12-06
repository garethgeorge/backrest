import React from "react";
import { create } from "@bufbuild/protobuf";
import { Box, Flex, Heading } from "@chakra-ui/react";
import { FiEdit2 } from "react-icons/fi";
import { Plan } from "../../../gen/ts/v1/config_pb";
import {
  BackupRequestSchema,
  ClearHistoryRequestSchema,
  DoRepoTaskRequest_Task,
  DoRepoTaskRequestSchema,
  GetOperationsRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { useConfig } from "../../app/provider";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { useShowModal } from "../../components/common/ModalManager";
import { ResourceActionHeader } from "../../components/common/ResourceActionHeader";
import { Button } from "../../components/ui/button";
import { MenuItem } from "../../components/ui/menu";
import {
  TabsContent,
  TabsList,
  TabsRoot,
  TabsTrigger,
} from "../../components/ui/tabs";
import { MAX_OPERATION_HISTORY } from "../../constants";
import * as m from "../../paraglide/messages";
import { OperationListView } from "../operations/OperationListView";
import { OperationTreeView } from "../operations/OperationTreeView";

export const PlanView = ({ plan }: React.PropsWithChildren<{ plan: Plan }>) => {
  const [config] = useConfig();
  const showModal = useShowModal();
  const repo = config?.repos.find((r) => r.id === plan.repo);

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
      alerts.info(m.repo_info_unlocking());
      await backrestService.doRepoTask(
        create(DoRepoTaskRequestSchema, {
          repoId: plan.repo!,
          task: DoRepoTaskRequest_Task.UNLOCK,
        }),
      );
      alerts.success(m.repo_success_unlocked());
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
    showModal(<AddPlanModal template={plan} />);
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
          <FiEdit2 />
          {m.app_menu_edit_plan()}
        </Button>
      </Flex>
    );
  }

  return (
    <Box>
      <ResourceActionHeader
        title={plan.id}
        secondaryAction={
          <Button
            variant="outline"
            onClick={handleEditPlan}
            data-testid="plan-edit"
          >
            <FiEdit2 />
            {m.app_menu_edit_plan()}
          </Button>
        }
        primaryLabel={m.plan_button_backup()}
        onPrimaryClick={handleBackupNow}
        primaryTestId="plan-backup-now"
        menuItems={
          <>
            <MenuItem value="dry-run-backup" onClick={handleDryRunBackup}>
              {m.op_type_dry_run_backup()}
            </MenuItem>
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
            <MenuItem value="clear-history" onClick={handleClearErrorHistory}>
              {m.plan_button_clear_history()}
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
        </TabsList>

        <TabsContent value="tree">
          <OperationTreeView
            req={create(GetOperationsRequestSchema, {
              selector: {
                instanceId: config?.instance,
                repoGuid: repo.guid,
                planId: plan.id!,
              },
              lastN: BigInt(MAX_OPERATION_HISTORY),
            })}
            isPlanView={true}
          />
        </TabsContent>

        <TabsContent value="list">
          <Heading size="md" mb={4}>
            {m.repo_history_title()}
          </Heading>
          <OperationListView
            req={create(GetOperationsRequestSchema, {
              selector: {
                instanceId: config?.instance,
                repoGuid: repo.guid,
                planId: plan.id!,
              },
              lastN: BigInt(MAX_OPERATION_HISTORY),
            })}
            showDelete={true}
          />
        </TabsContent>
      </TabsRoot>
    </Box>
  );
};
