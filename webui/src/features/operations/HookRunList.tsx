import React, { useState } from "react";
import { create } from "@bufbuild/protobuf";
import {
  Box,
  Button,
  Collapsible,
  Flex,
  IconButton,
  Stack,
  Text,
} from "@chakra-ui/react";
import {
  FiChevronDown,
  FiFileText,
  FiMoreVertical,
} from "react-icons/fi";
import {
  Hook_Condition,
  Hook_Edge,
  Hook_Scope,
} from "../../../gen/ts/v1/config_pb";
import { Operation, OperationStatus } from "../../../gen/ts/v1/operations_pb";
import { CancelOperationRequestSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import {
  displayTypeToString,
  getTypeForDisplay,
  nameForStatus,
} from "../../api/flowDisplayAggregator";
import { hookEdgeLabel, hookScopeLabel } from "../../lib/hookLabels";
import { alerts } from "../../components/common/Alerts";
import { FormModal } from "../../components/common/FormModal";
import { LogView } from "../../components/common/LogView";
import { useShowModal } from "../../components/common/ModalManager";
import {
  pillToneForOpStatus,
  StatusPill,
} from "../../components/common/StatusPill";
import {
  MenuContent,
  MenuItem,
  MenuRoot,
  MenuTrigger,
} from "../../components/ui/menu";
import { formatDuration, formatTime } from "../../lib/formatting";
import * as m from "../../paraglide/messages";
import { OperationIcon } from "./OperationIcon";

/** MenuItem requiring a second click to confirm destructive/cancelling actions. */
export const ConfirmMenuItem = ({
  onConfirm,
  confirmText,
  children,
  ...props
}: {
  onConfirm: () => void;
  confirmText: React.ReactNode;
  children: React.ReactNode;
} & React.ComponentProps<typeof MenuItem>) => {
  const [needsConfirm, setNeedsConfirm] = useState(false);

  return (
    <MenuItem
      {...props}
      closeOnSelect={needsConfirm}
      onMouseLeave={() => setNeedsConfirm(false)}
      onClick={(e) => {
        if (!needsConfirm) {
          e.preventDefault();
          setNeedsConfirm(true);
        } else {
          onConfirm();
        }
      }}
    >
      {needsConfirm ? confirmText : children}
    </MenuItem>
  );
};

/** Opens a modal displaying the streamed log output for an operation. */
export const showOperationLogsModal = (
  showModal: (modal: React.ReactNode) => void,
  operation: Operation,
  opName: string,
) => {
  showModal(
    <FormModal
      size="large"
      title={m.op_row_logs_title({
        name: opName,
        time: formatTime(Number(operation.unixTimeStartMs)),
      })}
      isOpen={true}
      onClose={() => {
        showModal(null);
      }}
      closeOnInteractOutside={true}
      footer={null}
    >
      <LogView logref={operation.logref!} />
    </FormModal>,
  );
};

/** Cancels a pending or in-progress operation and notifies via alerts. */
export const cancelOperation = async (operationId: bigint) => {
  try {
    await backrestService.cancel(
      create(CancelOperationRequestSchema, { operationId }),
    );
    alerts.success(m.op_row_cancel_success());
  } catch (e: any) {
    alerts.error(m.op_row_cancel_error() + e.message);
  }
};

/** Styled callout strip for an operation's trimmed displayMessage. */
export const OperationDisplayMessage = ({
  message,
  status,
  compact = false,
}: {
  message?: string;
  status: OperationStatus;
  compact?: boolean;
}) => {
  const trimmed = message?.trim().replace(/\n{2,}/g, "\n");
  if (!trimmed) return null;

  const isError = status === OperationStatus.STATUS_ERROR;
  const isWarn =
    status === OperationStatus.STATUS_WARNING ||
    status === OperationStatus.STATUS_USER_CANCELLED;

  return (
    <Box
      mt={compact ? 1.5 : 2}
      px={compact ? 2.5 : 3}
      py={compact ? 1.5 : 2}
      borderRadius="sm"
      borderLeftWidth="3px"
      borderLeftColor={
        isError ? "red.fg" : isWarn ? "orange.fg" : "border.emphasized"
      }
      bg={isError ? "red.subtle" : isWarn ? "orange.subtle" : "bg.subtle"}
    >
      <Text fontSize="xs" whiteSpace="pre-wrap" overflowWrap="anywhere">
        {trimmed}
      </Text>
    </Box>
  );
};

const hookConditionLabel = (condition: Hook_Condition): string => {
  switch (condition) {
    case Hook_Condition.ANY_ERROR:
      return m.hook_cond_any_error();
    case Hook_Condition.SNAPSHOT_START:
      return m.hook_cond_snapshot_start();
    case Hook_Condition.SNAPSHOT_END:
      return m.hook_cond_snapshot_end();
    case Hook_Condition.SNAPSHOT_ERROR:
      return m.hook_cond_snapshot_error();
    case Hook_Condition.SNAPSHOT_WARNING:
      return m.hook_cond_snapshot_warning();
    case Hook_Condition.SNAPSHOT_SUCCESS:
      return m.hook_cond_snapshot_success();
    case Hook_Condition.SNAPSHOT_SKIPPED:
      return m.hook_cond_snapshot_skipped();
    case Hook_Condition.PRUNE_START:
      return m.hook_cond_prune_start();
    case Hook_Condition.PRUNE_ERROR:
      return m.hook_cond_prune_error();
    case Hook_Condition.PRUNE_SUCCESS:
      return m.hook_cond_prune_success();
    case Hook_Condition.CHECK_START:
      return m.hook_cond_check_start();
    case Hook_Condition.CHECK_ERROR:
      return m.hook_cond_check_error();
    case Hook_Condition.CHECK_SUCCESS:
      return m.hook_cond_check_success();
    case Hook_Condition.FORGET_START:
      return m.hook_cond_forget_start();
    case Hook_Condition.FORGET_ERROR:
      return m.hook_cond_forget_error();
    case Hook_Condition.FORGET_SUCCESS:
      return m.hook_cond_forget_success();
    default:
      return m.hook_cond_unknown();
  }
};

const formatHookName = (rawName: string | undefined, fallback: string) => {
  const trimmed = rawName?.trim();
  if (!trimmed) return fallback;
  const match = /^(.+?)\s+hook\s+(?:plan|repo)\/(.+?)\/hook\/(\d+)$/i.exec(
    trimmed,
  );
  if (match) {
    const [, kind, target, idx] = match;
    const capKind = kind.charAt(0).toUpperCase() + kind.slice(1);
    return `${capKind} · ${target} #${Number(idx) + 1}`;
  }
  return trimmed;
};

const isRedundantHookMessage = (trimmedMessage: string) =>
  !trimmedMessage.includes("\n") &&
  /^running\b.*\b(?:hook|triggered by)\b/i.test(trimmedMessage);

const HookRunItem = ({ op }: { op: Operation }) => {
  const showModal = useShowModal();
  const [outputOpen, setOutputOpen] = useState(
    op.status !== OperationStatus.STATUS_SUCCESS,
  );

  const displayType = getTypeForDisplay(op);
  const opName = displayTypeToString(displayType);
  const statusName = nameForStatus(op.status);
  const hookOp = op.op.case === "operationRunHook" ? op.op.value : undefined;
  const hookLabel = formatHookName(hookOp?.name, opName);
  const durationMs = Number(op.unixTimeEndMs - op.unixTimeStartMs);

  const isErrorOrWarn =
    op.status === OperationStatus.STATUS_ERROR ||
    op.status === OperationStatus.STATUS_WARNING;
  const trimmedMessage = op.displayMessage?.trim() ?? "";
  const showMessage =
    trimmedMessage.length > 0 &&
    (isErrorOrWarn || !isRedundantHookMessage(trimmedMessage));

  const isActive =
    op.status === OperationStatus.STATUS_INPROGRESS ||
    op.status === OperationStatus.STATUS_PENDING;

  const menuItems: React.ReactNode[] = [];
  if (op.logref) {
    menuItems.push(
      <MenuItem
        key="logs"
        value="logs"
        onClick={() => showOperationLogsModal(showModal, op, hookLabel)}
      >
        <FiFileText /> {m.op_row_view_logs()}
      </MenuItem>,
    );
  }
  if (isActive) {
    menuItems.push(
      <ConfirmMenuItem
        key="cancel"
        value="cancel"
        onConfirm={() => cancelOperation(op.id!)}
        confirmText={m.op_row_confirm_cancel()}
        color="fg.error"
        data-testid="operation-cancel"
      >
        {m.op_row_cancel_op()}
      </ConfirmMenuItem>,
    );
  }

  return (
    <Box
      data-testid="operation-row"
      data-op-type={opName}
      data-status={statusName}
      px={3}
      py={2}
    >
      <Flex align="flex-start" justify="space-between" gap={2}>
        <Flex align="flex-start" gap={2} flex="1" minW={0}>
          <Flex align="center" h="24px" flexShrink={0}>
            <OperationIcon type={displayType} status={op.status} />
          </Flex>
          <Flex
            align="center"
            columnGap={2}
            rowGap={1}
            wrap="wrap"
            flex="1"
            minW={0}
            minH="24px"
          >
            <Text fontSize="sm" fontWeight="medium" minW={0} overflowWrap="break-word">
              {hookLabel}
            </Text>
            <StatusPill size="xs" tone={pillToneForOpStatus(op.status)}>
              {statusName}
            </StatusPill>
            {hookOp &&
            hookOp.scope !== Hook_Scope.UNSPECIFIED &&
            hookOp.edge !== Hook_Edge.UNSPECIFIED ? (
              <StatusPill size="xs" tone="neutral">
                {m.op_row_hook_scope_edge({
                  scope: hookScopeLabel(hookOp.scope),
                  edge: hookEdgeLabel(hookOp.edge),
                })}
              </StatusPill>
            ) : (
              hookOp &&
              hookOp.condition !== Hook_Condition.UNKNOWN && (
                <StatusPill size="xs" tone="neutral">
                  {m.op_row_hook_triggered_by({
                    condition: hookConditionLabel(hookOp.condition),
                  })}
                </StatusPill>
              )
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
        </Flex>

        {(op.logref || menuItems.length > 0) && (
          <Flex align="center" gap={1} flexShrink={0}>
            {op.logref && (
              <Button
                size="xs"
                variant="ghost"
                onClick={() => setOutputOpen((prev) => !prev)}
                aria-expanded={outputOpen}
              >
                {m.op_row_hook_view_output()}
                <Box
                  as="span"
                  display="inline-flex"
                  transform={outputOpen ? "rotate(180deg)" : undefined}
                  transition="transform 0.15s"
                >
                  <FiChevronDown />
                </Box>
              </Button>
            )}
            {menuItems.length > 0 && (
              <MenuRoot>
                <MenuTrigger asChild>
                  <IconButton
                    variant="ghost"
                    size="xs"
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
        )}
      </Flex>

      {showMessage && (
        <OperationDisplayMessage
          message={trimmedMessage}
          status={op.status}
          compact={true}
        />
      )}

      {op.logref && (
        <Collapsible.Root
          open={outputOpen}
          onOpenChange={(e) => setOutputOpen(e.open)}
          lazyMount
          unmountOnExit
        >
          <Collapsible.Content>
            <Box mt={2}>
              <LogView logref={op.logref} />
            </Box>
          </Collapsible.Content>
        </Collapsible.Root>
      )}
    </Box>
  );
};

/** Compact divided list of hook run operations rendered inside a parent OperationRow. */
export const HookRunList = ({ operations }: { operations: Operation[] }) => {
  return (
    <Stack
      gap={0}
      borderWidth="1px"
      borderColor="border.subtle"
      borderRadius="md"
      divideY="1px"
      divideColor="border.subtle"
      bg="bg.subtle"
    >
      {operations.map((op) => (
        <HookRunItem key={op.id} op={op} />
      ))}
    </Stack>
  );
};
