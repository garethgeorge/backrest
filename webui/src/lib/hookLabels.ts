import {
  Hook_Condition,
  Hook_Edge,
  Hook_Scope,
} from "../../gen/ts/v1/config_pb";
import {
  OperationStatus,
  type Operation,
  type OperationRunHook,
} from "../../gen/ts/v1/operations_pb";
import * as m from "../paraglide/messages";
import { hookEdgeName, hookScopeName, type HookActionKey } from "./hookSpec";

export const hookScopeLabel = (scope: Hook_Scope | string): string => {
  const key = typeof scope === "string" ? scope : hookScopeName(scope);
  switch (key) {
    case "SCOPE_FLOW":
      return m.hook_scope_flow();
    case "SCOPE_TASK":
      return m.hook_scope_task();
    case "SCOPE_TASK_BACKUP":
      return m.hook_scope_task_backup();
    case "SCOPE_TASK_FORGET":
      return m.hook_scope_task_forget();
    case "SCOPE_TASK_PRUNE":
      return m.hook_scope_task_prune();
    case "SCOPE_TASK_CHECK":
      return m.hook_scope_task_check();
    case "SCOPE_TASK_RESTORE":
      return m.hook_scope_task_restore();
    default:
      return m.hook_scope_unspecified();
  }
};

export const hookEdgeLabel = (edge: Hook_Edge | string): string => {
  const key = typeof edge === "string" ? edge : hookEdgeName(edge);
  switch (key) {
    case "EDGE_ENTER":
      return m.hook_edge_enter();
    case "EDGE_EXIT":
      return m.hook_edge_exit();
    case "EDGE_EXIT_SUCCESS":
      return m.hook_edge_exit_success();
    case "EDGE_EXIT_WARNING":
      return m.hook_edge_exit_warning();
    case "EDGE_EXIT_ERROR":
      return m.hook_edge_exit_error();
    case "EDGE_EXIT_SKIPPED":
      return m.hook_edge_exit_skipped();
    default:
      return m.hook_cond_unknown();
  }
};

const HOOK_ACTION_LABELS: Record<HookActionKey, () => string> = {
  actionCommand: () => m.repo_hooks_command_label(),
  actionBackgroundCommand: () => m.hooks_background_command_label(),
  actionDockerLifecycle: () => m.hooks_docker_lifecycle_label(),
  actionDiscord: () => "Discord",
  actionGotify: () => "Gotify",
  actionHealthchecks: () => "Healthchecks",
  actionShoutrrr: () => "Shoutrrr",
  actionSlack: () => "Slack",
  actionTelegram: () => "Telegram",
  actionWebhook: () => "Webhook",
};

const humanizeFallback = (raw: string): string =>
  raw
    .split(/[_\s]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");

export const hookActionLabel = (actionName: string): string => {
  const getter = (
    HOOK_ACTION_LABELS as Partial<Record<string, () => string>>
  )[actionName];
  return getter ? getter() : humanizeFallback(actionName);
};

// Maps legacy Go Handler.Name() strings (e.g. "background_command") from
// historical oplog rows onto protojson action oneof names.
const legacyKindToActionName = (kind: string): string =>
  "action" +
  kind
    .split("_")
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1).toLowerCase())
    .join("");

export const hookConditionLabel = (condition: Hook_Condition): string => {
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

export const formatHookRunName = (
  hookOp: OperationRunHook | undefined,
  fallback: string,
): string => {
  if (hookOp?.actionName) {
    const label = hookActionLabel(hookOp.actionName);
    return hookOp.ownerId
      ? `${label} · ${hookOp.ownerId} #${hookOp.hookIndex + 1}`
      : label;
  }
  const trimmed = hookOp?.name?.trim();
  if (!trimmed) return fallback;
  // Backwards-compat fallback for pre-structured oplog rows and older sync peers.
  const match = /^(.+?)\s+hook\s+(?:plan|repo)\/(.+?)\/hook\/(\d+)$/i.exec(
    trimmed,
  );
  if (match) {
    const [, kind, target, idx] = match;
    return `${hookActionLabel(legacyKindToActionName(kind))} · ${target} #${Number(idx) + 1}`;
  }
  return trimmed;
};

export const formatHookTriggerLabel = (
  hookOp: OperationRunHook | undefined,
): string | null => {
  if (!hookOp) return null;
  if (
    hookOp.scope !== Hook_Scope.UNSPECIFIED &&
    hookOp.edge !== Hook_Edge.UNSPECIFIED
  ) {
    return m.op_row_hook_scope_edge({
      scope: hookScopeLabel(hookOp.scope),
      edge: hookEdgeLabel(hookOp.edge),
    });
  }
  if (hookOp.condition !== Hook_Condition.UNKNOWN) {
    return m.op_row_hook_triggered_by({
      condition: hookConditionLabel(hookOp.condition),
    });
  }
  return null;
};

const isRedundantHookMessage = (trimmedMessage: string) =>
  !trimmedMessage.includes("\n") &&
  /^running\b.*\b(?:hook|triggered by)\b/i.test(trimmedMessage);

export const shouldShowHookDisplayMessage = (
  op: Operation,
  hookOp: OperationRunHook | undefined,
): boolean => {
  const trimmedMessage = op.displayMessage?.trim() ?? "";
  if (trimmedMessage.length === 0) return false;
  const isErrorOrWarn =
    op.status === OperationStatus.STATUS_ERROR ||
    op.status === OperationStatus.STATUS_WARNING;
  return (
    isErrorOrWarn ||
    Boolean(hookOp?.actionName) ||
    !isRedundantHookMessage(trimmedMessage)
  );
};
