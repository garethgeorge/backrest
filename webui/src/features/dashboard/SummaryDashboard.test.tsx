import { create } from "@bufbuild/protobuf";
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import {
  OperationEvent,
  OperationEventSchema,
  OperationListSchema,
  OperationSchema,
  OperationStatus,
} from "../../../gen/ts/v1/operations_pb";
import {
  SummaryDashboardResponseSchema,
  SummaryDashboardResponse_DayStatusBucket,
  SummaryDashboardResponse_DayStatusBucketSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { makeEventStream } from "../../test/mocks/client";
import * as m from "../../paraglide/messages";
import { makeConfig, makePlan, makeRepo } from "../../test/proto";
import { renderWithProviders } from "../../test/render";
import { SummaryDashboard } from "./SummaryDashboard";

const MS_PER_DAY = 86_400_000;

function makeEmpty30DayBuckets(
  nowMs: number,
  overdue = false,
): SummaryDashboardResponse_DayStatusBucket[] {
  const today = new Date(nowMs);
  today.setHours(0, 0, 0, 0);
  const todayMs = today.getTime();
  return Array.from({ length: 30 }, (_, i) =>
    create(SummaryDashboardResponse_DayStatusBucketSchema, {
      timestampMs: BigInt(todayMs - (29 - i) * MS_PER_DAY),
      overdue,
    }),
  );
}

describe("SummaryDashboard", () => {
  it("shows last backup status and 'No backups in the last 30 days' for non-scheduled plans older than 30 days", async () => {
    const nowMs = Date.now();
    const fortyFiveDaysAgoMs = nowMs - 45 * MS_PER_DAY;
    const config = makeConfig({
      repos: [makeRepo({ id: "archive-repo", guid: "archive-repo-guid" })],
      plans: [
        makePlan({
          id: "manual-archive",
          repo: "archive-repo",
          schedule: { schedule: { case: "disabled", value: true } },
        }),
      ],
    });

    vi.mocked(backrestService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "manual-archive",
            protectedBytes: 5_000_000n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(fortyFiveDaysAgoMs)],
              durationMs: [60_000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [1_000_000n],
            },
            historyLast30days: makeEmpty30DayBuckets(nowMs, false),
          },
        ],
        repoSummaries: [
          {
            id: "archive-repo",
            protectedBytes: 5_000_000n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(fortyFiveDaysAgoMs)],
              durationMs: [60_000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [1_000_000n],
            },
            historyLast30days: makeEmpty30DayBuckets(nowMs, false),
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(await screen.findByText(m.dashboard_hero_ok())).toBeInTheDocument();
    const ago = m.dashboard_time_days_ago({ count: 45 });
    expect(
      screen.getByText(m.dashboard_hero_last_backup({ ago })),
    ).toBeInTheDocument();
    expect(screen.getAllByText(ago).length).toBeGreaterThanOrEqual(2);
    expect(
      screen.getAllByText(m.dashboard_history_no_backups_30d()),
    ).toHaveLength(2);

    expect(
      screen.queryByText(m.dashboard_state_label_idle()),
    ).not.toBeInTheDocument();
    expect(screen.queryByText(m.dashboard_hero_idle())).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_history_all_backed_up()),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_activity_no_backups()),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_repo_window_30d()),
    ).not.toBeInTheDocument();
  });

  it("does not display 'No backups yet' when 30-day history indicates older backups even if recentBackups is empty", async () => {
    const nowMs = Date.now();
    const config = makeConfig({
      repos: [makeRepo({ id: "archive-repo", guid: "archive-repo-guid" })],
      plans: [
        makePlan({
          id: "legacy-archive",
          repo: "archive-repo",
          schedule: { schedule: { case: "disabled", value: true } },
        }),
      ],
    });

    vi.mocked(backrestService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "legacy-archive",
            historyLast30days: makeEmpty30DayBuckets(nowMs, false),
          },
        ],
        repoSummaries: [
          {
            id: "archive-repo",
            historyLast30days: makeEmpty30DayBuckets(nowMs, false),
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    const matches = await screen.findAllByText(
      m.dashboard_history_no_backups_30d(),
    );
    expect(matches.length).toBe(4); // 2 status labels + 2 history strip summaries
    expect(
      screen.queryByText(m.dashboard_state_label_idle()),
    ).not.toBeInTheDocument();
  });

  it("displays 'No backups yet' and 'Backup history will fill in as it runs' when zero backups exist", async () => {
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "empty-repo", guid: "empty-repo-guid" })],
      plans: [
        makePlan({
          id: "fresh-plan",
          repo: "empty-repo",
          schedule: { schedule: { case: "disabled", value: true } },
        }),
      ],
    });

    vi.mocked(backrestService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "fresh-plan",
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                overdue: false,
              }),
            ],
          },
        ],
        repoSummaries: [
          {
            id: "empty-repo",
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                overdue: false,
              }),
            ],
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(
      await screen.findByText(m.dashboard_hero_idle()),
    ).toBeInTheDocument();
    expect(screen.getByText(m.dashboard_hero_no_backups())).toBeInTheDocument();
    expect(screen.getAllByText(m.dashboard_state_label_idle())).toHaveLength(2);
    expect(screen.getAllByText(m.dashboard_history_no_data())).toHaveLength(2);
    expect(
      screen.queryByText(m.dashboard_history_all_backed_up()),
    ).not.toBeInTheDocument();
  });

  it("displays 30d counts and 'Backed up every day since you started' for a plan backed up today", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "active-repo", guid: "active-repo-guid" })],
      plans: [
        makePlan({
          id: "active-plan",
          repo: "active-repo",
        }),
      ],
    });

    vi.mocked(backrestService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "active-plan",
            backupsSuccessLast30days: 1n,
            protectedBytes: 1024n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 5000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [512n],
            },
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                statusCounts: [
                  { status: OperationStatus.STATUS_SUCCESS, count: 1n },
                ],
              }),
            ],
          },
        ],
        repoSummaries: [
          {
            id: "active-repo",
            backupsSuccessLast30days: 1n,
            protectedBytes: 1024n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 5000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [512n],
            },
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                statusCounts: [
                  { status: OperationStatus.STATUS_SUCCESS, count: 1n },
                ],
              }),
            ],
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(
      await screen.findAllByText(m.dashboard_history_all_backed_up()),
    ).toHaveLength(2);
    expect(
      screen.getByText(m.dashboard_repo_ok({ count: 1 })),
    ).toBeInTheDocument();
  });

  it("refreshes summary and clears live scanning state when an in-progress backup finishes", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "live-repo", guid: "live-repo-guid" })],
      plans: [makePlan({ id: "live-plan", repo: "live-repo" })],
    });

    const stream = makeEventStream<OperationEvent>();
    vi.mocked(backrestService.getOperationEvents).mockReturnValue(stream.stream);
    vi.mocked(backrestService.getOperations).mockResolvedValue(
      create(OperationListSchema, {
        operations: [
          create(OperationSchema, {
            id: 1n,
            flowId: 1n,
            planId: "live-plan",
            repoId: "live-repo",
            status: OperationStatus.STATUS_INPROGRESS,
            op: { case: "operationBackup", value: {} },
          }),
        ],
      }),
    );

    vi.mocked(backrestService.getSummaryDashboard)
      .mockResolvedValueOnce(
        create(SummaryDashboardResponseSchema, {
          configPath: "/etc/backrest/config.json",
          dataPath: "/var/lib/backrest",
          planSummaries: [
            {
              id: "live-plan",
              recentBackups: {
                flowId: [1n],
                timestampMs: [BigInt(nowMs - 1000)],
                durationMs: [0n],
                status: [OperationStatus.STATUS_INPROGRESS],
                bytesAdded: [0n],
              },
              historyLast30days: [
                create(SummaryDashboardResponse_DayStatusBucketSchema, {
                  timestampMs: BigInt(today.getTime()),
                  statusCounts: [
                    { status: OperationStatus.STATUS_INPROGRESS, count: 1n },
                  ],
                }),
              ],
            },
          ],
          repoSummaries: [],
        }),
      )
      .mockResolvedValueOnce(
        create(SummaryDashboardResponseSchema, {
          configPath: "/etc/backrest/config.json",
          dataPath: "/var/lib/backrest",
          planSummaries: [
            {
              id: "live-plan",
              backupsSuccessLast30days: 1n,
              recentBackups: {
                flowId: [1n],
                timestampMs: [BigInt(nowMs)],
                durationMs: [1000n],
                status: [OperationStatus.STATUS_SUCCESS],
                bytesAdded: [512n],
              },
              historyLast30days: [
                create(SummaryDashboardResponse_DayStatusBucketSchema, {
                  timestampMs: BigInt(today.getTime()),
                  statusCounts: [
                    { status: OperationStatus.STATUS_SUCCESS, count: 1n },
                  ],
                }),
              ],
            },
          ],
          repoSummaries: [],
        }),
      );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(
      await screen.findByText(m.dashboard_card_progress_scanning()),
    ).toBeInTheDocument();

    stream.emit(
      create(OperationEventSchema, {
        event: {
          case: "updatedOperations",
          value: {
            operations: [
              create(OperationSchema, {
                id: 1n,
                flowId: 1n,
                planId: "live-plan",
                repoId: "live-repo",
                status: OperationStatus.STATUS_SUCCESS,
                op: { case: "operationBackup", value: {} },
              }),
            ],
          },
        },
      }),
    );

    await waitFor(() =>
      expect(backrestService.getSummaryDashboard).toHaveBeenCalledTimes(2),
    );
    expect(
      (await screen.findAllByText(m.dashboard_state_label_ok())).length,
    ).toBeGreaterThanOrEqual(1);
    expect(
      screen.queryByText(m.dashboard_card_progress_scanning()),
    ).not.toBeInTheDocument();

    stream.end();
  });

  it("does not count STATUS_PENDING-only buckets as completed backups and makes history cells keyboard-accessible", async () => {
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "pending-repo", guid: "pending-repo-guid" })],
      plans: [makePlan({ id: "pending-plan", repo: "pending-repo" })],
    });

    vi.mocked(backrestService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "pending-plan",
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                statusCounts: [
                  { status: OperationStatus.STATUS_PENDING, count: 1n },
                ],
              }),
            ],
          },
        ],
        repoSummaries: [],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(
      await screen.findByText(m.dashboard_history_no_data()),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_history_all_backed_up()),
    ).not.toBeInTheDocument();

    const todayLabel = today.toLocaleDateString();
    const todayCell = screen.getByLabelText(
      new RegExp(`^${todayLabel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}:`),
    );
    expect(todayCell).toHaveAttribute("tabindex", "0");
  });
});
