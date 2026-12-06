import { Operation, OperationStatus } from "../../gen/ts/v1/operations_pb";
import {
  formatBytes,
  formatDuration,
  normalizeSnapshotId,
} from "../lib/formatting";
import * as m from "../paraglide/messages";

export enum DisplayType {
  UNKNOWN,
  BACKUP,
  BACKUP_DRYRUN,
  SNAPSHOT,
  FORGET,
  PRUNE,
  CHECK,
  RESTORE,
  STATS,
  RUNHOOK,
  RUNCOMMAND,
}

export interface FlowDisplayInfo {
  displayTime: number;
  flowID: bigint;
  planID: string;
  repoID: string;
  repoGUID: string;
  instanceID: string;
  snapshotID: string;
  status: OperationStatus;
  type: DisplayType;
  subtitleComponents: string[];
  hidden: boolean;
  operations: Operation[];
}

export const getSnapshotIDForOp = (op: Operation): string => {
  if (op.snapshotId) return op.snapshotId;
  if (op.op.case === "operationIndexSnapshot") {
    return op.op.value.snapshot?.id ?? "";
  }
  return "";
};

const isIndexSnapshotForgot = (op: Operation): boolean =>
  op.op.case === "operationIndexSnapshot" && !!op.op.value.forgot;

export const shouldPreferIndexSnapshotOp = (
  candidate: Operation,
  current: Operation,
): boolean => {
  const candForgot = isIndexSnapshotForgot(candidate);
  const curForgot = isIndexSnapshotForgot(current);
  if (candForgot !== curForgot) {
    return candForgot;
  }

  const candAssoc =
    candidate.instanceId !== "" && candidate.instanceId !== "_unassociated_";
  const curAssoc =
    current.instanceId !== "" && current.instanceId !== "_unassociated_";
  if (candAssoc !== curAssoc) {
    return candAssoc;
  }

  const candRemote = candidate.originalInstanceKeyid !== "";
  const curRemote = current.originalInstanceKeyid !== "";
  if (candRemote !== curRemote) {
    return candRemote;
  }

  if (candidate.originalInstanceKeyid !== current.originalInstanceKeyid) {
    return candidate.originalInstanceKeyid < current.originalInstanceKeyid;
  }

  if (candidate.modno !== current.modno) {
    return candidate.modno > current.modno;
  }

  return candidate.id < current.id;
};

/**
 * Collapses duplicate operationIndexSnapshot entries sharing the same (repoGuid, snapshotId)
 * to a single canonical entry while leaving all other operation types untouched.
 */
export const deduplicateSnapshotOperations = (ops: Operation[]): Operation[] => {
  const bestByKey = new Map<string, Operation>();
  for (const op of ops) {
    if (op.op.case !== "operationIndexSnapshot") continue;
    const snapId = getSnapshotIDForOp(op);
    if (!snapId) continue;
    const key = `${op.repoGuid}\0${snapId}`;
    const existing = bestByKey.get(key);
    if (!existing || shouldPreferIndexSnapshotOp(op, existing)) {
      bestByKey.set(key, op);
    }
  }

  const emitted = new Set<string>();
  const result: Operation[] = [];
  for (const op of ops) {
    if (op.op.case !== "operationIndexSnapshot") {
      result.push(op);
      continue;
    }
    const snapId = getSnapshotIDForOp(op);
    if (!snapId) {
      result.push(op);
      continue;
    }
    const key = `${op.repoGuid}\0${snapId}`;
    if (emitted.has(key)) continue;
    const canonical = bestByKey.get(key);
    if (canonical && canonical.id === op.id) {
      emitted.add(key);
      result.push(op);
    }
  }
  return result;
};

