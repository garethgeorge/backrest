const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
export const formatBytes = (bytes?: number | string) => {
  if (!bytes) {
    return "0B";
  }
  if (typeof bytes === "string") {
    bytes = parseInt(bytes);
  }

  let unit = 0;
  while (bytes > 1024) {
    bytes /= 1024;
    unit++;
  }
  return `${Math.round(bytes * 100) / 100} ${units[unit]}`;
};

const fmtHourMinute = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
  day: "2-digit",
  month: "2-digit",
  year: "numeric",
});

const timezoneOffsetMs = new Date().getTimezoneOffset() * 60 * 1000;
// formatTime formats a time as YYYY-MM-DD at HH:MM AM/PM
export const formatTime = (time: number | string | Date) => {
  if (typeof time === "string") {
    time = parseInt(time);
  } else if (time instanceof Date) {
    time = time.getTime();
  }
  const d = new Date(time);
  return fmtHourMinute.format(d);
};

export const localISOTime = (time: number | string | Date) => {
  if (typeof time === "string") {
    time = parseInt(time);
  } else if (time instanceof Date) {
    time = time.getTime();
  }

  const d = new Date();
  d.setTime(time - timezoneOffsetMs);
  return d.toISOString();
};

const fmtDate = new Intl.DateTimeFormat(undefined, {
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
});
export const formatDate = (time: number | string | Date) => {
  if (typeof time === "string") {
    time = parseInt(time);
  } else if (time instanceof Date) {
    time = time.getTime();
  }
  let d = new Date();
  d.setTime(time);
  return fmtDate.format(d);
};

const fmtMonth = new Intl.DateTimeFormat("en-US", {
  year: "numeric",
  month: "2-digit",
});
export const formatMonth = (time: number | string | Date) => {
  if (typeof time === "string") {
    time = parseInt(time);
  } else if (time instanceof Date) {
    time = time.getTime();
  }
  let d = new Date();
  d.setTime(time);
  return fmtMonth.format(d);
};

const durationSteps = [1000, 60, 60, 24, Number.MAX_VALUE];
const durationFactors = [
  1,
  1000,
  60 * 1000,
  60 * 60 * 1000,
  24 * 60 * 60 * 1000,
];
const shortDurationUnits = ["ms", "s", "m", "h", "d"];
type DurationUnit = (typeof shortDurationUnits)[number];

export interface FormatDurationOptions {
  minUnit?: DurationUnit;
  maxUnit?: DurationUnit;
}

export const formatDuration = (ms: number, options?: FormatDurationOptions) => {
  if (!ms && ms !== 0) return "";

  if (!options && ms < 60 * 1000) {
    // If no options and less than a minute, show seconds
    // Performance optimization
    return `${Math.round(ms / 1000)}s`;
  }

  const minUnitIndex = options?.minUnit
    ? shortDurationUnits.indexOf(options.minUnit)
    : 1; // Don't show ms by default
  const maxUnitIndex = options?.maxUnit
    ? shortDurationUnits.indexOf(options.maxUnit)
    : shortDurationUnits.length - 1;

  const absMs = Math.abs(ms);
  let result = "";

  for (let i = maxUnitIndex; i >= minUnitIndex; i--) {
    const value = Math.floor(absMs / durationFactors[i]) % durationSteps[i];
    if (value > 0) {
      result += `${value}${shortDurationUnits[i]}`;
    }
  }

  if (!result) {
    result = `0${shortDurationUnits[minUnitIndex]}`;
  }

  return ms < 0 ? `-${result}` : result;
};

// Formats a duration given in seconds using at most two units, e.g. "3m20s",
// "2h15m" or "1d2h". Meant for progress readouts where full precision is noise.
export const formatCoarseDuration = (seconds: number) => {
  if (!Number.isFinite(seconds) || seconds < 0) return "";
  const minUnit =
    seconds >= 24 * 60 * 60 ? "h" : seconds >= 60 * 60 ? "m" : "s";
  return formatDuration(seconds * 1000, { minUnit });
};

// Formats an estimated time remaining given in seconds, e.g. "~2h15m".
// Returns an empty string when there is no estimate (zero or not finite).
export const formatRemainingTime = (
  seconds: number,
  secondsElapsed: number,
  bytesDone: number,
) => {
  // Suppress noisy startup estimates until the backup has processed data.
  if (
    !Number.isFinite(seconds) ||
    seconds < 1 ||
    !Number.isFinite(secondsElapsed) ||
    secondsElapsed < 10 ||
    !Number.isFinite(bytesDone) ||
    bytesDone <= 0
  )
    return "";
  return `~${formatCoarseDuration(seconds)}`;
};

export const normalizeSnapshotId = (id: string) => {
  return id.substring(0, 8);
};

/**
 * Converts a restic-normalized Windows drive path (e.g. "/A", "/A/foo/bar",
 * "/a/foo/bar") into a native Windows path ("A:\\", "A:\\foo\\bar").
 *
 * Non-Windows environments, non-drive POSIX paths (e.g. "/home/user/foo"),
 * UNC paths ("//server/share"), and non-letter prefixes ("/@/...", "/1/foo")
 * are returned unchanged.
 */
export const denormalizeSnapshotPath = (
  snapshotPath: string,
  windows: boolean,
): string => {
  if (!windows || !snapshotPath) {
    return snapshotPath;
  }
  const match = /^\/([a-zA-Z])(?:\/(.*))?$/.exec(snapshotPath);
  if (!match) {
    return snapshotPath;
  }
  const drive = match[1].toUpperCase();
  const rest = match[2];
  if (!rest) {
    return `${drive}:\\`;
  }
  const trimmedRest = rest.replace(/^\/+|\/+$/g, "");
  if (!trimmedRest) {
    return `${drive}:\\`;
  }
  return `${drive}:\\${trimmedRest.replace(/\//g, "\\")}`;
};

/**
 * Computes the default target path populated in RestoreModal for a snapshot entry.
 *
 * Returns "" (restoring to Downloads) for the snapshot root "/" and on Windows
 * when the snapshot path has no Windows drive letter (e.g. POSIX paths from a
 * non-Windows snapshot) so Windows never resolves a leading "/" against an
 * arbitrary working drive.
 */
export const formatRestoreTargetPath = (
  snapshotPath: string,
  snapshotId: string,
  windows: boolean,
): string => {
  if (!snapshotPath || snapshotPath === "/" || snapshotPath === "\\") {
    return "";
  }
  const suffix = `backrest-restore-${normalizeSnapshotId(snapshotId)}`;

  if (windows) {
    let winPath = denormalizeSnapshotPath(snapshotPath, true);
    if (/^[a-zA-Z]:(?:[\\/].*)?$/.test(winPath)) {
      winPath = winPath[0].toUpperCase() + winPath.slice(1).replace(/\//g, "\\");
      if (/^[a-zA-Z]:\\?$/.test(winPath)) {
        return `${winPath[0]}:\\${suffix}`;
      }
      winPath = winPath.replace(/\\+$/, "");
      return `${winPath}-${suffix}`;
    }
    return "";
  }

  const trimmed = snapshotPath.replace(/\/+$/, "");
  if (!trimmed) {
    return "";
  }
  return `${trimmed}-${suffix}`;
};
