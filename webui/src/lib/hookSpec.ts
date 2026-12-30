import { create } from "@bufbuild/protobuf";
import {
  Hook_Edge,
  Hook_EdgeSchema,
  Hook_Scope,
  Hook_ScopeSchema,
} from "../../gen/ts/v1/config_pb";
import {
  HookTypeDescriptorSchema,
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

const CONCRETE_HOOK_SCOPES: Hook_Scope[] = [
  Hook_Scope.FLOW,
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

const notificationDesc = (actionName: string): HookTypeDescriptor =>
  create(HookTypeDescriptorSchema, {
    actionName,
    triggerMode: HookTypeDescriptor_TriggerMode.EDGES,
    allowedScopes: ALL_HOOK_SCOPES,
    defaultRepoScope: Hook_Scope.TASK,
    defaultPlanScope: Hook_Scope.TASK,
    allowedEdges: ALL_HOOK_EDGES,
    defaultEdges: [Hook_Edge.EXIT_ERROR],
  });

export const BUILTIN_HOOK_TYPE_DESCRIPTORS: HookTypeDescriptor[] = [
  create(HookTypeDescriptorSchema, {
    actionName: "actionCommand",
    triggerMode: HookTypeDescriptor_TriggerMode.FLEXIBLE,
    allowedScopes: ALL_HOOK_SCOPES,
    defaultRepoScope: Hook_Scope.TASK_BACKUP,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
    allowedEdges: ALL_HOOK_EDGES,
    defaultEdges: [Hook_Edge.ENTER],
  }),
  create(HookTypeDescriptorSchema, {
    actionName: "actionBackgroundCommand",
    triggerMode: HookTypeDescriptor_TriggerMode.BRACKET,
    allowedScopes: CONCRETE_HOOK_SCOPES,
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.FLOW,
  }),
  notificationDesc("actionShoutrrr"),
  notificationDesc("actionDiscord"),
  notificationDesc("actionGotify"),
  notificationDesc("actionSlack"),
  create(HookTypeDescriptorSchema, {
    actionName: "actionHealthchecks",
    triggerMode: HookTypeDescriptor_TriggerMode.FLEXIBLE,
    allowedScopes: ALL_HOOK_SCOPES,
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
    allowedEdges: ALL_HOOK_EDGES,
    defaultEdges: ALL_HOOK_EDGES,
  }),
  notificationDesc("actionTelegram"),
  create(HookTypeDescriptorSchema, {
    actionName: "actionDockerLifecycle",
    triggerMode: HookTypeDescriptor_TriggerMode.BRACKET,
    allowedScopes: [
      Hook_Scope.TASK_BACKUP,
      Hook_Scope.FLOW,
      Hook_Scope.TASK_RESTORE,
    ],
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
  }),
];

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
): HookTypeDescriptor[] =>
  caps?.hookTypes && caps.hookTypes.length > 0
    ? caps.hookTypes
    : BUILTIN_HOOK_TYPE_DESCRIPTORS;

export const getHookTypeDescriptor = (
  caps: CapabilitiesResponse | null,
  actionName: string,
): HookTypeDescriptor | undefined =>
  getHookTypeDescriptors(caps).find((d) => d.actionName === actionName) ??
  BUILTIN_HOOK_TYPE_DESCRIPTORS.find((d) => d.actionName === actionName);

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

export const CONDITION_TO_TRIGGER: Record<
  string,
  { scope: string; edge: string }
> = {
  CONDITION_ANY_ERROR: { scope: "SCOPE_TASK", edge: "EDGE_EXIT_ERROR" },
  CONDITION_SNAPSHOT_START: {
    scope: "SCOPE_TASK_BACKUP",
    edge: "EDGE_ENTER",
  },
  CONDITION_SNAPSHOT_END: { scope: "SCOPE_TASK_BACKUP", edge: "EDGE_EXIT" },
  CONDITION_SNAPSHOT_ERROR: {
    scope: "SCOPE_TASK_BACKUP",
    edge: "EDGE_EXIT_ERROR",
  },
  CONDITION_SNAPSHOT_WARNING: {
    scope: "SCOPE_TASK_BACKUP",
    edge: "EDGE_EXIT_WARNING",
  },
  CONDITION_SNAPSHOT_SUCCESS: {
    scope: "SCOPE_TASK_BACKUP",
    edge: "EDGE_EXIT_SUCCESS",
  },
  CONDITION_SNAPSHOT_SKIPPED: {
    scope: "SCOPE_TASK_BACKUP",
    edge: "EDGE_EXIT_SKIPPED",
  },
  CONDITION_PRUNE_START: { scope: "SCOPE_TASK_PRUNE", edge: "EDGE_ENTER" },
  CONDITION_PRUNE_ERROR: {
    scope: "SCOPE_TASK_PRUNE",
    edge: "EDGE_EXIT_ERROR",
  },
  CONDITION_PRUNE_SUCCESS: {
    scope: "SCOPE_TASK_PRUNE",
    edge: "EDGE_EXIT_SUCCESS",
  },
  CONDITION_CHECK_START: { scope: "SCOPE_TASK_CHECK", edge: "EDGE_ENTER" },
  CONDITION_CHECK_ERROR: {
    scope: "SCOPE_TASK_CHECK",
    edge: "EDGE_EXIT_ERROR",
  },
  CONDITION_CHECK_SUCCESS: {
    scope: "SCOPE_TASK_CHECK",
    edge: "EDGE_EXIT_SUCCESS",
  },
  CONDITION_FORGET_START: { scope: "SCOPE_TASK_FORGET", edge: "EDGE_ENTER" },
  CONDITION_FORGET_ERROR: {
    scope: "SCOPE_TASK_FORGET",
    edge: "EDGE_EXIT_ERROR",
  },
  CONDITION_FORGET_SUCCESS: {
    scope: "SCOPE_TASK_FORGET",
    edge: "EDGE_EXIT_SUCCESS",
  },
};

export const convertConditionsToTriggers = (
  conditions: string[] | undefined,
): ScopeTriggerFields[] => {
  const out: ScopeTriggerFields[] = [];
  const byScope = new Map<string, ScopeTriggerFields>();
  for (const cond of conditions ?? []) {
    const pair = CONDITION_TO_TRIGGER[cond];
    if (!pair) continue;
    let trig = byScope.get(pair.scope);
    if (!trig) {
      trig = { scope: pair.scope, edges: [] };
      byScope.set(pair.scope, trig);
      out.push(trig);
    }
    if (!trig.edges!.includes(pair.edge)) {
      trig.edges!.push(pair.edge);
    }
  }
  return out;
};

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
