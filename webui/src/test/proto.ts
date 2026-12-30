import { create, MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  Config,
  ConfigSchema,
  Hook_Edge,
  Hook_Scope,
  Plan,
  PlanSchema,
  Repo,
  RepoSchema,
  Repo_Engine,
} from "../../gen/ts/v1/config_pb";
import { ALL_HOOK_SCOPES } from "../lib/hookSpec";
import {
  CapabilitiesResponse,
  CapabilitiesResponseSchema,
  HookTypeDescriptor,
  HookTypeDescriptorSchema,
  HookTypeDescriptor_TriggerMode,
} from "../../gen/ts/v1/uiservice_pb";

const CONCRETE_HOOK_SCOPES: Hook_Scope[] = ALL_HOOK_SCOPES.filter(
  (s) => s !== Hook_Scope.TASK,
);

const planScopes = (scopes: Hook_Scope[]): Hook_Scope[] =>
  scopes.filter(
    (s) => s !== Hook_Scope.TASK_PRUNE && s !== Hook_Scope.TASK_CHECK,
  );

const notificationDesc = (actionName: string): HookTypeDescriptor =>
  create(HookTypeDescriptorSchema, {
    actionName,
    triggerMode: HookTypeDescriptor_TriggerMode.EDGES,
    allowedScopes: ALL_HOOK_SCOPES,
    allowedPlanScopes: planScopes(ALL_HOOK_SCOPES),
    defaultRepoScope: Hook_Scope.TASK,
    defaultPlanScope: Hook_Scope.TASK,
    defaultEdges: [Hook_Edge.EXIT_ERROR],
    available: true,
  });

export const BUILTIN_HOOK_TYPE_DESCRIPTORS: HookTypeDescriptor[] = [
  create(HookTypeDescriptorSchema, {
    actionName: "actionCommand",
    triggerMode: HookTypeDescriptor_TriggerMode.FLEXIBLE,
    allowedScopes: ALL_HOOK_SCOPES,
    allowedPlanScopes: planScopes(ALL_HOOK_SCOPES),
    defaultRepoScope: Hook_Scope.TASK_BACKUP,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
    defaultEdges: [Hook_Edge.ENTER],
    available: true,
  }),
  create(HookTypeDescriptorSchema, {
    actionName: "actionBackgroundCommand",
    triggerMode: HookTypeDescriptor_TriggerMode.BRACKET,
    allowedScopes: CONCRETE_HOOK_SCOPES,
    allowedPlanScopes: planScopes(CONCRETE_HOOK_SCOPES),
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.FLOW,
    available: true,
  }),
  ...["actionShoutrrr", "actionDiscord", "actionGotify", "actionSlack", "actionTelegram"].map(
    notificationDesc,
  ),
  create(HookTypeDescriptorSchema, {
    actionName: "actionHealthchecks",
    triggerMode: HookTypeDescriptor_TriggerMode.BRACKET,
    allowedScopes: CONCRETE_HOOK_SCOPES,
    allowedPlanScopes: planScopes(CONCRETE_HOOK_SCOPES),
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
    available: true,
  }),
  create(HookTypeDescriptorSchema, {
    actionName: "actionDockerLifecycle",
    triggerMode: HookTypeDescriptor_TriggerMode.BRACKET,
    allowedScopes: [
      Hook_Scope.TASK_BACKUP,
      Hook_Scope.FLOW,
      Hook_Scope.TASK_RESTORE,
    ],
    allowedPlanScopes: [
      Hook_Scope.TASK_BACKUP,
      Hook_Scope.FLOW,
      Hook_Scope.TASK_RESTORE,
    ],
    defaultRepoScope: Hook_Scope.FLOW,
    defaultPlanScope: Hook_Scope.TASK_BACKUP,
    available: true,
  }),
];

/** A configured instance: shouldShowSettings(makeConfig()) === false. */
export const makeConfig = (
  overrides?: MessageInitShape<typeof ConfigSchema>,
): Config =>
  create(ConfigSchema, {
    instance: "test-instance",
    auth: { disabled: true, users: [] },
    repos: [],
    plans: [],
    ...overrides,
  } as MessageInitShape<typeof ConfigSchema>);

/** A virgin config, as returned by a freshly started backend. */
export const makeFirstRunConfig = (): Config => create(ConfigSchema, {});

export const makeRepo = (
  overrides?: MessageInitShape<typeof RepoSchema>,
): Repo =>
  create(RepoSchema, {
    id: "test-repo",
    guid: "test-repo-guid",
    uri: "/tmp/test-repo",
    password: "test-password",
    ...overrides,
  } as MessageInitShape<typeof RepoSchema>);

export const makePlan = (
  overrides?: MessageInitShape<typeof PlanSchema>,
): Plan =>
  create(PlanSchema, {
    id: "test-plan",
    repo: "test-repo",
    paths: ["/tmp/data-to-backup"],
    ...overrides,
  } as MessageInitShape<typeof PlanSchema>);

export const makeCapabilities = ({
  resticAvailable = true,
  rusticAvailable = false,
  resticVersion = "",
  rusticVersion = "",
  configReadOnly = false,
  hookTypes = BUILTIN_HOOK_TYPE_DESCRIPTORS,
}: {
  resticAvailable?: boolean;
  rusticAvailable?: boolean;
  resticVersion?: string;
  rusticVersion?: string;
  configReadOnly?: boolean;
  hookTypes?: HookTypeDescriptor[];
} = {}): CapabilitiesResponse =>
  create(CapabilitiesResponseSchema, {
    engines: [
      {
        engine: Repo_Engine.RESTIC,
        available: resticAvailable,
        version: resticVersion,
      },
      {
        engine: Repo_Engine.RUSTIC,
        available: rusticAvailable,
        version: rusticVersion,
      },
    ],
    configReadOnly,
    hookTypes,
  });

/**
 * Builds a ConnectError for mock rejections. AuthenticationBoundary branches
 * on Code.Unauthenticated / Unavailable / DeadlineExceeded.
 */
export const connectError = (code: Code, message = "test error") =>
  new ConnectError(message, code);

export { Code };
