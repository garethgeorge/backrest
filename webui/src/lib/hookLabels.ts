import { Hook_Edge, Hook_Scope } from "../../gen/ts/v1/config_pb";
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
