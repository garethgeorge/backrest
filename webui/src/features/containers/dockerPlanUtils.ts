import {
  DockerMount_AccessMode,
  type DockerContainer,
  type DockerMount,
} from "../../../gen/ts/v1/uiservice_pb";
import type { HookFields } from "../../components/common/HooksFormList";

export interface DockerContainerTargetJson {
  containerName: string;
  composeProject?: string;
  composeService?: string;
  mountDestinations?: string[];
  excludedMountDestinations?: string[];
  autoSyncMounts?: boolean;
  cachedDirectPaths?: string[];
}

export interface DockerPlanJson {
  containers?: DockerContainerTargetJson[];
}

export const normalizeContainerName = (name: string | undefined): string =>
  (name ?? "").trim().replace(/^\/+/, "");

export const sanitizePlanId = (raw: string): string => {
  let sanitized = raw.replace(/[^a-zA-Z0-9_\-\.]+/g, "_");
  sanitized = sanitized.replace(/^_+|_+$/g, "");
  if (!sanitized || sanitized === "." || sanitized === "..") {
    return "docker_containers";
  }
  return sanitized;
};

export const defaultDockerPlanId = (
  initialContainers: DockerContainer[],
  existingPlanIds: string[] = [],
): string => {
  let baseRaw = "docker-containers";
  if (initialContainers.length === 1) {
    baseRaw = `docker-${normalizeContainerName(initialContainers[0].name)}`;
  } else if (initialContainers.length > 1) {
    const projects = new Set(
      initialContainers.map((c) => c.composeProject).filter(Boolean),
    );
    if (projects.size === 1) {
      baseRaw = `docker-${Array.from(projects)[0]}`;
    }
  }
  const base = sanitizePlanId(baseRaw);
  const taken = new Set(existingPlanIds);
  if (!taken.has(base)) {
    return base;
  }
  let suffix = 2;
  while (taken.has(`${base}-${suffix}`)) {
    suffix++;
  }
  return `${base}-${suffix}`;
};

export const isMountSelected = (
  target: DockerContainerTargetJson | undefined,
  mount: DockerMount,
): boolean => {
  if (mount.accessMode !== DockerMount_AccessMode.ACCESS_DIRECT) {
    return false;
  }

  const included = new Set(target?.mountDestinations ?? []);
  if (target?.autoSyncMounts) {
    const excluded = new Set(target.excludedMountDestinations ?? []);
    if (excluded.has(mount.destination)) {
      return false;
    }
    return mount.recommended || included.has(mount.destination);
  }
  return included.has(mount.destination);
};

const EXACT_SYSTEM_MOUNT_PATHS = new Set([
  "/etc/localtime",
  "/etc/timezone",
  "/etc/hosts",
  "/etc/resolv.conf",
]);

const normalizeMountPath = (raw: string | undefined): string => {
  if (!raw) return "";
  const cleaned = "/" + raw.trim().replace(/^\/+/, "").replace(/\/+$/, "");
  return cleaned;
};

export const isSystemMountPath = (
  dest: string | undefined,
  src: string | undefined,
): boolean => {
  return (
    EXACT_SYSTEM_MOUNT_PATHS.has(normalizeMountPath(dest)) ||
    EXACT_SYSTEM_MOUNT_PATHS.has(normalizeMountPath(src))
  );
};

export const isSkippedNeedsMount = (
  target: DockerContainerTargetJson | undefined,
  mount: DockerMount,
): boolean => {
  if (mount.accessMode !== DockerMount_AccessMode.ACCESS_NEEDS_MOUNT) {
    return false;
  }
  const excluded = new Set(target?.excludedMountDestinations ?? []);
  if (excluded.has(mount.destination)) {
    return false;
  }
  const included = new Set(target?.mountDestinations ?? []);
  if (included.has(mount.destination)) {
    return true;
  }
  if (!target?.autoSyncMounts) {
    return false;
  }
  if (isSystemMountPath(mount.destination, mount.source)) {
    return false;
  }
  if (mount.type === "bind" && !mount.rw) {
    return false;
  }
  return true;
};

