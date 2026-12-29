import React from "react";
import { create } from "@bufbuild/protobuf";
import { act, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { OperationListSchema, OperationSchema } from "../../../gen/ts/v1/operations_pb";
import { OpSelectorSchema } from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { alerts } from "../../components/common/Alerts";
import * as m from "../../paraglide/messages";
import { renderWithProviders } from "../../test/render";
import { StatsPanel, tooltipTimeLabel } from "./StatsPanel";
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

describe("StatsPanel", () => {
  it("handles bigint selectors, loading, startMs fallback, and post-unmount errors", async () => {
    const startMs = BigInt(Date.UTC(2025, 4, 1, 10, 0, 0)); let resolveOps!: (v: any) => void, rejectOps!: (err: Error) => void;
    vi.mocked(backrestService.getOperations).mockImplementationOnce(() => new Promise((r) => (resolveOps = r))).mockImplementationOnce(() => new Promise((_, rej) => (rejectOps = rej)));
    const selector = create(OpSelectorSchema, { repoGuid: "g1", ids: [42n], flowId: 7n });
    const { unmount } = renderWithProviders(React.createElement(StatsPanel, { selector })); expect(screen.queryByText(m.repo_tab_stats_no())).not.toBeInTheDocument();
    resolveOps(create(OperationListSchema, { operations: [create(OperationSchema, { id: 42n, unixTimeStartMs: startMs, unixTimeEndMs: 0n, op: { case: "operationStats", value: { stats: { totalSize: 2048n, totalUncompressedSize: 4096n, compressionRatio: 2, snapshotCount: 3n, totalBlobCount: 10n } } } })] }));
    expect((await screen.findAllByText(`${m.stats_kpi_latest()} · ${formatTime(Number(startMs))}`)).length).toBeGreaterThan(0);
    unmount(); const errorSpy = vi.spyOn(alerts, "error").mockClear(); renderWithProviders(React.createElement(StatsPanel, { selector })).unmount();
    await act(async () => { rejectOps(new Error("late failure")); await Promise.resolve(); }); expect(errorSpy).not.toHaveBeenCalled();
  });
});
