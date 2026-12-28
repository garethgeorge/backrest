import { Operation, OperationStatus } from "../../gen/ts/v1/operations_pb";
import {
  formatBytes,
  formatDuration,
  formatRemainingTime,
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

const primaryOpRank = (op: Operation): number => {
  switch (op.op.case) {
    case "operationBackup":
      return 0;
    case "operationRestore":
    case "operationPrune":
    case "operationCheck":
    case "operationForget":
    case "operationStats":
    case "operationRunCommand":
      return 1;
    case "operationIndexSnapshot":
      return 2;
    case "operationRunHook":
      return 3;
    default:
      return 4;
  }
};

export const displayInfoForFlow = (ops: Operation[]): FlowDisplayInfo => {
  const sortedOps = [...ops].sort((a, b) => Number(a.id - b.id));
  const firstOp = [...sortedOps].sort((a, b) => {
    const rankDiff = primaryOpRank(a) - primaryOpRank(b);
    if (rankDiff !== 0) return rankDiff;
    return Number(a.id - b.id);
  })[0];

  let snapshotID = getSnapshotIDForOp(firstOp);
  if (!snapshotID) {
    for (const op of sortedOps) {
      snapshotID = getSnapshotIDForOp(op);
      if (snapshotID) break;
    }
  }

  const info: FlowDisplayInfo = {
    flowID: firstOp.flowId,
    planID: firstOp.planId,
    repoID: firstOp.repoId,
    snapshotID,
    instanceID: firstOp.instanceId,
    type: getTypeForDisplay(firstOp),
    status: firstOp.status,
    displayTime: Number(firstOp.unixTimeStartMs),
    subtitleComponents: [],
    hidden: false,
    operations: sortedOps,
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
            if (firstOp.status === OperationStatus.STATUS_INPROGRESS) {
              const remaining = formatRemainingTime(
                Number(lastStatus.entry.value.secondsRemaining),
                Number(lastStatus.entry.value.secondsElapsed),
                Number(lastStatus.entry.value.bytesDone),
              );
              if (remaining) {
                info.subtitleComponents.push(
                  m.op_subtitle_remaining({ remaining }),
                );
              }
            }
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

  for (const op of sortedOps) {
    if (op.op.case === "operationIndexSnapshot") {
      if (op.op.value.forgot) {
        info.hidden = true;
      }
    } else if (op.op.case === "operationBackup") {
      if (op.op.value.snapshotForgot) {
        info.hidden = true;
      }
    }
    if (
      op.op.case === "operationRunHook" &&
      op.status === OperationStatus.STATUS_ERROR
    ) {
      if (info.status === OperationStatus.STATUS_SUCCESS) {
        info.status = OperationStatus.STATUS_WARNING;
      }
    } else if (
      op.status === OperationStatus.STATUS_INPROGRESS ||
      op.status === OperationStatus.STATUS_ERROR ||
      op.status === OperationStatus.STATUS_WARNING
    ) {
      info.status = op.status;
    }
  }

  return info;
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