export const recomputeTargetDirectPaths = (
  target: DockerContainerTargetJson,
  container: DockerContainer | null | undefined,
): DockerContainerTargetJson => {
  if (!container) {
    return target;
  }
  const seen = new Set<string>();
  const paths: string[] = [];
  for (const mount of container.mounts) {
    if (
      isMountSelected(target, mount) &&
      mount.accessMode === DockerMount_AccessMode.ACCESS_DIRECT &&
      mount.resolvedPath &&
      !seen.has(mount.resolvedPath)
    ) {
      seen.add(mount.resolvedPath);
      paths.push(mount.resolvedPath);
    }
  }
  const composeProject = container.composeProject || target.composeProject;
  const composeService = container.composeService || target.composeService;
  const next: DockerContainerTargetJson = {
    ...target,
    cachedDirectPaths: paths.sort(),
  };
  if (composeProject) {
    next.composeProject = composeProject;
  } else {
    delete next.composeProject;
  }
  if (composeService) {
    next.composeService = composeService;
  } else {
    delete next.composeService;
  }
  return next;
};

export const targetFromContainer = (
  container: DockerContainer,
): DockerContainerTargetJson =>
  recomputeTargetDirectPaths(
    {
      containerName: normalizeContainerName(container.name),
      autoSyncMounts: true,
      mountDestinations: [],
      excludedMountDestinations: [],
      cachedDirectPaths: [],
    },
    container,
  );

export const unionPlanDirectPaths = (
  dockerCfg: DockerPlanJson | undefined,
): string[] => {
  const seen = new Set<string>();
  for (const target of dockerCfg?.containers ?? []) {
    for (const p of target.cachedDirectPaths ?? []) {
      if (p) seen.add(p);
    }
  }
  return Array.from(seen).sort();
};

export const computeDirectPathsFromDocker = (
  dockerCfg: DockerPlanJson | undefined,
  containersByName: Record<string, DockerContainer | undefined>,
): string[] => {
  const seen = new Set<string>();
  for (const target of dockerCfg?.containers ?? []) {
    const container =
      containersByName[normalizeContainerName(target.containerName)];
    const synced = recomputeTargetDirectPaths(target, container);
    for (const p of synced.cachedDirectPaths ?? []) {
      if (p) seen.add(p);
    }
  }
  return Array.from(seen).sort();
};

export type DockerMountRuleMode = "auto" | "include" | "exclude";

export const getMountRuleMode = (
  target: DockerContainerTargetJson | undefined,
  mount: DockerMount,
): DockerMountRuleMode => {
  if ((target?.excludedMountDestinations ?? []).includes(mount.destination)) {
    return "exclude";
  }
  if ((target?.mountDestinations ?? []).includes(mount.destination)) {
    return "include";
  }
  return "auto";
};

export const setMountRuleModeInTarget = (
  target: DockerContainerTargetJson,
  mount: DockerMount,
  mode: DockerMountRuleMode,
  container?: DockerContainer | null,
): DockerContainerTargetJson => {
  const mountDestinations = new Set(target.mountDestinations ?? []);
  const excludedMountDestinations = new Set(
    target.excludedMountDestinations ?? [],
  );

  mountDestinations.delete(mount.destination);
  excludedMountDestinations.delete(mount.destination);

  if (mode === "include") {
    mountDestinations.add(mount.destination);
  } else if (mode === "exclude") {
    excludedMountDestinations.add(mount.destination);
  }

  return recomputeTargetDirectPaths(
    {
      ...target,
      mountDestinations: Array.from(mountDestinations).sort(),
      excludedMountDestinations: Array.from(excludedMountDestinations).sort(),
    },
    container,
  );
};

