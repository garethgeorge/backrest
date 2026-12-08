import { describe, expect, it } from "vitest";
import { tooltipTimeLabel } from "./StatsPanel";
import { formatTime } from "../../lib/formatting";

describe("tooltipTimeLabel", () => {
  const t1 = Date.UTC(2025, 0, 10, 12, 0, 0);
  const t2 = Date.UTC(2025, 0, 11, 12, 0, 0);
  const data = [{ time: t1 }, { time: t2 }] as any;

  it("never shows the epoch for an out-of-range tooltip position", () => {
    const label = tooltipTimeLabel(0, data);
    expect(label).toBe(formatTime(t1));
    expect(label).not.toContain("1970");
  });

  it("snaps a position to the nearest real data point", () => {
    expect(tooltipTimeLabel(t2 - 1000, data)).toBe(formatTime(t2));
    expect(tooltipTimeLabel(t1, data)).toBe(formatTime(t1));
  });

  it("returns an empty label for missing or empty input", () => {
    expect(tooltipTimeLabel(undefined, data)).toBe("");
    expect(tooltipTimeLabel(t1, [])).toBe("");
  });
});
