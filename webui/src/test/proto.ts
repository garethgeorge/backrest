import { create, MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  Config,
  ConfigSchema,
  Plan,
  PlanSchema,
  Repo,
  RepoSchema,
  Repo_Engine,
} from "../../gen/ts/v1/config_pb";
import { BUILTIN_HOOK_TYPE_DESCRIPTORS } from "../lib/hookSpec";
import {
  CapabilitiesResponse,
  CapabilitiesResponseSchema,
  HookTypeDescriptor,
} from "../../gen/ts/v1/uiservice_pb";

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
