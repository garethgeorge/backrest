import React, { useEffect, useState } from "react";
import {
  Operation,
  OperationForget,
  OperationInitialize,
  OperationInitialize_Action,
  OperationRestore,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import { HeavyAccordion } from "../../components/common/HeavyAccordion";
import {
  Button,
  GridItem,
  Box,
  Flex,
  Text,
  Stack,
  SimpleGrid,
  Code,
  IconButton,
  Table,
} from "@chakra-ui/react";
import {
  MenuRoot,
  MenuTrigger,
  MenuContent,
  MenuItem,
} from "../../components/ui/menu";
import { FiFileText, FiMoreVertical, FiTrash2 } from "react-icons/fi";
import { ProgressBar, ProgressRoot } from "../../components/ui/progress";

import {
  BackupProgressEntry,
  BackupProgressEntrySchema,
  ResticSnapshot,
} from "../../../gen/ts/v1/restic_pb";
import { EnumSelector, EnumOption } from "../../components/common/EnumSelector";
import { SnapshotBrowser } from "../repositories/SnapshotBrowser";
import {
  clampPercent,
  formatBytes,
  formatDuration,
  formatTime,
  normalizeSnapshotId,
} from "../../lib/formatting";
import { triggerDownload } from "../../lib/browserUtil";
import {
  ClearHistoryRequestSchema,
  DiffChange,
  DiffEntry,
  DiffSnapshotRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService, backrestUIService } from "../../api/client";
import { useShowModal } from "../../components/common/ModalManager";
import { alerts } from "../../components/common/Alerts";
import {
  displayTypeToString,
  getTypeForDisplay,
  nameForStatus,
} from "../../api/flowDisplayAggregator";
import { OperationIcon } from "./OperationIcon";
import { LogView } from "../../components/common/LogView";
import {
  pillToneForOpStatus,
  StatusPill,
} from "../../components/common/StatusPill";

import { create, toJsonString } from "@bufbuild/protobuf";
import { useConfig, useReposByGuid } from "../../app/provider";
import {
  cancelOperation,
  ConfirmMenuItem,
  HookRunList,
  OperationDisplayMessage,
  showOperationLogsModal,
} from "./HookRunList";
import * as m from "../../paraglide/messages";

export const OperationRow = ({
  operation,
  showPlan,
  hookOperations,
  showDelete,
  inFlowContext,
}: React.PropsWithoutRef<{
  operation: Operation;
  alertApi?: any; // Toaster doesn't need passing, but keeping for compatibility for now
  showPlan?: boolean;
  hookOperations?: Operation[];
  showDelete?: boolean;
  inFlowContext?: boolean;
}>) => {
  const [config] = useConfig();
  const showModal = useShowModal();
  const reposByGuid = useReposByGuid();
  const displayType = getTypeForDisplay(operation);

  // The operation's repoId reflects the repo's name when the operation was
  // recorded, which may be stale if the repo was removed and re-added under a
  // different name. Resolve the current repoId from the stable repoGuid so that
  // actions (e.g. browsing files, restoring) target the repo as it exists now.
  const currentRepoId =
    (operation.repoGuid
      ? reposByGuid.get(operation.repoGuid)?.id
      : undefined) ?? operation.repoId;

  const doDelete = async () => {
    try {
      await backrestService.clearHistory(
        create(ClearHistoryRequestSchema, {
          selector: {
            ids: [operation.id!],
          },
          onlyFailed: false,
        }),
      );
      alerts.success(m.op_row_deleted_success());
    } catch (e: any) {
      alerts.error(m.op_row_deleted_error() + e.message);
    }
  };

  const opName = displayTypeToString(displayType);
  const statusName = nameForStatus(operation.status);
  const durationMs = Number(
    operation.unixTimeEndMs - operation.unixTimeStartMs,
  );
  const showInstance =
    !!operation.instanceId &&
    !!config &&
    (!!config.multihost?.authorizedClients?.length ||
      operation.instanceId !== config.instance);

  // --- Menu Items Logic ---
  const menuItems: React.ReactNode[] = [];

  if (operation.logref) {
    menuItems.push(
      <MenuItem
        key="logs"
        value="logs"
        onClick={() => showOperationLogsModal(showModal, operation, opName)}
      >
        <FiFileText /> {m.op_row_view_logs()}
      </MenuItem>,
    );
  }

  if (
    operation.status === OperationStatus.STATUS_INPROGRESS ||
    operation.status === OperationStatus.STATUS_PENDING
  ) {
    menuItems.push(
      <ConfirmMenuItem
        key="cancel"
        value="cancel"
        onConfirm={() => cancelOperation(operation.id!)}
        confirmText={m.op_row_confirm_cancel()}
        color="fg.error"
        data-testid="operation-cancel"
      >
        {m.op_row_cancel_op()}
      </ConfirmMenuItem>,
    );
  } else if (showDelete) {
    menuItems.push(
      <ConfirmMenuItem
        key="delete"
        value="delete"
        onConfirm={doDelete}
        confirmText={m.op_row_confirm_delete()}
        color="fg.error"
      >
        <FiTrash2 /> {m.op_row_delete()}
      </ConfirmMenuItem>,
    );
  }

  const bodyItems: {
    key: string;
    label: string;
    badge?: React.ReactNode;
    children: React.ReactNode;
    testId?: string;
  }[] = [];
  const expandedBodyItems: string[] = [];

  const addOutputBodyItem = (
    key: string,
    label: string,
    outputLogref?: string,
    legacyOutput?: string,
  ) => {
    if (!outputLogref && !legacyOutput) {
      return;
    }
    expandedBodyItems.push(key);
    bodyItems.push({
      key,
      label,
      children: outputLogref ? (
        <LogView logref={outputLogref} />
      ) : (
        <pre>{legacyOutput}</pre>
      ),
    });
  };

  if (operation.op.case === "operationBackup") {
    if (operation.status === OperationStatus.STATUS_INPROGRESS) {
      expandedBodyItems.push("details");
    }
    const backupOp = operation.op.value;
    bodyItems.push({
      key: "details",
      label: m.op_row_backup_details(),
      children: (
        <BackupOperationStatus
          status={backupOp.lastStatus}
          dryRun={backupOp.dryRun}
        />
      ),
    });

    if (backupOp.errors.length > 0) {
      bodyItems.push({
        key: "errors",
        label: m.op_row_item_errors(),
        children: (
          <Table.Root size="sm" variant="outline">
            <Table.Header>
              <Table.Row>
                <Table.ColumnHeader>
                  {m.op_row_error_message()}
                </Table.ColumnHeader>
              </Table.Row>
            </Table.Header>
            <Table.Body>
              {backupOp.errors.map((e, idx) => (
                <Table.Row key={idx}>
                  <Table.Cell verticalAlign="top">
                    {e.message || e.item}
                  </Table.Cell>
                </Table.Row>
              ))}
            </Table.Body>
          </Table.Root>
        ),
      });
    }
  } else if (
    operation.op.case === "operationIndexSnapshot" &&
    operation.op.value.snapshot
  ) {
    expandedBodyItems.push("details");
    const snapshotOp = operation.op.value;
    bodyItems.push({
      key: "details",
      label: m.op_row_details(),
      children: (
        <SnapshotDetails
          snapshot={snapshotOp.snapshot!}
          repoId={currentRepoId}
        />
      ),
    });
    bodyItems.push({
      key: "browser",
      label: m.op_row_snapshot_browser(),

      children: (
        <SnapshotBrowser
          snapshotId={snapshotOp.snapshot!.id}
          snapshotOpId={operation.id}
          repoId={currentRepoId}
          planId={operation.planId}
          snapshotPaths={snapshotOp.snapshot!.paths}
        />
      ),
    });
  } else if (operation.op.case === "operationForget") {
    const forgetOp = operation.op.value;
    if (
      (forgetOp.forget?.length || 0) > 0 ||
      operation.status !== OperationStatus.STATUS_SUCCESS
    ) {
      expandedBodyItems.push("forgot");
    }
    bodyItems.push({
      key: "forgot",
      label: m.op_row_removed_snapshots({
        count: forgetOp.forget?.length || 0,
      }),
      children: <ForgetOperationDetails forgetOp={forgetOp} />,
    });
  } else if (operation.op.case === "operationPrune") {
    const prune = operation.op.value;
    addOutputBodyItem(
      "prune",
      m.op_row_prune_output(),
      prune.outputLogref,
      prune.output,
    );
  } else if (operation.op.case === "operationCheck") {
    const check = operation.op.value;
    addOutputBodyItem(
      "check",
      m.op_row_check_output(),
      check.outputLogref,
      check.output,
    );
  } else if (operation.op.case === "operationUnlock") {
    addOutputBodyItem(
      "unlock",
      m.op_row_unlock_output(),
      operation.op.value.outputLogref,
    );
  } else if (operation.op.case === "operationInitialize") {
    const initOp = operation.op.value;
    if (
      !initOp.errorMessage &&
      (initOp.action === OperationInitialize_Action.INITIALIZED ||
        initOp.action === OperationInitialize_Action.CONNECTED_EXISTING)
    ) {
      expandedBodyItems.push("details");
      bodyItems.push({
        key: "details",
        label: m.op_row_initialize_details(),
        children: (
          <InitializeOperationDetails operation={operation} initOp={initOp} />
        ),
      });
    }
    addOutputBodyItem(
      "initialize",
      m.op_row_initialize_output(),
      initOp.outputLogref,
    );
  } else if (operation.op.case === "operationRunCommand") {
    const run = operation.op.value;
    if (run.outputSizeBytes < 64 * 1024) {
      expandedBodyItems.push("run");
    }
    bodyItems.push({
      key: "run",
      label:
        m.op_row_command_output() +
        (run.outputSizeBytes > 0
          ? ` (${formatBytes(Number(run.outputSizeBytes))})`
          : ""),
      children: (
        <>
          <LogView logref={run.outputLogref} />
        </>
      ),
    });
  } else if (operation.op.case === "operationRestore") {
    expandedBodyItems.push("restore");
    bodyItems.push({
      key: "restore",
      label: m.op_row_restore_details(),
      children: <RestoreOperationStatus operation={operation} />,
    });
  } else if (operation.op.case === "operationRunHook") {
    if (operation.logref) {
      if (operation.status === OperationStatus.STATUS_INPROGRESS) {
        expandedBodyItems.push("logref");
      }
      bodyItems.push({
        key: "logref",
        label: m.op_row_hook_output(),
        children: <LogView logref={operation.logref} />,
      });
    }
  }

  if (hookOperations && hookOperations.length > 0) {
    const failedCount = hookOperations.filter(
      (op) =>
        op.status === OperationStatus.STATUS_ERROR ||
        op.status === OperationStatus.STATUS_WARNING,
    ).length;

    bodyItems.push({
      key: "hookOperations",
      label: m.op_row_hooks_triggered(),
      badge: (
        <Flex align="center" gap={1.5}>
          <StatusPill size="xs" tone="neutral">
            {hookOperations.length}
          </StatusPill>
          {failedCount > 0 && (
            <StatusPill size="xs" tone="error">
              {m.hooks_summary_failed({ count: failedCount })}
            </StatusPill>
          )}
        </Flex>
      ),
      testId: "hooks-triggered",
      children: <HookRunList operations={hookOperations} />,
    });

    for (const op of hookOperations) {
      if (op.status !== OperationStatus.STATUS_SUCCESS) {
        expandedBodyItems.push("hookOperations");
        break;
      }
    }
  }

  const initErrorOp =
    operation.op.case === "operationInitialize" &&
    operation.op.value.errorMessage
      ? operation.op.value
      : undefined;

  return (
    <Box
      className="backrest visible-on-hover"
      data-testid="operation-row"
      data-op-type={opName}
      data-status={statusName}
      borderWidth="1px"
      borderRadius="md"
      bg="bg.panel"
      _hover={{ borderColor: "border.emphasized" }}
    >
      <Box p={3}>
        <Flex align="center" gap={3}>
          <OperationIcon type={displayType} status={operation.status} />
          <Flex align="center" gap={2} wrap="wrap" flex={1} minW={0}>
            <Text fontSize="sm" fontWeight="semibold">
              {opName}
            </Text>
            <StatusPill size="xs" tone={pillToneForOpStatus(operation.status)}>
              {statusName}
            </StatusPill>
            {showPlan && (
              <StatusPill size="xs" tone="mono">
                {operation.planId === "_system_"
                  ? m.resource_metadata_system()
                  : operation.planId}
              </StatusPill>
            )}
            {showPlan && showInstance && (
              <StatusPill size="xs" tone="neutral">
                {operation.instanceId}
              </StatusPill>
            )}
            {!inFlowContext && (
              <Text fontSize="xs" color="fg.muted">
                {formatTime(Number(operation.unixTimeStartMs))}
              </Text>
            )}
            {durationMs > 100 && (
              <Text
                fontSize="xs"
                color="fg.muted"
                fontVariantNumeric="tabular-nums"
              >
                {formatDuration(durationMs)}
              </Text>
            )}
          </Flex>
          {menuItems.length > 0 && (
            <MenuRoot>
              <MenuTrigger asChild>
                <IconButton
                  variant="ghost"
                  size="sm"
                  aria-label={m.operation_row_actions()}
                  data-testid="operation-row-actions"
                >
                  <FiMoreVertical />
                </IconButton>
              </MenuTrigger>
              <MenuContent>{menuItems}</MenuContent>
            </MenuRoot>
          )}
        </Flex>

        {initErrorOp ? (
          <InitializeOperationDetails
            operation={operation}
            initOp={initErrorOp}
          />
        ) : (
          <OperationDisplayMessage
            message={operation.displayMessage}
            status={operation.status}
          />
        )}

        {bodyItems.length > 0 && (
          <Box mt={2} pl={2}>
            <HeavyAccordion
              items={bodyItems}
              defaultExpanded={expandedBodyItems}
            />
          </Box>
        )}
      </Box>
    </Box>
  );
};

const StatCell = ({
  label,
  value,
}: {
  label: React.ReactNode;
  value: React.ReactNode;
}) => (
  <Box minW={0}>
    <Text fontSize="xs" fontWeight="medium" color="fg.muted">
      {label}
    </Text>
    <Text fontSize="sm" fontWeight="semibold" fontVariantNumeric="tabular-nums">
      {value}
    </Text>
  </Box>
);

const DIFF_PARENT = "__parent__";

const changeColor = (change: DiffChange) => {
  switch (change) {
    case DiffChange.ADDED:
      return "green.500";
    case DiffChange.REMOVED:
      return "red.500";
    case DiffChange.MODIFIED:
      return "yellow.500";
    default:
      return "gray.500";
  }
};

const SnapshotDetails = ({
  snapshot,
  repoId,
}: {
  snapshot: ResticSnapshot;
  repoId: string;
}) => {
  const summary = snapshot.summary;
  const [diff, setDiff] = useState<DiffEntry[] | null>(null);
  const [loading, setLoading] = useState(false);
  // Snapshot to compare against; DIFF_PARENT means the snapshot's own parent.
  const [compareWith, setCompareWith] = useState<string>(DIFF_PARENT);
  const [otherSnapshots, setOtherSnapshots] = useState<ResticSnapshot[] | null>(
    null,
  );
  const [loadingSnapshots, setLoadingSnapshots] = useState(false);

  const fromId = compareWith === DIFF_PARENT ? snapshot.parent : compareWith;

  const loadOtherSnapshots = async () => {
    if (otherSnapshots !== null || loadingSnapshots) return;
    setLoadingSnapshots(true);
    try {
      const resp = await backrestService.listSnapshots({ repoId });
      setOtherSnapshots(
        resp.snapshots
          .filter((s) => s.id !== snapshot.id)
          .sort((a, b) => Number(b.unixTimeMs) - Number(a.unixTimeMs)),
      );
    } catch (e: any) {
      alerts.error(e.message || m.op_row_diff_failed());
    } finally {
      setLoadingSnapshots(false);
    }
  };

  const loadDiff = async () => {
    if (!fromId) return;
    setLoading(true);
    try {
      const resp = await backrestService.diffSnapshot(
        create(DiffSnapshotRequestSchema, {
          repoId,
          parentId: fromId,
          snapshotId: snapshot.id,
        }),
      );
      setDiff(resp.entries);
    } catch (e: any) {
      alerts.error(e.message || m.op_row_diff_failed());
    } finally {
      setLoading(false);
    }
  };

  const compareOptions: EnumOption<string>[] = [
    ...(snapshot.parent
      ? [{ value: DIFF_PARENT, label: m.op_row_compare_parent() }]
      : []),
    ...(otherSnapshots ?? []).map((s) => ({
      value: s.id!,
      label: `${normalizeSnapshotId(s.id!)} — ${formatTime(Number(s.unixTimeMs))}`,
    })),
  ];

  return (
    <>
      <Flex align="center" gap={2} wrap="wrap">
        <Text fontSize="xs" fontWeight="medium" color="fg.muted">
          {m.op_row_snapshot_id()}
        </Text>
        <StatusPill size="xs" tone="mono">
          {normalizeSnapshotId(snapshot.id!)}
        </StatusPill>
      </Flex>
      <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4} mt={3}>
        <GridItem colSpan={1} minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted">
            {m.op_row_user_host()}
          </Text>
          <Text
            fontSize="sm"
            fontWeight="semibold"
            minW={0}
            overflowWrap="break-word"
          >
            {snapshot.username}@{snapshot.hostname}
          </Text>
        </GridItem>
        <GridItem colSpan={{ base: 1, sm: 2 }} minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted" mb={1}>
            {m.op_row_tags()}
          </Text>
          {snapshot.tags.length > 0 ? (
            <Flex gap={1.5} wrap="wrap">
              {snapshot.tags.map((tag, idx) => (
                <StatusPill key={`${tag}-${idx}`} size="xs" tone="mono">
                  {tag}
                </StatusPill>
              ))}
            </Flex>
          ) : (
            <Text fontSize="sm" color="fg.muted">
              —
            </Text>
          )}
        </GridItem>
      </SimpleGrid>

      {snapshot.paths.length > 0 && (
        <Box mt={3} minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted" mb={1}>
            {m.op_row_paths()}
          </Text>
          <Flex gap={1.5} wrap="wrap">
            {snapshot.paths.map((p, idx) => (
              <StatusPill key={`${p}-${idx}`} size="xs" tone="mono">
                {p}
              </StatusPill>
            ))}
          </Flex>
        </Box>
      )}

      {summary && (
        <>
          <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4} mt={3}>
            <StatCell
              label={m.op_row_files_added()}
              value={summary.filesNew.toLocaleString()}
            />
            <StatCell
              label={m.op_row_files_changed()}
              value={summary.filesChanged.toLocaleString()}
            />
            <StatCell
              label={m.op_row_files_unmodified()}
              value={summary.filesUnmodified.toLocaleString()}
            />
          </SimpleGrid>
          <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4} mt={3}>
            <StatCell
              label={m.op_row_bytes_added()}
              value={formatBytes(Number(summary.dataAdded))}
            />
            <StatCell
              label={m.op_row_total_bytes()}
              value={formatBytes(Number(summary.totalBytesProcessed))}
            />
            <StatCell
              label={m.op_row_total_files()}
              value={summary.totalFilesProcessed.toLocaleString()}
            />
          </SimpleGrid>
        </>
      )}

      {(snapshot.parent ||
        otherSnapshots === null ||
        otherSnapshots.length > 0) && (
        <Box mt={4}>
          <Flex gap={2} align="center" wrap="wrap">
            <Button onClick={loadDiff} disabled={loading || !fromId}>
              {m.op_row_show_diff()}
            </Button>
            <Box
              minW="260px"
              onMouseEnter={loadOtherSnapshots}
              onFocus={loadOtherSnapshots}
            >
              <EnumSelector<string>
                value={compareWith}
                options={compareOptions}
                onChange={(v) => {
                  setCompareWith(v as string);
                  setDiff(null);
                }}
                placeholder={m.op_row_compare_with()}
                ariaLabel={m.op_row_compare_with()}
                disabled={loadingSnapshots}
              />
            </Box>
          </Flex>
          {diff !== null && (
            <Box
              mt={2}
              maxH="300px"
              overflowY="auto"
              borderWidth="1px"
              borderRadius="md"
              p={2}
            >
              {diff.length === 0 ? (
                <Text color="fg.muted">{m.op_row_no_changes()}</Text>
              ) : (
                <Stack gap={1}>
                  {diff.map((entry, idx) => (
                    <Text
                      key={idx}
                      fontSize="sm"
                      color={changeColor(entry.change)}
                      fontFamily="mono"
                    >
                      {entry.path}
                    </Text>
                  ))}
                </Stack>
              )}
            </Box>
          )}
        </Box>
      )}
    </>
  );
};