const computeFlowStatusAndHidden = (
  initialStatus: OperationStatus,
  ops: Operation[],
): { status: OperationStatus; hidden: boolean } => {
  let status = initialStatus;
  let hidden = false;
  for (const op of ops) {
    if (op.op.case === "operationIndexSnapshot") {
      if (op.op.value.forgot) {
        hidden = true;
      }
    } else if (op.op.case === "operationBackup") {
      if (op.op.value.snapshotForgot) {
        hidden = true;
      }
    }
    if (
      op.op.case === "operationRunHook" &&
      op.status === OperationStatus.STATUS_ERROR
    ) {
      if (status === OperationStatus.STATUS_SUCCESS) {
        status = OperationStatus.STATUS_WARNING;
      }
    } else if (
      op.status === OperationStatus.STATUS_INPROGRESS ||
      op.status === OperationStatus.STATUS_ERROR ||
      op.status === OperationStatus.STATUS_WARNING
    ) {
      status = op.status;
    }
  }
  return { status, hidden };
};

export const displayInfoForFlow = (ops: Operation[]): FlowDisplayInfo => {
  const sortedOps = [...ops].sort((a, b) => Number(a.id - b.id));
  const dedupedOps = deduplicateSnapshotOperations(sortedOps);
  const firstOp = dedupedOps[0];

  const snapshotID =
    getSnapshotIDForOp(firstOp) ||
    dedupedOps.map(getSnapshotIDForOp).find((id) => id !== "") ||
    "";

  const info: FlowDisplayInfo = {
    flowID: firstOp.flowId,
    planID: firstOp.planId,
    repoID: firstOp.repoId,
    repoGUID: firstOp.repoGuid,
    snapshotID,
    instanceID: firstOp.instanceId,
    type: getTypeForDisplay(firstOp),
    status: firstOp.status,
    displayTime: Number(firstOp.unixTimeStartMs),
    subtitleComponents: [],
    hidden: false,
    operations: [...dedupedOps], // defensive copy
  };

  const duration = Number(firstOp.unixTimeEndMs - firstOp.unixTimeStartMs);

  if (firstOp.status === OperationStatus.STATUS_PENDING) {
    info.subtitleComponents.push(m.op_subtitle_scheduled());
  }

  switch (firstOp.op.case) {
    case "operationBackup":
      {
        const lastStatus = firstOp.op.value.lastStatus;
        if (lastStatus) {
          // Show snapshot ID in subtitle, but not for dry runs (fake ID)
          if (lastStatus.entry.case === "summary" && !firstOp.op.value.dryRun) {
            info.subtitleComponents.push(
              m.op_subtitle_id({
                id: normalizeSnapshotId(lastStatus.entry.value.snapshotId),
              }),
            );
          }
          if (lastStatus.entry.case === "status") {
            const percentage = lastStatus.entry.value.percentDone * 100;
            const bytesDone = formatBytes(
              Number(lastStatus.entry.value.bytesDone),
            );
            const totalBytes = formatBytes(
              Number(lastStatus.entry.value.totalBytes),
            );
            info.subtitleComponents.push(
              m.op_subtitle_processed({ percentage: percentage.toFixed(2) }),
            );
            info.subtitleComponents.push(
              m.op_subtitle_bytes_total({
                bytes: bytesDone,
                total: totalBytes,
              }),
            );
          } else if (lastStatus.entry.case === "summary") {
            const totalBytes = formatBytes(
              Number(lastStatus.entry.value.totalBytesProcessed),
            );
            info.subtitleComponents.push(
              m.op_subtitle_summary({
                bytes: totalBytes,
                duration: formatDuration(duration),
              }),
            );
          }
        }
      }
      break;
    case "operationRestore":
      {
        info.subtitleComponents.push(
          m.op_subtitle_id({ id: normalizeSnapshotId(firstOp.snapshotId) }),
        );
        const lastStatus = firstOp.op.value.lastStatus;
        if (lastStatus) {
          if (lastStatus.messageType === "summary") {
            const totalBytes = formatBytes(Number(lastStatus.totalBytes));
            info.subtitleComponents.push(
              m.op_subtitle_summary({
                bytes: totalBytes,
                duration: formatDuration(duration),
              }),
            );
          } else if (lastStatus.messageType === "status") {
            const percentage = lastStatus.percentDone * 100;
            const bytesDone = formatBytes(Number(lastStatus.bytesRestored));
            const totalBytes = formatBytes(Number(lastStatus.totalBytes));
            info.subtitleComponents.push(
              m.op_subtitle_processed({ percentage: percentage.toFixed(2) }),
            );
            info.subtitleComponents.push(
              m.op_subtitle_bytes_total({
                bytes: bytesDone,
                total: totalBytes,
              }),
            );
          }
        }
      }
      break;
    case "operationIndexSnapshot":
      {
        const snapshot = firstOp.op.value.snapshot;
        if (!snapshot) break;
        info.subtitleComponents.push(
          m.op_subtitle_id({ id: normalizeSnapshotId(snapshot.id) }),
        );
        if (snapshot.summary && snapshot.summary.totalBytesProcessed) {
          info.subtitleComponents.push(
            m.op_subtitle_summary({
              bytes: formatBytes(Number(snapshot.summary.totalBytesProcessed)),
              duration: formatDuration(snapshot.summary.totalDuration * 1000),
            }),
          );
        }
      }
      break;
    default:
      switch (firstOp.status) {
        case OperationStatus.STATUS_INPROGRESS:
          info.subtitleComponents.push(m.op_subtitle_running());
          break;
        case OperationStatus.STATUS_USER_CANCELLED:
          info.subtitleComponents.push(m.op_subtitle_cancelled_user());
          break;
        case OperationStatus.STATUS_SYSTEM_CANCELLED:
          info.subtitleComponents.push(m.op_subtitle_cancelled_system());
          break;
        default:
          if (duration > 100) {
            info.subtitleComponents.push(
              m.op_subtitle_took({ duration: formatDuration(duration) }),
            );
          }
          break;
      }
  }

  const { status, hidden } = computeFlowStatusAndHidden(
    firstOp.status,
    dedupedOps,
  );
  info.status = status;
  info.hidden = hidden;

  return info;
};

