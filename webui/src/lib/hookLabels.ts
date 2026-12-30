import {
  Hook_Condition,
  Hook_Edge,
  Hook_Scope,
} from "../../gen/ts/v1/config_pb";
import type { OperationRunHook } from "../../gen/ts/v1/operations_pb";
import * as m from "../paraglide/messages";
import { hookEdgeName, hookScopeName } from "./hookSpec";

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

export const hookKindLabel = (kindOrActionName: string): string => {
  switch (kindOrActionName.toLowerCase()) {
    case "command":
    case "actioncommand":
      return m.repo_hooks_command_label();
    case "background_command":
    case "actionbackgroundcommand":
      return m.hooks_background_command_label();
    case "docker_lifecycle":
    case "actiondockerlifecycle":
      return m.hooks_docker_lifecycle_label();
    case "discord":
    case "actiondiscord":
      return "Discord";
    case "gotify":
    case "actiongotify":
      return "Gotify";
    case "healthchecks":
    case "actionhealthchecks":
      return "Healthchecks";
    case "shoutrrr":
    case "actionshoutrrr":
      return "Shoutrrr";
    case "slack":
    case "actionslack":
      return "Slack";
    case "telegram":
    case "actiontelegram":
      return "Telegram";
    default:
      return kindOrActionName
        .split(/[_\s]+/)
        .filter(Boolean)
        .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
        .join(" ");
  }
};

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
  rawName: string | undefined,
  fallback: string,
): string => {
  const trimmed = rawName?.trim();
  if (!trimmed) return fallback;
  const match = /^(.+?)\s+hook\s+(?:plan|repo)\/(.+?)\/hook\/(\d+)$/i.exec(
    trimmed,
  );
  if (match) {
    const [, kind, target, idx] = match;
    return `${hookKindLabel(kind)} · ${target} #${Number(idx) + 1}`;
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