const RestoreOperationStatus = ({ operation }: { operation: Operation }) => {
  const restoreOp = operation.op.value as OperationRestore;
  const isDone = restoreOp.lastStatus?.messageType === "summary";
  const progress = clampPercent((restoreOp.lastStatus?.percentDone || 0) * 100);
  const lastStatus = restoreOp.lastStatus;

  return (
    <>
      <Stack gap={4} mb={4}>
        <Box>
          <Text fontWeight="medium" fontSize="xs" color="fg.muted" mb={1}>
            {m.op_row_restore_source()}
          </Text>
          <Code
            p={2}
            borderRadius="md"
            width="full"
            display="block"
            whiteSpace="pre-wrap"
          >
            {restoreOp.path}
          </Code>
        </Box>
        <Box>
          <Text fontWeight="medium" fontSize="xs" color="fg.muted" mb={1}>
            {m.op_row_restore_target()}
          </Text>
          <Code
            p={2}
            borderRadius="md"
            width="full"
            display="block"
            whiteSpace="pre-wrap"
          >
            {restoreOp.target}
          </Code>
        </Box>
      </Stack>

      {!isDone ? (
        <ProgressRoot value={progress} max={100} size="sm" mb={4}>
          <ProgressBar />
        </ProgressRoot>
      ) : null}

      {operation.status == OperationStatus.STATUS_SUCCESS ? (
        <Box mb={4}>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              backrestUIService
                .getDownloadURL({ opId: operation.id!, filePath: "" })
                .then((resp) => {
                  triggerDownload(resp.value);
                })
                .catch((e) => {
                  alerts.error(m.op_row_fetch_download_error() + e.message);
                });
            }}
          >
            {m.op_row_download_files()}
          </Button>
        </Box>
      ) : null}

      <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4}>
        <Box minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted" mb={1}>
            {m.op_row_snapshot_id()}
          </Text>
          <StatusPill size="xs" tone="mono">
            {normalizeSnapshotId(operation.snapshotId!)}
          </StatusPill>
        </Box>
        {lastStatus && (
          <>
            <StatCell
              label={m.op_row_bytes_done_total()}
              value={`${formatBytes(Number(lastStatus.bytesRestored))}/${formatBytes(Number(lastStatus.totalBytes))}`}
            />
            <StatCell
              label={m.op_row_files_done_total()}
              value={
                lastStatus.totalFiles === 0n &&
                lastStatus.filesRestored === 0n &&
                lastStatus.bytesRestored > 0n
                  ? "—"
                  : `${Number(lastStatus.filesRestored)}/${Number(lastStatus.totalFiles)}`
              }
            />
          </>
        )}
      </SimpleGrid>
    </>
  );
};