/**
 * Deduplicates flows that represent the same snapshot (repoGUID + snapshotID)
 * across different flow IDs (e.g. hub vs peer index ops, or an unlinked backup
 * flow and standalone snapshot index flow).
 *
 * Distinct failed/dry-run/skipped backup attempts (empty snapshotID) and other
 * operation types referencing a snapshot (e.g. RESTORE) are never merged or hidden.
 */
export const deduplicateFlowsForDisplay = (
  flows: FlowDisplayInfo[],
): FlowDisplayInfo[] => {
  const result: FlowDisplayInfo[] = [];
  const snapshotGroups = new Map<string, FlowDisplayInfo[]>();

  for (const flow of flows) {
    const isSnapshotFlow =
      flow.type === DisplayType.BACKUP || flow.type === DisplayType.SNAPSHOT;
    if (!isSnapshotFlow || !flow.snapshotID) {
      if (!flow.hidden) {
        result.push(flow);
      }
      continue;
    }

    const key = `${flow.repoGUID}\0${flow.snapshotID}`;
    let group = snapshotGroups.get(key);
    if (!group) {
      group = [];
      snapshotGroups.set(key, group);
    }
    group.push(flow);
  }

  for (const group of snapshotGroups.values()) {
    if (group.some((f) => f.hidden)) {
      continue;
    }

    let canonicalSnapOp: Operation | undefined;
    for (const flow of group) {
      for (const op of flow.operations) {
        if (op.op.case !== "operationIndexSnapshot") continue;
        if (
          !canonicalSnapOp ||
          shouldPreferIndexSnapshotOp(op, canonicalSnapOp)
        ) {
          canonicalSnapOp = op;
        }
      }
    }

    if (canonicalSnapOp && isIndexSnapshotForgot(canonicalSnapOp)) {
      continue;
    }

    let primary = group[0];
    for (let i = 1; i < group.length; i++) {
      const cand = group[i];
      const candIsBackup = cand.type === DisplayType.BACKUP;
      const primIsBackup = primary.type === DisplayType.BACKUP;
      if (candIsBackup !== primIsBackup) {
        if (candIsBackup) primary = cand;
        continue;
      }
      if (canonicalSnapOp) {
        const candHasCanon = cand.operations.some(
          (op) => op.id === canonicalSnapOp!.id,
        );
        const primHasCanon = primary.operations.some(
          (op) => op.id === canonicalSnapOp!.id,
        );
        if (candHasCanon !== primHasCanon) {
          if (candHasCanon) primary = cand;
          continue;
        }
      }
      if (cand.flowID < primary.flowID) {
        primary = cand;
      }
    }

    if (primary.hidden) {
      continue;
    }

    if (
      canonicalSnapOp &&
      !primary.operations.some((op) => op.id === canonicalSnapOp!.id)
    ) {
      if (primary.type === DisplayType.SNAPSHOT) {
        const refreshed = displayInfoForFlow([canonicalSnapOp]);
        if (!refreshed.hidden) {
          result.push(refreshed);
        }
      } else {
        const mergedOps = [
          ...primary.operations.filter(
            (op) => op.op.case !== "operationIndexSnapshot",
          ),
          canonicalSnapOp,
        ];
        const { status, hidden } = computeFlowStatusAndHidden(
          mergedOps[0]?.status ?? primary.status,
          mergedOps,
        );
        if (!hidden) {
          result.push({
            ...primary,
            status,
            hidden,
            snapshotID:
              primary.snapshotID || getSnapshotIDForOp(canonicalSnapOp),
            operations: mergedOps,
          });
        }
      }
    } else {
      result.push(primary);
    }
  }

  return result;
};

