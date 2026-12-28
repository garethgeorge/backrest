// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
  denormalizeSnapshotPath,
  formatBytes,
  formatCoarseDuration,
  formatDate,
  formatDuration,
  formatMonth,
  formatRemainingTime,
  formatRestoreTargetPath,
  formatTime,
  localISOTime,
  normalizeSnapshotId,
} from "./formatting";

describe("formatBytes", () => {
  it("returns 0B for zero, undefined, and falsy inputs", () => {
    expect(formatBytes(0)).toBe("0B");
    expect(formatBytes(undefined)).toBe("0B");
  });

  it("keeps small values in bytes", () => {
    expect(formatBytes(1)).toBe("1 B");
    expect(formatBytes(1023)).toBe("1023 B");
  });

  it("does not convert at exactly 1024 (strict > boundary)", () => {
    expect(formatBytes(1024)).toBe("1024 B");
  });

  it("crosses the KiB boundary just above 1024", () => {
    expect(formatBytes(1025)).toBe("1 KiB");
  });

  it("does not convert at exactly 1024 KiB", () => {
    expect(formatBytes(1024 * 1024)).toBe("1024 KiB");
  });

  it("crosses the MiB boundary just above 1024 KiB", () => {
    expect(formatBytes(1024 * 1024 + 1)).toBe("1 MiB");
  });

  it("does not convert at exactly 1024 MiB", () => {
    expect(formatBytes(1024 * 1024 * 1024)).toBe("1024 MiB");
  });

  it("crosses the GiB boundary just above 1024 MiB", () => {
    expect(formatBytes(1024 * 1024 * 1024 + 1)).toBe("1 GiB");
  });

  it("rounds to 2 decimal places", () => {
    // 1500 bytes -> 1.46484375 KiB, rounded to 1.46
    expect(formatBytes(1500)).toBe("1.46 KiB");
  });

  it("parses string input", () => {
    expect(formatBytes("2048")).toBe("2 KiB");
  });
});

describe("formatDuration", () => {
  it("returns an empty string for falsy, non-zero-safe input", () => {
    expect(formatDuration(undefined as unknown as number)).toBe("");
    expect(formatDuration(null as unknown as number)).toBe("");
  });

  it("treats an explicit zero duration as 0 of the min unit", () => {
    expect(formatDuration(0)).toBe("0s");
  });

  it("formats sub-minute durations in seconds (fast path)", () => {
    expect(formatDuration(1000)).toBe("1s");
    expect(formatDuration(45_000)).toBe("45s");
    expect(formatDuration(59_000)).toBe("59s");
  });

  it("formats minutes and seconds once at or above a minute", () => {
    expect(formatDuration(60_000)).toBe("1m");
    expect(formatDuration(90_000)).toBe("1m30s");
  });

  it("formats hours, minutes, and seconds", () => {
    expect(formatDuration(3_661_000)).toBe("1h1m1s");
  });

  it("formats negative durations with a leading minus sign (fast path applies below 60s magnitude check)", () => {
    // Note: the fast path only checks `ms < 60_000`, which is also true for any
    // negative value, so negative durations always render in seconds unless
    // options are supplied.
    expect(formatDuration(-90_000)).toBe("-90s");
  });

  it("respects minUnit to drop smaller units", () => {
    expect(formatDuration(3_661_000, { minUnit: "m" })).toBe("1h1m");
    expect(formatDuration(-90_000, { minUnit: "m" })).toBe("-1m");
  });

  it("respects maxUnit to drop larger units", () => {
    // 90_000_000ms = 1 day 1 hour; capping at "h" hides the day component.
    expect(formatDuration(90_000_000)).toBe("1d1h");
    expect(formatDuration(90_000_000, { maxUnit: "h" })).toBe("1h");
  });
});

describe("formatCoarseDuration", () => {
  it("keeps seconds under an hour", () => {
    expect(formatCoarseDuration(0)).toBe("0s");
    expect(formatCoarseDuration(45)).toBe("45s");
    expect(formatCoarseDuration(59)).toBe("59s");
    expect(formatCoarseDuration(60)).toBe("1m");
    expect(formatCoarseDuration(200)).toBe("3m20s");
    expect(formatCoarseDuration(3599)).toBe("59m59s");
  });

  it("drops seconds from one hour up", () => {
    expect(formatCoarseDuration(3600)).toBe("1h");
    expect(formatCoarseDuration(3659)).toBe("1h");
    expect(formatCoarseDuration(7199)).toBe("1h59m");
    expect(formatCoarseDuration(8130)).toBe("2h15m");
  });

  it("drops minutes from one day up", () => {
    expect(formatCoarseDuration(86399)).toBe("23h59m");
    expect(formatCoarseDuration(24 * 3600)).toBe("1d");
    expect(formatCoarseDuration(26 * 3600 + 59 * 60)).toBe("1d2h");
  });

  it("returns an empty string for negative or non-finite inputs", () => {
    expect(formatCoarseDuration(-1)).toBe("");
    expect(formatCoarseDuration(-3661)).toBe("");
    expect(formatCoarseDuration(NaN)).toBe("");
    expect(formatCoarseDuration(Infinity)).toBe("");
    expect(formatCoarseDuration(-Infinity)).toBe("");
  });
});

