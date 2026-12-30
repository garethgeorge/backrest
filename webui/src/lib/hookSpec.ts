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
export type EffectiveTriggerMode = "bracket" | "edges";

export type DockerLifecycleMode =
  | "MODE_STOP_AND_RESTART"
  | "MODE_PAUSE_AND_UNPAUSE"
  | "MODE_START_AND_STOP";

export interface ScopeTriggerFields {
  scope: string;
  edges?: string[];
}

export interface CommandHookFields {
  command?: string;
  exitCommand?: string;
}

export interface BackgroundCommandHookFields {
  command?: string;
  readyTimeoutSeconds?: number;
  stopTimeoutSeconds?: number;
}

export interface DockerLifecycleHookFields {
  mode?: DockerLifecycleMode | string;
  containers?: string[];
  stopTimeoutSeconds?: number;
  onlyRestoreAffected?: boolean;
}

export interface ShoutrrrHookFields {
  shoutrrrUrl?: string;
  template?: string;
}

export interface DiscordHookFields {
  webhookUrl?: string;
  template?: string;
}

export interface SlackHookFields {
  webhookUrl?: string;
  template?: string;
}

export interface HealthchecksHookFields {
  webhookUrl?: string;
  template?: string;
}

export interface TelegramHookFields {
  botToken?: string;
  chatId?: string;
  template?: string;
}

export interface GotifyHookFields {
  baseUrl?: string;
  token?: string;
  template?: string;
  titleTemplate?: string;
  priority?: number;
}

export interface WebhookHookFields {
  webhookUrl?: string;
  method?: string;
  template?: string;
}

export type HookActionKey =
  | "actionCommand"
  | "actionBackgroundCommand"
  | "actionDockerLifecycle"
  | "actionShoutrrr"
  | "actionDiscord"
  | "actionGotify"
  | "actionSlack"
  | "actionHealthchecks"
  | "actionTelegram";

export interface HookFields {
  triggers?: ScopeTriggerFields[];
  onError?: string;
  actionCommand?: CommandHookFields;
  actionBackgroundCommand?: BackgroundCommandHookFields;
  actionGotify?: GotifyHookFields;
  actionDiscord?: DiscordHookFields;
  actionWebhook?: WebhookHookFields;
  actionSlack?: SlackHookFields;
  actionShoutrrr?: ShoutrrrHookFields;
  actionHealthchecks?: HealthchecksHookFields;
  actionTelegram?: TelegramHookFields;
  actionDockerLifecycle?: DockerLifecycleHookFields;
}

export const ALL_HOOK_SCOPES: Hook_Scope[] = Hook_ScopeSchema.values
  .map((v) => v.number as Hook_Scope)
  .filter((s) => s !== Hook_Scope.UNSPECIFIED);

export const ALL_HOOK_EDGES: Hook_Edge[] = Hook_EdgeSchema.values
  .map((v) => v.number as Hook_Edge)
  .filter((e) => e !== Hook_Edge.UNSPECIFIED);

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

export const toEdgeNames = (edges: Hook_Edge[]): string[] =>
  edges.map(hookEdgeName).filter((e) => e !== "EDGE_UNSPECIFIED");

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
  if (desc.triggerMode === HookTypeDescriptor_TriggerMode.BRACKET) {
    return [{ scope: chosenScope }];
  }
  return [{ scope: chosenScope, edges: toEdgeNames(desc.defaultEdges) }];
};

export const isExplicitTriggerSet = (triggers: ScopeTriggerFields[]): boolean =>
  triggers.length > 1 ||
  triggers.some(
    (t) => (t.edges?.length ?? 0) > 0 || t.scope === "SCOPE_TASK",
  );

export const resolveEffectiveTriggerMode = (
  desc: HookTypeDescriptor | undefined,
  triggers: ScopeTriggerFields[],
  userOverride?: EffectiveTriggerMode,
): EffectiveTriggerMode => {
  if (desc?.triggerMode === HookTypeDescriptor_TriggerMode.BRACKET) {
    return "bracket";
  }
  if (desc?.triggerMode === HookTypeDescriptor_TriggerMode.EDGES) {
    return "edges";
  }
  if (desc?.triggerMode === HookTypeDescriptor_TriggerMode.FLEXIBLE) {
    if (userOverride) return userOverride;
    if (triggers.length === 0) return "edges";
    return isExplicitTriggerSet(triggers) ? "edges" : "bracket";
  }
  return "edges";
};

export const applyTriggerModeSwitch = (
  triggers: ScopeTriggerFields[],
  desc: HookTypeDescriptor | undefined,
  context: HookEditorContext | undefined,
  nextMode: EffectiveTriggerMode,
): ScopeTriggerFields[] => {
  const allowedScopes = filterScopeNamesForContext(
    desc?.allowedScopes ?? ALL_HOOK_SCOPES,
    context,
  );
  const bracketScopes = allowedScopes.filter((s) => s !== "SCOPE_TASK");
  const currentScope = triggers[0]?.scope ?? "";
  const firstBracketScope = bracketScopes.includes(currentScope)
    ? currentScope
    : (bracketScopes[0] ?? "SCOPE_FLOW");
  if (nextMode === "bracket") {
    return [{ scope: firstBracketScope }];
  }
  const defaultEdges = toEdgeNames(
    desc && desc.defaultEdges.length > 0 ? desc.defaultEdges : ALL_HOOK_EDGES,
  );
  return [{ scope: firstBracketScope, edges: defaultEdges }];
};

const HOOK_ACTION_KEYS: readonly HookActionKey[] = [
  "actionCommand",
  "actionBackgroundCommand",
  "actionDockerLifecycle",
  "actionShoutrrr",
  "actionDiscord",
  "actionGotify",
  "actionSlack",
  "actionHealthchecks",
  "actionTelegram",
];

export const findHookActionKey = (
  hook: HookFields | undefined,
): HookActionKey | undefined =>
  hook ? HOOK_ACTION_KEYS.find((k) => hook[k] != null) : undefined;

export const hasEmptyEdgeTriggers = (
  hooks: HookFields[] | undefined,
  caps: CapabilitiesResponse | null,
): boolean =>
  (hooks ?? []).some((hook) => {
    const actionKey = findHookActionKey(hook);
    if (!actionKey) return false;
    const desc = getHookTypeDescriptor(caps, actionKey);
    const triggers = hook.triggers ?? [];
    if (resolveEffectiveTriggerMode(desc, triggers) !== "edges") {
      return false;
    }
    return triggers.some((t) => !t.edges || t.edges.length === 0);
  });

export const createDockerLifecycleHook = (
  mode: DockerLifecycleMode,
  scope = "SCOPE_TASK_BACKUP",
): HookFields => ({
  triggers: [{ scope }],
  onError: "ON_ERROR_FATAL",
  actionDockerLifecycle: {
    mode,
    containers: [],
    stopTimeoutSeconds: 10,
    onlyRestoreAffected: true,
  },
});