const BackupOperationStatus = ({
  status,
  dryRun,
}: {
  status?: BackupProgressEntry;
  dryRun?: boolean;
}) => {
  if (!status) {
    return <>{m.op_row_no_status()}</>;
  }

  if (status.entry.case === "status") {
    const st = status.entry.value;
    const progress =
      st.totalBytes > 0n
        ? clampPercent(
            Math.round((Number(st.bytesDone) / Number(st.totalBytes)) * 1000) /
              10,
          )
        : 0;
    return (
      <>
        <ProgressRoot value={progress} max={100} size="sm" mb={4}>
          <ProgressBar />
        </ProgressRoot>
        <SimpleGrid columns={{ base: 1, sm: 2 }} gap={4}>
          <StatCell
            label={m.op_row_bytes_done_total()}
            value={`${formatBytes(Number(st.bytesDone))} / ${formatBytes(Number(st.totalBytes))}`}
          />
          <StatCell
            label={m.op_row_files_done_total()}
            value={
              st.totalFiles === 0n && st.filesDone === 0n && st.bytesDone > 0n
                ? "—"
                : `${Number(st.filesDone).toLocaleString()} / ${Number(st.totalFiles).toLocaleString()}`
            }
          />
        </SimpleGrid>
        {st.currentFile && st.currentFile.length > 0 && (
          <Box mt={3}>
            <Text fontSize="xs" fontWeight="medium" color="fg.muted">
              {m.op_row_current_files()}
            </Text>
            <Code
              display="block"
              mt={1}
              p={2}
              borderRadius="md"
              fontSize="xs"
              whiteSpace="pre"
              overflowX="auto"
            >
              {st.currentFile.join("\n")}
            </Code>
          </Box>
        )}
      </>
    );
  } else if (status.entry.case === "summary") {
    const sum = status.entry.value;
    return (
      <>
        <Flex align="center" gap={2} wrap="wrap">
          <Text fontSize="xs" fontWeight="medium" color="fg.muted">
            {m.op_row_snapshot_id()}
          </Text>
          {sum.snapshotId !== "" && !dryRun ? (
            <StatusPill size="xs" tone="mono">
              {normalizeSnapshotId(sum.snapshotId!)}
            </StatusPill>
          ) : (
            <Text fontSize="sm" fontWeight="semibold">
              {m.op_row_no_snapshot()}
            </Text>
          )}
        </Flex>
        <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4} mt={3}>
          <StatCell
            label={m.op_row_files_added()}
            value={Number(sum.filesNew).toLocaleString()}
          />
          <StatCell
            label={m.op_row_files_changed()}
            value={Number(sum.filesChanged).toLocaleString()}
          />
          <StatCell
            label={m.op_row_files_unmodified()}
            value={Number(sum.filesUnmodified).toLocaleString()}
          />
        </SimpleGrid>
        <SimpleGrid columns={{ base: 1, sm: 3 }} gap={4} mt={3}>
          <StatCell
            label={m.op_row_bytes_added()}
            value={formatBytes(Number(sum.dataAdded))}
          />
          <StatCell
            label={m.op_row_total_bytes()}
            value={formatBytes(Number(sum.totalBytesProcessed))}
          />
          <StatCell
            label={m.op_row_total_files()}
            value={Number(sum.totalFilesProcessed).toLocaleString()}
          />
        </SimpleGrid>
      </>
    );
  } else {
    console.error("GOT UNEXPECTED STATUS: ", status);
    // Serialize via the proto helper: BackupProgressEntry carries int64 fields that
    // become BigInt, which raw JSON.stringify cannot serialize (it throws).
    return (
      <>
        {m.op_row_unexpected_status() +
          toJsonString(BackupProgressEntrySchema, status)}
      </>
    );
  }
};