describe("formatRemainingTime", () => {
  it("returns an empty string when there is no estimate", () => {
    expect(formatRemainingTime(0, 10, 1)).toBe("");
    expect(formatRemainingTime(0.5, 10, 1)).toBe("");
    expect(formatRemainingTime(0.99, 10, 1)).toBe("");
    expect(formatRemainingTime(-5, 10, 1)).toBe("");
    expect(formatRemainingTime(NaN, 10, 1)).toBe("");
    expect(formatRemainingTime(Infinity, 10, 1)).toBe("");
    expect(formatRemainingTime(-Infinity, 10, 1)).toBe("");
  });

  it("prefixes the coarse duration with ~", () => {
    expect(formatRemainingTime(1, 10, 1)).toBe("~1s");
    expect(formatRemainingTime(200, 10, 1)).toBe("~3m20s");
    expect(formatRemainingTime(8130, 10, 1)).toBe("~2h15m");
    expect(formatRemainingTime(26 * 3600, 10, 1)).toBe("~1d2h");
  });

  it.each([
    [0, 1024],
    [9, 1024],
    [10, 0],
    [60, 0],
    [NaN, 1024],
    [10, NaN],
  ])("hides startup estimates at %s seconds and %s bytes", (elapsed, bytes) => {
    expect(formatRemainingTime(200, elapsed, bytes)).toBe("");
  });
});

describe("normalizeSnapshotId", () => {
  it("truncates a snapshot id to 8 characters", () => {
    expect(normalizeSnapshotId("abcdef1234567890")).toBe("abcdef12");
  });

  it("returns the whole string when shorter than 8 characters", () => {
    expect(normalizeSnapshotId("abc")).toBe("abc");
  });

  it("returns an empty string for empty input", () => {
    expect(normalizeSnapshotId("")).toBe("");
  });
});

describe("formatDate", () => {
  it("formats a fixed timestamp as a date-only string", () => {
    // 2021-01-15T00:00:00.000Z
    const result = formatDate(1610668800000);
    expect(result).toMatch(/^\d{2}\/\d{2}\/\d{4}$/);
  });

  it("accepts string and Date inputs equivalently to number", () => {
    const ms = 1610668800000;
    expect(formatDate(String(ms))).toBe(formatDate(ms));
    expect(formatDate(new Date(ms))).toBe(formatDate(ms));
  });
});

describe("formatMonth", () => {
  it("formats a fixed timestamp as a month/year string", () => {
    // 2021-01-15T00:00:00.000Z
    const result = formatMonth(1610668800000);
    expect(result).toMatch(/^\d{2}\/\d{4}$/);
  });
});

describe("formatTime", () => {
  it("formats a fixed timestamp including date and time components", () => {
    const result = formatTime(1610668800000);
    // Locale-dependent, but should contain a date and an hour:minute pairing.
    expect(result).toMatch(/\d{2}\/\d{2}\/\d{4}/);
    expect(result).toMatch(/\d{1,2}:\d{2}/);
  });
});

describe("localISOTime", () => {
  it("returns a valid ISO 8601 string", () => {
    const result = localISOTime(1610668800000);
    expect(result).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/);
  });

  it("is consistent across number, string, and Date input forms", () => {
    const ms = 1610668800000;
    expect(localISOTime(String(ms))).toBe(localISOTime(ms));
    expect(localISOTime(new Date(ms))).toBe(localISOTime(ms));
  });
});

