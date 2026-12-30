import {
  Hook_Edge,
  Hook_EdgeSchema,
  Hook_Scope,
  Hook_ScopeSchema,
} from "../../gen/ts/v1/config_pb";
import {
  HookTypeDescriptor_TriggerMode,
  type CapabilitiesResponse,
  type HookTypeDescriptor,
} from "../../gen/ts/v1/uiservice_pb";

export type HookEditorContext = "plan" | "repo";

export interface ScopeTriggerFields {
  scope: string;
  edges?: string[];
}

export const ALL_HOOK_SCOPES: Hook_Scope[] = [
  Hook_Scope.FLOW,
  Hook_Scope.TASK,
  Hook_Scope.TASK_BACKUP,
  Hook_Scope.TASK_FORGET,
  Hook_Scope.TASK_PRUNE,
  Hook_Scope.TASK_CHECK,
  Hook_Scope.TASK_RESTORE,
];

export const ALL_HOOK_EDGES: Hook_Edge[] = [
  Hook_Edge.ENTER,
  Hook_Edge.EXIT_SUCCESS,
  Hook_Edge.EXIT_WARNING,
  Hook_Edge.EXIT_SKIPPED,
  Hook_Edge.EXIT_ERROR,
  Hook_Edge.EXIT,
];

const PLAN_DISALLOWED_SCOPES = new Set<string>([
  "SCOPE_TASK_PRUNE",
  "SCOPE_TASK_CHECK",
]);

const scopeNameByValue = new Map<Hook_Scope, string>(
  Hook_ScopeSchema.values.map((v) => [v.number as Hook_Scope, v.name]),
);
const edgeNameByValue = new Map<Hook_Edge, string>(
  Hook_EdgeSchema.values.map((v) => [v.number as Hook_Edge, v.name]),
);

export const hookScopeName = (scope: Hook_Scope): string =>
  scopeNameByValue.get(scope) ?? "SCOPE_UNSPECIFIED";

export const hookEdgeName = (edge: Hook_Edge): string =>
  edgeNameByValue.get(edge) ?? "EDGE_UNSPECIFIED";

export const getHookTypeDescriptors = (
  caps: CapabilitiesResponse | null,
): HookTypeDescriptor[] => caps?.hookTypes ?? [];

export const getHookTypeDescriptor = (
  caps: CapabilitiesResponse | null,
  actionName: string,
): HookTypeDescriptor | undefined =>
  caps?.hookTypes?.find((d) => d.actionName === actionName);

export const filterScopeNamesForContext = (
  scopes: Hook_Scope[],
  context?: HookEditorContext,
): string[] =>
  scopes
    .map(hookScopeName)
    .filter((name) => name !== "SCOPE_UNSPECIFIED")
    .filter(
      (name) => context !== "plan" || !PLAN_DISALLOWED_SCOPES.has(name),
    );

export const defaultTriggersForDescriptor = (
  desc: HookTypeDescriptor | undefined,
  context?: HookEditorContext,
): ScopeTriggerFields[] => {
  if (!desc) {
    return [{ scope: "SCOPE_TASK_BACKUP", edges: ["EDGE_ENTER"] }];
  }
  const preferred =
    context === "repo" ? desc.defaultRepoScope : desc.defaultPlanScope;
  const scope = hookScopeName(preferred);
  const allowed = filterScopeNamesForContext(desc.allowedScopes, context);
  const chosenScope = allowed.includes(scope)
    ? scope
    : (allowed[0] ?? "SCOPE_FLOW");
  if (
    desc.triggerMode === HookTypeDescriptor_TriggerMode.BRACKET ||
    (desc.triggerMode === HookTypeDescriptor_TriggerMode.FLEXIBLE &&
      desc.actionName === "actionHealthchecks")
  ) {
    return [{ scope: chosenScope }];
  }
  const edges = desc.defaultEdges
    .map(hookEdgeName)
    .filter((e) => e !== "EDGE_UNSPECIFIED");
  return [{ scope: chosenScope, edges }];
};