const extractInitializeStatusNotes = (
  displayMessage: string | undefined,
  errorMessage: string,
): string[] => {
  if (!displayMessage) return [];
  const errLines = new Set(
    errorMessage
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean),
  );
  const notes: string[] = [];
  for (const rawLine of displayMessage.split("\n")) {
    const line = rawLine.trim();
    if (!line || errLines.has(line)) continue;
    if (/^(?:waiting for retry\b|note:)/i.test(line)) {
      notes.push(line);
    }
  }
  return notes;
};

const InitializeOperationDetails = ({
  operation,
  initOp,
}: {
  operation: Operation;
  initOp: OperationInitialize;
}) => {
  if (initOp.errorMessage) {
    const isError = operation.status === OperationStatus.STATUS_ERROR;
    const isPendingRetry = operation.status === OperationStatus.STATUS_PENDING;
    const metaLines = extractInitializeStatusNotes(
      operation.displayMessage,
      initOp.errorMessage,
    );

    return (
      <Box
        mt={2}
        px={3}
        py={2}
        borderRadius="sm"
        borderLeftWidth="3px"
        borderLeftColor={
          isError
            ? "red.fg"
            : isPendingRetry
              ? "orange.fg"
              : "border.emphasized"
        }
        bg={
          isError
            ? "red.subtle"
            : isPendingRetry
              ? "orange.subtle"
              : "bg.subtle"
        }
        data-testid="initialize-error-details"
      >
        <Flex align="flex-start" justify="space-between" gap={2} wrap="wrap">
          <Text
            fontSize="xs"
            whiteSpace="pre-wrap"
            overflowWrap="anywhere"
            flex="1"
            minW={0}
          >
            {initOp.errorMessage}
          </Text>
          {initOp.errorCode > 0 && (
            <StatusPill size="xs" tone="mono">
              {m.op_row_initialize_exit_code({ code: initOp.errorCode })}
            </StatusPill>
          )}
        </Flex>
        {initOp.repositoryUri && (
          <Flex align="center" gap={1.5} wrap="wrap" mt={1.5}>
            <Text fontSize="xs" fontWeight="medium" color="fg.muted">
              {m.op_row_initialize_repository()}
            </Text>
            <Code fontSize="xs" wordBreak="break-all">
              {initOp.repositoryUri}
            </Code>
          </Flex>
        )}
        {metaLines.length > 0 && (
          <Text
            fontSize="xs"
            color="fg.muted"
            mt={1.5}
            whiteSpace="pre-wrap"
            overflowWrap="anywhere"
          >
            {metaLines.join("\n")}
          </Text>
        )}
      </Box>
    );
  }

  const isInitialized =
    initOp.action === OperationInitialize_Action.INITIALIZED;
  const isConnectedExisting =
    initOp.action === OperationInitialize_Action.CONNECTED_EXISTING;

  if (!isInitialized && !isConnectedExisting) {
    return null;
  }

  return (
    <Stack gap={2.5} data-testid="initialize-success-details">
      <Flex align="center" gap={2} wrap="wrap">
        <StatusPill size="xs" tone={isInitialized ? "ok" : "info"}>
          {isInitialized
            ? m.op_row_initialize_action_initialized()
            : m.op_row_initialize_action_connected()}
        </StatusPill>
      </Flex>
      {initOp.repositoryId && (
        <Box minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted" mb={1}>
            {m.op_row_initialize_repository_id()}
          </Text>
          <StatusPill size="xs" tone="mono">
            <Box as="span" wordBreak="break-all">
              {initOp.repositoryId}
            </Box>
          </StatusPill>
        </Box>
      )}
      {initOp.repositoryUri && (
        <Box minW={0}>
          <Text fontSize="xs" fontWeight="medium" color="fg.muted" mb={1}>
            {m.op_row_initialize_repository()}
          </Text>
          <Code fontSize="xs" wordBreak="break-all">
            {initOp.repositoryUri}
          </Code>
        </Box>
      )}
    </Stack>
  );
};

const ForgetOperationDetails = ({
  forgetOp,
}: {
  forgetOp: OperationForget;
}) => {
  const removedSnapshots = forgetOp.forget || [];

  if (removedSnapshots.length === 0) {
    return (
      <Text color="fg.muted" fontStyle="italic">
        {m.op_row_removed_none()}
      </Text>
    );
  }

  return (
    <>
      <Table.Root size="sm" variant="outline">
        <Table.Header>
          <Table.Row>
            <Table.ColumnHeader>{m.op_row_removed_id_col()}</Table.ColumnHeader>
            <Table.ColumnHeader>
              {m.op_row_removed_time_col()}
            </Table.ColumnHeader>
          </Table.Row>
        </Table.Header>
        <Table.Body>
          {removedSnapshots.map((f) => (
            <Table.Row key={f.id}>
              <Table.Cell fontFamily="mono">
                {normalizeSnapshotId(f.id!)}
              </Table.Cell>
              <Table.Cell>{formatTime(Number(f.unixTimeMs))}</Table.Cell>
            </Table.Row>
          ))}
        </Table.Body>
      </Table.Root>
    </>
  );
};
