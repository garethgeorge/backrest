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
} from "../../../gen/ts/v1/uiservice_pb";
import { backrestService, backrestUIService } from "../../api/client";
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

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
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

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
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

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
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

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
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

    vi.mocked(backrestUIService.getSummaryDashboard)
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
              protectedBytes: 1024n,
              totalSnapshots: 1n,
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
      expect(backrestUIService.getSummaryDashboard).toHaveBeenCalledTimes(2),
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

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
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

  it("displays repo-level retention with (Repository policy) when repo forget schedule is active and formats all retention policies", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [
        makeRepo({
          id: "repo-managed",
          guid: "repo-managed-guid",
          forgetPolicy: {
            schedule: {
              schedule: { case: "maxFrequencyDays", value: 1 },
            },
            retention: {
              policy: {
                case: "policyTimeBucketed",
                value: { daily: 7, weekly: 4, keepLastN: 2 },
              },
            },
          },
        }),
        makeRepo({
          id: "repo-disabled-forget",
          guid: "repo-disabled-forget-guid",
          forgetPolicy: {
            schedule: {
              schedule: { case: "disabled", value: true },
            },
            retention: {
              policy: { case: "policyKeepLastN", value: 99 },
            },
          },
        }),
        makeRepo({
          id: "repo-keep-all",
          guid: "repo-keep-all-guid",
          forgetPolicy: {
            schedule: {
              schedule: { case: "cron", value: "0 3 * * *" },
            },
            retention: {
              policy: { case: "policyKeepAll", value: true },
            },
          },
        }),
      ],
      plans: [
        makePlan({
          id: "plan-overridden",
          repo: "repo-managed",
          retention: {
            policy: {
              case: "policyTimeBucketed",
              value: { hourly: 24 },
            },
          },
        }),
        makePlan({
          id: "plan-count",
          repo: "repo-disabled-forget",
          retention: {
            policy: { case: "policyKeepLastN", value: 5 },
          },
        }),
        makePlan({
          id: "plan-all",
          repo: "repo-keep-all",
          retention: {
            policy: { case: "policyKeepLastN", value: 1 },
          },
        }),
      ],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          { id: "plan-overridden" },
          { id: "plan-count" },
          { id: "plan-all" },
        ],
        repoSummaries: [
          { id: "repo-managed" },
          { id: "repo-disabled-forget" },
          { id: "repo-keep-all" },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    const repoBucketedPolicy = m.dashboard_card_retention({
      parts: [
        m.dashboard_retention_daily({ count: 7 }),
        m.dashboard_retention_weekly({ count: 4 }),
        m.dashboard_retention_latest({ count: 2 }),
      ].join(", "),
    });
    expect(
      await screen.findByText(
        m.dashboard_card_retention_repo({ policy: repoBucketedPolicy }),
      ),
    ).toBeInTheDocument();
    // RepoCard also renders the repo-level retention footer.
    expect(screen.getByText(repoBucketedPolicy)).toBeInTheDocument();
    // Overridden plan retention must NOT be shown.
    expect(
      screen.queryByText(
        m.dashboard_card_retention({
          parts: m.dashboard_retention_hourly({ count: 24 }),
        }),
      ),
    ).not.toBeInTheDocument();

    // Disabled repo forget schedule does NOT override plan retention or render on RepoCard.
    expect(
      screen.getByText(m.dashboard_retention_keep_last_n({ count: 5 })),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_retention_keep_last_n({ count: 99 })),
    ).not.toBeInTheDocument();

    // Repo policyKeepAll overrides plan policyKeepLastN on plan-all and renders on RepoCard.
    const keepAllText = m.dashboard_retention_keep_all();
    expect(
      screen.getByText(
        m.dashboard_card_retention_repo({ policy: keepAllText }),
      ),
    ).toBeInTheDocument();
    expect(screen.getByText(keepAllText)).toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_retention_keep_last_one()),
    ).not.toBeInTheDocument();
  });

  it("displays 'Managed externally' and snapshot count for stats-only repos without backup operations", async () => {
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [
        makeRepo({ id: "ext-repo", guid: "ext-repo-guid" }),
        makeRepo({ id: "snaps-only-repo", guid: "snaps-only-repo-guid" }),
      ],
      plans: [],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [],
        repoSummaries: [
          {
            id: "ext-repo",
            protectedBytes: 5_000_000n,
            totalSnapshots: 42n,
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
              }),
            ],
          },
          {
            id: "snaps-only-repo",
            protectedBytes: 0n,
            totalSnapshots: 3n,
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
              }),
            ],
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(
      await screen.findAllByText(m.dashboard_state_label_external()),
    ).toHaveLength(2);
    expect(screen.getByText("42")).toBeInTheDocument();
    expect(screen.getByText("3")).toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_state_label_idle()),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_history_all_backed_up()),
    ).not.toBeInTheDocument();
  });

  it("shows 'No snapshots' when backup history exists but all snapshots were forgotten, and keeps 'Backed up' when active snapshots exist", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "pruned-repo", guid: "pruned-repo-guid" })],
      plans: [makePlan({ id: "pruned-plan", repo: "pruned-repo" })],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "pruned-plan",
            backupsSuccessLast30days: 1n,
            protectedBytes: 0n,
            totalSnapshots: 0n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 120_000)],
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
            id: "pruned-repo",
            backupsSuccessLast30days: 1n,
            protectedBytes: 0n,
            totalSnapshots: 0n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 120_000)],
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
      await screen.findByText(m.dashboard_hero_no_snapshots()),
    ).toBeInTheDocument();
    expect(
      screen.getAllByText(m.dashboard_state_label_no_snapshots()),
    ).toHaveLength(2);
    // Only the 2 HistoryStrip legends should render dashboard_state_label_ok, not the cards.
    expect(
      screen.getAllByText(m.dashboard_state_label_ok()),
    ).toHaveLength(2);
    expect(screen.queryByText(m.dashboard_hero_ok())).not.toBeInTheDocument();
    expect(
      screen.queryByText(m.dashboard_card_protected()),
    ).not.toBeInTheDocument();
    // HistoryStrip and RecentActivity remain intact.
    expect(
      screen.getAllByText(m.dashboard_history_all_backed_up()),
    ).toHaveLength(2);
    expect(
      screen.getByText(m.dashboard_activity_row_completed()),
    ).toBeInTheDocument();
  });

  it("keeps hero as 'Everything's backed up' when at least one plan has active snapshots (even empty-dir backup with totalSnapshots > 0)", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "shared-repo", guid: "shared-repo-guid" })],
      plans: [
        makePlan({ id: "empty-dir-plan", repo: "shared-repo" }),
        makePlan({ id: "pruned-plan", repo: "shared-repo" }),
      ],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "empty-dir-plan",
            backupsSuccessLast30days: 1n,
            protectedBytes: 0n,
            totalSnapshots: 1n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 60_000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [0n],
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
          {
            id: "pruned-plan",
            backupsSuccessLast30days: 1n,
            protectedBytes: 0n,
            totalSnapshots: 0n,
            recentBackups: {
              flowId: [2n],
              timestampMs: [BigInt(nowMs - 120_000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [0n],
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
            id: "shared-repo",
            backupsSuccessLast30days: 2n,
            protectedBytes: 0n,
            totalSnapshots: 1n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 60_000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_SUCCESS],
              bytesAdded: [0n],
            },
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                statusCounts: [
                  { status: OperationStatus.STATUS_SUCCESS, count: 2n },
                ],
              }),
            ],
          },
        ],
      }),
    );

    renderWithProviders(<SummaryDashboard />, { config });

    expect(await screen.findByText(m.dashboard_hero_ok())).toBeInTheDocument();
    expect(
      screen.getByText(m.dashboard_state_label_no_snapshots()),
    ).toBeInTheDocument();
    // Both empty-dir-plan and shared-repo have totalSnapshots === 1, so they show "Backed up"
    // (2 card status labels + 3 HistoryStrip legend entries = 5).
    expect(screen.getAllByText(m.dashboard_state_label_ok())).toHaveLength(5);
  });

  it("shows 'No snapshots' for STATUS_WARNING history when all snapshots were forgotten", async () => {
    const nowMs = Date.now();
    const today = new Date(nowMs);
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "warn-repo", guid: "warn-repo-guid" })],
      plans: [makePlan({ id: "warn-plan", repo: "warn-repo" })],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "warn-plan",
            backupsWarningLast30days: 1n,
            protectedBytes: 0n,
            totalSnapshots: 0n,
            recentBackups: {
              flowId: [1n],
              timestampMs: [BigInt(nowMs - 60_000)],
              durationMs: [1000n],
              status: [OperationStatus.STATUS_WARNING],
              bytesAdded: [128n],
            },
            historyLast30days: [
              create(SummaryDashboardResponse_DayStatusBucketSchema, {
                timestampMs: BigInt(today.getTime()),
                statusCounts: [
                  { status: OperationStatus.STATUS_WARNING, count: 1n },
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
      await screen.findByText(m.dashboard_hero_no_snapshots()),
    ).toBeInTheDocument();
    expect(
      screen.getByText(m.dashboard_state_label_no_snapshots()),
    ).toBeInTheDocument();
    expect(screen.queryByText(m.dashboard_hero_warn())).not.toBeInTheDocument();
  });

  it("shows 'Pending initialization' on RepoCard and PlanCard (and pending hero title) for pending repos instead of Idle", async () => {
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const config = makeConfig({
      repos: [makeRepo({ id: "offline-repo", guid: "" })],
      plans: [
        makePlan({
          id: "offline-plan",
          repo: "offline-repo",
          schedule: { schedule: { case: "disabled", value: true } },
        }),
      ],
    });

    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(
      create(SummaryDashboardResponseSchema, {
        configPath: "/etc/backrest/config.json",
        dataPath: "/var/lib/backrest",
        planSummaries: [
          {
            id: "offline-plan",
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
            id: "offline-repo",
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
      await screen.findByText(m.dashboard_hero_pending()),
    ).toBeInTheDocument();
    expect(
      screen.getAllByText(m.repo_badge_pending_initialization()),
    ).toHaveLength(2);
    expect(
      screen.queryByText(m.dashboard_state_label_idle()),
    ).not.toBeInTheDocument();
    expect(screen.queryByText(m.dashboard_hero_idle())).not.toBeInTheDocument();
  });

  it("tracks active backup op.id across ascending seed window, clamps >100% progress, and ignores other ops", async () => {
    const config = makeConfig({ repos: [makeRepo({ id: "live-repo", guid: "live-repo-guid" })], plans: [makePlan({ id: "live-plan", repo: "live-repo" })] });
    const backupOp = (id: bigint, status: OperationStatus, pct?: number) =>
      create(OperationSchema, {
        id, flowId: id, planId: "live-plan", repoId: "live-repo", status,
        op: { case: "operationBackup", value: pct === undefined ? {} : { lastStatus: { entry: { case: "status", value: { percentDone: pct, bytesDone: 1500n, totalBytes: 1000n } } } } },
      });
    const stream = makeEventStream<OperationEvent>();
    vi.mocked(backrestService.getOperationEvents).mockReturnValue(stream.stream);
    vi.mocked(backrestService.getOperations).mockResolvedValue(create(OperationListSchema, {
      operations: [
        backupOp(10n, OperationStatus.STATUS_INPROGRESS, 1.5),
        backupOp(20n, OperationStatus.STATUS_PENDING),
        create(OperationSchema, { id: 30n, flowId: 10n, planId: "live-plan", repoId: "live-repo", status: OperationStatus.STATUS_SUCCESS, op: { case: "operationRunHook", value: { parentOp: 10n } } }),
      ],
    }));
    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(create(SummaryDashboardResponseSchema, {
      planSummaries: [{ id: "live-plan", recentBackups: { flowId: [10n], timestampMs: [BigInt(Date.now() - 1000)], durationMs: [0n], status: [OperationStatus.STATUS_INPROGRESS], bytesAdded: [0n] } }],
    }));

    renderWithProviders(<SummaryDashboard />, { config });
    expect(await screen.findByText(/100%/)).toBeInTheDocument();
    expect(backrestService.getOperations).toHaveBeenCalledWith(expect.objectContaining({ lastN: 20n }));

    stream.emit(create(OperationEventSchema, { event: { case: "updatedOperations", value: { operations: [backupOp(20n, OperationStatus.STATUS_USER_CANCELLED), backupOp(10n, OperationStatus.STATUS_INPROGRESS, 0.75)] } } }));
    expect(await screen.findByText(/75%/)).toBeInTheDocument();
    expect(backrestUIService.getSummaryDashboard).toHaveBeenCalledTimes(1);

    stream.emit(create(OperationEventSchema, { event: { case: "updatedOperations", value: { operations: [backupOp(10n, OperationStatus.STATUS_SUCCESS)] } } }));
    await waitFor(() => expect(backrestUIService.getSummaryDashboard).toHaveBeenCalledTimes(2));
    stream.end();
  });

  it("shows retry on initial fetch error and recovers when retried", async () => {
    const config = makeConfig({ repos: [makeRepo({ id: "r1", guid: "g1" })], plans: [makePlan({ id: "p1", repo: "r1" })] });
    vi.mocked(backrestUIService.getSummaryDashboard)
      .mockRejectedValueOnce(new Error("backend offline"))
      .mockResolvedValueOnce(create(SummaryDashboardResponseSchema, { planSummaries: [{ id: "p1", protectedBytes: 1024n }], repoSummaries: [{ id: "r1", protectedBytes: 1024n }] }));

    const { user } = renderWithProviders(<SummaryDashboard />, { config });
    expect(await screen.findByText("backend offline")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: m.app_retry() }));
    expect((await screen.findAllByText("r1")).length).toBeGreaterThanOrEqual(1);
  });

  it("refreshes instead of latching onto a future scheduled pending backup when expectedFlowId already finished", async () => {
    const config = makeConfig({ repos: [makeRepo({ id: "r1", guid: "g1" })], plans: [makePlan({ id: "p1", repo: "r1" })] });
    const op = (id: bigint, status: OperationStatus) => create(OperationSchema, { id, flowId: id, planId: "p1", repoId: "r1", status, op: { case: "operationBackup", value: {} } });
    vi.mocked(backrestService.getOperations).mockResolvedValue(create(OperationListSchema, { operations: [op(10n, OperationStatus.STATUS_SUCCESS), op(20n, OperationStatus.STATUS_PENDING)] }));
    vi.mocked(backrestUIService.getSummaryDashboard).mockResolvedValue(create(SummaryDashboardResponseSchema, { planSummaries: [{ id: "p1", recentBackups: { flowId: [10n], timestampMs: [BigInt(Date.now() - 1000)], durationMs: [0n], status: [OperationStatus.STATUS_INPROGRESS], bytesAdded: [0n] } }] }));
    renderWithProviders(<SummaryDashboard />, { config });
    await waitFor(() => expect(backrestUIService.getSummaryDashboard).toHaveBeenCalledTimes(2));
  });
});