export const toggleMountInTarget = (
  target: DockerContainerTargetJson,
  mount: DockerMount,
  checked: boolean,
  container?: DockerContainer | null,
): DockerContainerTargetJson => {
  const mountDestinations = new Set(target.mountDestinations ?? []);
  const excludedMountDestinations = new Set(
    target.excludedMountDestinations ?? [],
  );

  if (target.autoSyncMounts) {
    if (checked) {
      excludedMountDestinations.delete(mount.destination);
      if (!mount.recommended) {
        mountDestinations.add(mount.destination);
      }
    } else {
      mountDestinations.delete(mount.destination);
      if (mount.recommended) {
        excludedMountDestinations.add(mount.destination);
      }
    }
  } else if (checked) {
    mountDestinations.add(mount.destination);
  } else {
    mountDestinations.delete(mount.destination);
  }

  return recomputeTargetDirectPaths(
    {
      ...target,
      mountDestinations: Array.from(mountDestinations).sort(),
      excludedMountDestinations: Array.from(excludedMountDestinations).sort(),
    },
    container,
  );
};

export const setAutoSyncInTarget = (
  target: DockerContainerTargetJson,
  container: DockerContainer | null | undefined,
  enabled: boolean,
): DockerContainerTargetJson => {
  if (!container) {
    return { ...target, autoSyncMounts: enabled };
  }

  const directDestinations = new Set(
    container.mounts
      .filter((mt) => mt.accessMode === DockerMount_AccessMode.ACCESS_DIRECT)
      .map((mt) => mt.destination),
  );
  const preservedIncludes = (target.mountDestinations ?? []).filter(
    (dest) => !directDestinations.has(dest),
  );
  const preservedExcludes = (target.excludedMountDestinations ?? []).filter(
    (dest) => !directDestinations.has(dest),
  );

  const currentlySelected = new Set(
    container.mounts
      .filter((mt) => isMountSelected(target, mt))
      .map((mt) => mt.destination),
  );

  if (enabled) {
    const mountDestinations = new Set(preservedIncludes);
    const excludedMountDestinations = new Set(preservedExcludes);
    for (const mt of container.mounts) {
      if (mt.accessMode !== DockerMount_AccessMode.ACCESS_DIRECT) {
        continue;
      }
      const isSelected = currentlySelected.has(mt.destination);
      if (mt.recommended && !isSelected) {
        excludedMountDestinations.add(mt.destination);
      } else if (!mt.recommended && isSelected) {
        mountDestinations.add(mt.destination);
      }
    }
    return recomputeTargetDirectPaths(
      {
        ...target,
        autoSyncMounts: true,
        mountDestinations: Array.from(mountDestinations).sort(),
        excludedMountDestinations: Array.from(excludedMountDestinations).sort(),
      },
      container,
    );
  }

  return recomputeTargetDirectPaths(
    {
      ...target,
      autoSyncMounts: false,
      mountDestinations: Array.from(
        new Set([...preservedIncludes, ...currentlySelected]),
      ).sort(),
      excludedMountDestinations: Array.from(new Set(preservedExcludes)).sort(),
    },
    container,
  );
};

export const buildDockerLifecycleHookPair = (
  mode: "stop-start" | "pause-unpause",
): [HookFields, HookFields] => {
  if (mode === "stop-start") {
    return [
      {
        conditions: ["CONDITION_SNAPSHOT_START"],
        onError: "ON_ERROR_FATAL",
        actionDocker: {
          action: "ACTION_STOP",
          containers: [],
          stopTimeoutSeconds: 10,
        },
      },
      {
        conditions: ["CONDITION_SNAPSHOT_END"],
        onError: "ON_ERROR_IGNORE",
        actionDocker: {
          action: "ACTION_START",
          containers: [],
          onlyRestoreAffected: true,
        },
      },
    ];
  }

  return [
    {
      conditions: ["CONDITION_SNAPSHOT_START"],
      onError: "ON_ERROR_FATAL",
      actionDocker: {
        action: "ACTION_PAUSE",
        containers: [],
      },
    },
    {
      conditions: ["CONDITION_SNAPSHOT_END"],
      onError: "ON_ERROR_IGNORE",
      actionDocker: {
        action: "ACTION_UNPAUSE",
        containers: [],
        onlyRestoreAffected: true,
      },
    },
  ];
};

export const hasDockerHookAction = (
  hooks: HookFields[] | undefined,
  action: string,
): boolean =>
  (hooks ?? []).some((h) => h.actionDocker?.action === action);