export const getTypeForDisplay = (op: Operation) => {
  switch (op.op.case) {
    case "operationBackup":
      if (op.op.value.dryRun) return DisplayType.BACKUP_DRYRUN;
      return DisplayType.BACKUP;
    case "operationIndexSnapshot":
      return DisplayType.SNAPSHOT;
    case "operationForget":
      return DisplayType.FORGET;
    case "operationPrune":
      return DisplayType.PRUNE;
    case "operationCheck":
      return DisplayType.CHECK;
    case "operationRestore":
      return DisplayType.RESTORE;
    case "operationStats":
      return DisplayType.STATS;
    case "operationRunHook":
      return DisplayType.RUNHOOK;
    case "operationRunCommand":
      return DisplayType.RUNCOMMAND;
    default:
      return DisplayType.UNKNOWN;
  }
};

export const displayTypeToString = (type: DisplayType) => {
  switch (type) {
    case DisplayType.BACKUP:
      return m.op_type_backup();
    case DisplayType.BACKUP_DRYRUN:
      return m.op_type_dry_run_backup();
    case DisplayType.SNAPSHOT:
      return m.op_type_snapshot();
    case DisplayType.FORGET:
      return m.op_type_forget();
    case DisplayType.PRUNE:
      return m.op_type_prune();
    case DisplayType.CHECK:
      return m.op_type_check();
    case DisplayType.RESTORE:
      return m.op_type_restore();
    case DisplayType.STATS:
      return m.op_type_stats();
    case DisplayType.RUNHOOK:
      return m.op_type_run_hook();
    case DisplayType.RUNCOMMAND:
      return m.op_type_run_command();
    default:
      return m.op_type_unknown();
  }
};

export const colorForStatus = (status: OperationStatus) => {
  switch (status) {
    case OperationStatus.STATUS_PENDING:
      return "grey";
    case OperationStatus.STATUS_INPROGRESS:
      return "blue";
    case OperationStatus.STATUS_ERROR:
      return "red";
    case OperationStatus.STATUS_WARNING:
      return "orange";
    case OperationStatus.STATUS_SUCCESS:
      return "green";
    case OperationStatus.STATUS_USER_CANCELLED:
      return "orange";
    default:
      return "grey";
  }
};

export const nameForStatus = (status: OperationStatus) => {
  switch (status) {
    case OperationStatus.STATUS_PENDING:
      return m.op_status_pending();
    case OperationStatus.STATUS_INPROGRESS:
      return m.op_status_in_progress();
    case OperationStatus.STATUS_ERROR:
      return m.op_status_error();
    case OperationStatus.STATUS_WARNING:
      return m.op_status_warning();
    case OperationStatus.STATUS_SUCCESS:
      return m.op_status_success();
    case OperationStatus.STATUS_USER_CANCELLED:
      return m.op_status_cancelled();
    case OperationStatus.STATUS_SYSTEM_CANCELLED:
      return m.op_status_cancelled();
    default:
      return m.op_type_unknown();
  }
};