describe("denormalizeSnapshotPath", () => {
  it("denormalizes Windows drive paths when windows is true", () => {
    expect(denormalizeSnapshotPath("/A", true)).toBe("A:\\");
    expect(denormalizeSnapshotPath("/a", true)).toBe("A:\\");
    expect(denormalizeSnapshotPath("/A/", true)).toBe("A:\\");
    expect(denormalizeSnapshotPath("/A///", true)).toBe("A:\\");
    expect(denormalizeSnapshotPath("/a/foo/bar", true)).toBe("A:\\foo\\bar");
    expect(
      denormalizeSnapshotPath(
        "/A/[portable]/[Internet]/Firefox/Data/profile",
        true,
      ),
    ).toBe("A:\\[portable]\\[Internet]\\Firefox\\Data\\profile");
    expect(denormalizeSnapshotPath("/C/Users/Alice/", true)).toBe(
      "C:\\Users\\Alice",
    );
  });

  it("does not mangle non-drive POSIX, UNC, or special prefixes on Windows", () => {
    expect(denormalizeSnapshotPath("/", true)).toBe("/");
    expect(denormalizeSnapshotPath("", true)).toBe("");
    expect(denormalizeSnapshotPath("/home/user/docs", true)).toBe(
      "/home/user/docs",
    );
    expect(denormalizeSnapshotPath("//server/share/dir", true)).toBe(
      "//server/share/dir",
    );
    expect(denormalizeSnapshotPath("/@/server/share", true)).toBe(
      "/@/server/share",
    );
    expect(denormalizeSnapshotPath("/1/foo", true)).toBe("/1/foo");
    expect(denormalizeSnapshotPath("\\A\\foo", true)).toBe("\\A\\foo");
  });

  it("returns paths unchanged when windows is false", () => {
    expect(
      denormalizeSnapshotPath(
        "/A/[portable]/[Internet]/Firefox/Data/profile",
        false,
      ),
    ).toBe("/A/[portable]/[Internet]/Firefox/Data/profile");
    expect(denormalizeSnapshotPath("/a/foo/bar", false)).toBe("/a/foo/bar");
    expect(denormalizeSnapshotPath("/A", false)).toBe("/A");
  });
});

describe("formatRestoreTargetPath", () => {
  const snapId = "abcdef1234567890";

  it("returns empty string (Downloads) for root paths on both Unix and Windows", () => {
    expect(formatRestoreTargetPath("/", snapId, false)).toBe("");
    expect(formatRestoreTargetPath("/", snapId, true)).toBe("");
    expect(formatRestoreTargetPath("", snapId, false)).toBe("");
    expect(formatRestoreTargetPath("", snapId, true)).toBe("");
  });

  it("formats Windows drive subpaths with backslashes and drive letter", () => {
    expect(
      formatRestoreTargetPath(
        "/A/[portable]/[Internet]/Firefox/Data/profile",
        snapId,
        true,
      ),
    ).toBe(
      "A:\\[portable]\\[Internet]\\Firefox\\Data\\profile-backrest-restore-abcdef12",
    );
    expect(formatRestoreTargetPath("/a/foo/bar", snapId, true)).toBe(
      "A:\\foo\\bar-backrest-restore-abcdef12",
    );
    expect(formatRestoreTargetPath("/C/Users/Alice/", snapId, true)).toBe(
      "C:\\Users\\Alice-backrest-restore-abcdef12",
    );
  });

  it("formats Windows drive root without leading hyphen", () => {
    expect(formatRestoreTargetPath("/A", snapId, true)).toBe(
      "A:\\backrest-restore-abcdef12",
    );
    expect(formatRestoreTargetPath("/A/", snapId, true)).toBe(
      "A:\\backrest-restore-abcdef12",
    );
  });

  it("handles already-native Windows drive paths safely", () => {
    expect(formatRestoreTargetPath("D:\\backups\\data", snapId, true)).toBe(
      "D:\\backups\\data-backrest-restore-abcdef12",
    );
    expect(formatRestoreTargetPath("D:\\", snapId, true)).toBe(
      "D:\\backrest-restore-abcdef12",
    );
  });

  it("defaults non-drive snapshot paths to Downloads on Windows", () => {
    expect(formatRestoreTargetPath("/home/user/docs", snapId, true)).toBe("");
    expect(formatRestoreTargetPath("/server/share/dir", snapId, true)).toBe("");
    expect(formatRestoreTargetPath("C:relative", snapId, true)).toBe("");
  });

  it("preserves POSIX paths on non-Windows systems", () => {
    expect(formatRestoreTargetPath("/home/user/docs", snapId, false)).toBe(
      "/home/user/docs-backrest-restore-abcdef12",
    );
    expect(
      formatRestoreTargetPath(
        "/A/[portable]/[Internet]/Firefox",
        snapId,
        false,
      ),
    ).toBe("/A/[portable]/[Internet]/Firefox-backrest-restore-abcdef12");
    expect(formatRestoreTargetPath("/var/log/", snapId, false)).toBe(
      "/var/log-backrest-restore-abcdef12",
    );
  });
});
