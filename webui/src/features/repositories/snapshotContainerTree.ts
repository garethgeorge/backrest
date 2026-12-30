import type { DockerContainerTarget } from "../../../gen/ts/v1/config_pb";
import type { DockerContainer } from "../../../gen/ts/v1/uiservice_pb";
import {
  isSkippedNeedsMount,
  normalizeContainerName,
  type DockerContainerTargetJson,
} from "../containers/dockerPlanUtils";

export interface SnapshotBackedUpMount {
  snapshotPath: string;
  destination?: string;
  volumeName?: string;
  mountType?: string;
  source: string;
}

export interface SnapshotSkippedMount {
  destination: string;
  volumeName?: string;
  mountType: string;
  source: string;
  mountHint?: string;
}

export interface SnapshotContainerGroup {
  containerName: string;
  composeProject?: string;
  composeService?: string;
  state?: string;
  mounts: SnapshotBackedUpMount[];
  skippedMounts: SnapshotSkippedMount[];
}

export interface DockerSnapshotTreeModel {
  groups: SnapshotContainerGroup[];
  otherPaths: string[];
}

type ContainerTargetLike = DockerContainerTarget | DockerContainerTargetJson;

/**
 * Normalizes a local/host/snapshot path into the canonical POSIX-like form
 * used by restic snapshots (e.g. `C:\foo\bar` -> `/C/foo/bar`, `/foo/` -> `/foo`).
 */
export const toResticSnapshotPath = (rawPath: string): string => {
  if (!rawPath || !rawPath.trim()) return "";

  const winMatch = /^([a-zA-Z]):(?:[\\/](.*))?$/.exec(rawPath);
  if (winMatch) {
    const drive = winMatch[1].toUpperCase();
    const rest = (winMatch[2] ?? "")
      .replace(/\\/g, "/")
      .replace(/\/+/g, "/")
      .replace(/^\/+|\/+$/g, "");
    return rest ? `/${drive}/${rest}` : `/${drive}`;
  }

  // Preserve UNC paths (`\\server\share\dir` or `//server/share/dir`) as `//server/share/dir`.
  if (rawPath.startsWith("\\\\") || rawPath.startsWith("//")) {
    const rest = (
      rawPath.startsWith("\\\\")
        ? rawPath.slice(2).replace(/\\/g, "/")
        : rawPath.slice(2)
    )
      .replace(/\/+/g, "/")
      .replace(/^\/+|\/+$/g, "");
    return rest ? `//${rest}` : "//";
  }

  let norm = rawPath.replace(/\/+/g, "/");
  if (!norm.startsWith("/")) {
    norm = `/${norm}`;
  }
  if (norm.length > 1) {
    norm = norm.replace(/\/+$/, "");
  }
  return norm || "/";
};

const resolveSnapshotPathMatch = (
  rawCandidate: string | undefined,
  exactSet: Set<string>,
  driveUpperMap: Map<string, string>,
): string | undefined => {
  if (!rawCandidate) return undefined;
  const norm = toResticSnapshotPath(rawCandidate);
  if (!norm) return undefined;
  if (exactSet.has(norm)) {
    return norm;
  }
  const winDriveMatch = /^\/([a-zA-Z])(\/.*)?$/.exec(norm);
  if (winDriveMatch) {
    const upperKey = `/${winDriveMatch[1].toUpperCase()}${winDriveMatch[2] ?? ""}`;
    return driveUpperMap.get(upperKey);
  }
  return undefined;
};

export function buildDockerSnapshotTreeModel({
  targets,
  containers,
  snapshotPaths,
}: {
  targets: readonly ContainerTargetLike[];
  containers: readonly DockerContainer[];
  snapshotPaths: readonly string[];
}): DockerSnapshotTreeModel {
  const normSnapshotPaths: string[] = [];
  const snapshotPathSet = new Set<string>();
  const driveUpperMap = new Map<string, string>();

  for (const raw of snapshotPaths) {
    const norm = toResticSnapshotPath(raw);
    if (!norm || snapshotPathSet.has(norm)) continue;
    snapshotPathSet.add(norm);
    normSnapshotPaths.push(norm);

    const winDriveMatch = /^\/([a-zA-Z])(\/.*)?$/.exec(norm);
    if (winDriveMatch) {
      const upperKey = `/${winDriveMatch[1].toUpperCase()}${winDriveMatch[2] ?? ""}`;
      if (!driveUpperMap.has(upperKey)) {
        driveUpperMap.set(upperKey, norm);
      }
    }
  }

  const containersByName: Record<string, DockerContainer | undefined> = {};
  for (const c of containers) {
    const normalized = normalizeContainerName(c.name);
    if (normalized) {
      containersByName[normalized] = c;
    }
  }

  const claimedPaths = new Set<string>();
  const groups: SnapshotContainerGroup[] = [];

  for (const target of targets) {
    const containerName = normalizeContainerName(target.containerName);
    if (!containerName) continue;

    const container = containersByName[containerName];
    const seenForContainer = new Set<string>();
    const mounts: SnapshotBackedUpMount[] = [];
    const skippedMounts: SnapshotSkippedMount[] = [];

    // Pass 1: match live Docker container mounts against paths recorded in the snapshot.
    for (const mt of container?.mounts ?? []) {
      const matched =
        resolveSnapshotPathMatch(
          mt.resolvedPath,
          snapshotPathSet,
          driveUpperMap,
        ) ??
        resolveSnapshotPathMatch(mt.source, snapshotPathSet, driveUpperMap);
      if (matched && !seenForContainer.has(matched)) {
        seenForContainer.add(matched);
        claimedPaths.add(matched);
        mounts.push({
          snapshotPath: matched,
          destination: mt.destination || undefined,
          volumeName: mt.type === "volume" ? mt.name || undefined : undefined,
          mountType: mt.type || undefined,
          source: mt.source || mt.resolvedPath || matched,
        });
      }
    }

    // Pass 2: offline/cached fallback for container mounts missing from live Docker inspection.
    for (const cached of target.cachedDirectPaths ?? []) {
      const matched = resolveSnapshotPathMatch(
        cached,
        snapshotPathSet,
        driveUpperMap,
      );
      if (matched && !seenForContainer.has(matched)) {
        seenForContainer.add(matched);
        claimedPaths.add(matched);
        mounts.push({
          snapshotPath: matched,
          source: cached,
        });
      }
    }

    // Pass 3: include selected/auto-synced mounts skipped due to missing host/volume read access.
    for (const mt of container?.mounts ?? []) {
      if (!isSkippedNeedsMount(target, mt)) continue;
      const resolvedMatch = resolveSnapshotPathMatch(
        mt.resolvedPath,
        snapshotPathSet,
        driveUpperMap,
      );
      const sourceMatch = resolveSnapshotPathMatch(
        mt.source,
        snapshotPathSet,
        driveUpperMap,
      );
      if (
        (resolvedMatch && seenForContainer.has(resolvedMatch)) ||
        (sourceMatch && seenForContainer.has(sourceMatch))
      ) {
        continue;
      }
      skippedMounts.push({
        destination: mt.destination,
        volumeName: mt.type === "volume" ? mt.name || undefined : undefined,
        mountType: mt.type,
        source: mt.source,
        mountHint: mt.mountHint || undefined,
      });
    }

    groups.push({
      containerName,
      composeProject:
        container?.composeProject || target.composeProject || undefined,
      composeService:
        container?.composeService || target.composeService || undefined,
      state: container?.state || undefined,
      mounts,
      skippedMounts,
    });
  }

  const otherPaths = normSnapshotPaths.filter((p) => !claimedPaths.has(p));
  return { groups, otherPaths };
}
