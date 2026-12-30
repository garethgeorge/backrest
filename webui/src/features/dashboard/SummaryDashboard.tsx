import {
  Box,
  Card,
  Center,
  Flex,
  Heading,
  SimpleGrid,
  Spinner,
  Stack,
  Text,
  chakra,
} from "@chakra-ui/react";
import cronstrue from "cronstrue";
import { motion } from "framer-motion";
import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  FiAlertTriangle,
  FiCheck,
  FiClock,
  FiDatabase,
  FiPauseCircle,
  FiRefreshCw,
  FiServer,
} from "react-icons/fi";
import { LuX } from "react-icons/lu";
import { useNavigate } from "react-router";
import { toJsonString } from "@bufbuild/protobuf";
import {
  ConfigSchema,
  Multihost,
  Repo,
  RetentionPolicy,
  Schedule,
} from "../../../gen/ts/v1/config_pb";
import { Operation, OperationStatus } from "../../../gen/ts/v1/operations_pb";
import {
  GetOperationsRequestSchema,
  OpSelectorSchema,
} from "../../../gen/ts/v1/service_pb";
import {
  SummaryDashboardResponse,
  SummaryDashboardResponse_BackupChart,
  SummaryDashboardResponse_Summary,
} from "../../../gen/ts/v1/uiservice_pb";
import { PeerState } from "../../../gen/ts/v1sync/syncservice_pb";
import { create } from "@bufbuild/protobuf";
import { backrestService, backrestUIService } from "../../api/client";
import { getOperations, operationsStream } from "../../api/oplog";
import { matchSelector } from "../../api/logState";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { StatusPill } from "../../components/common/StatusPill";
import { PeerStateConnectionStatusIcon } from "../../components/common/SyncStateIcon";
import {
  AccordionItem,
  AccordionItemContent,
  AccordionItemTrigger,
  AccordionRoot,
} from "../../components/ui/accordion";
import { Button } from "../../components/ui/button";
import { DataListItem, DataListRoot } from "../../components/ui/data-list";
import { EmptyState } from "../../components/ui/empty-state";
import { clampPercent, formatBytes, formatDuration, formatTime } from "../../lib/formatting";
import { useConfig } from "../../app/provider";
import { useSyncStates } from "../../state/peerStates";
import { estimatedServerNowMs, useRuntimeState } from "../../state/runtimeState";
import * as m from "../../paraglide/messages";
import { DayCell, HistoryStrip } from "./HistoryStrip";

// ─── helpers ────────────────────────────────────────────────────────────────

function prettyPlanId(id: string): string {
  return id.replace(/[-_]/g, " ").replace(/\b\w/g, (c) => c.toUpperCase());
}

/** Relative "X ago" string.  ms = unix epoch in ms. */
function agoText(ms: number): string {
  if (!ms) return m.dashboard_time_never();
  const s = Math.floor((Date.now() - ms) / 1000);
  if (s < 45) return m.dashboard_time_just_now();
  if (s < 90) return m.dashboard_time_a_minute_ago();
  if (s < 3600)
    return m.dashboard_time_minutes_ago({ count: Math.floor(s / 60) });
  if (s < 5400) return m.dashboard_time_an_hour_ago();
  if (s < 86400) {
    const h = Math.floor(s / 3600);
    return h === 1
      ? m.dashboard_time_hour_ago({ count: h })
      : m.dashboard_time_hours_ago({ count: h });
  }
  if (s < 172800) return m.dashboard_time_yesterday();
  return m.dashboard_time_days_ago({ count: Math.floor(s / 86400) });
}

/** "in X" relative string for future times.  ms = unix epoch in ms. */
function untilText(ms: number): string | null {
  if (!ms) return null;
  const s = Math.floor((ms - Date.now()) / 1000);
  if (s <= 0) return m.dashboard_time_due_now();
  if (s < 5400)
    return m.dashboard_time_in_minutes({
      count: Math.max(1, Math.round(s / 60)),
    });
  if (s < 172800)
    return m.dashboard_time_in_hours({ count: Math.round(s / 3600) });
  return m.dashboard_time_in_days({ count: Math.round(s / 86400) });
}

function formatHoursInterval(hours: number): string | null {
  if (!hours) return null;
  if (hours < 1)
    return m.dashboard_schedule_every_minutes({
      count: Math.round(hours * 60),
    });
  if (hours === 1) return m.dashboard_schedule_hourly();
  if (hours === 24) return m.dashboard_schedule_daily();
  return m.dashboard_schedule_every_hours({ count: hours });
}

function scheduleText(schedule?: Schedule): string | null {
  if (!schedule) return null;
  switch (schedule.schedule.case) {
    case "maxFrequencyHours":
      return formatHoursInterval(schedule.schedule.value);
    case "maxFrequencyDays":
      return schedule.schedule.value
        ? formatHoursInterval(schedule.schedule.value * 24)
        : null;
    case "cron": {
      if (!schedule.schedule.value) return null;
      try {
        return cronstrue.toString(schedule.schedule.value, { verbose: false });
      } catch {
        return schedule.schedule.value;
      }
    }
    default:
      return null;
  }
}

function hasScheduledForget(repoCfg?: Repo): boolean {
  return (
    !!repoCfg?.forgetPolicy?.schedule &&
    repoCfg.forgetPolicy.schedule.schedule.case !== undefined &&
    repoCfg.forgetPolicy.schedule.schedule.case !== "disabled"
  );
}

function retentionText(policy?: RetentionPolicy): string | null {
  if (!policy) return null;
  switch (policy.policy.case) {
    case "policyTimeBucketed": {
      const r = policy.policy.value;
      const buckets: [number, (p: { count: number }) => string][] = [
        [r.hourly, m.dashboard_retention_hourly],
        [r.daily, m.dashboard_retention_daily],
        [r.weekly, m.dashboard_retention_weekly],
        [r.monthly, m.dashboard_retention_monthly],
        [r.yearly, m.dashboard_retention_yearly],
        [r.keepLastN, m.dashboard_retention_latest],
      ];
      const parts = buckets
        .filter(([count]) => count > 0)
        .map(([count, fmt]) => fmt({ count }));
      return parts.length
        ? m.dashboard_card_retention({ parts: parts.join(", ") })
        : null;
    }
    case "policyKeepLastN":
      if (policy.policy.value <= 0) return null;
      return policy.policy.value === 1
        ? m.dashboard_retention_keep_last_one()
        : m.dashboard_retention_keep_last_n({ count: policy.policy.value });
    case "policyKeepAll":
      return policy.policy.value ? m.dashboard_retention_keep_all() : null;
    default:
      return null;
  }
}

// Derived state for one plan card
type PlanState =
  | "ok"
  | "warn"
  | "err"
  | "run"
  | "pending"
  | "idle"
  | "noSnapshots"
  | "external";

function planState(
  latestStatus: OperationStatus | undefined,
  running: boolean,
): PlanState {
  if (running) return "run";
  if (latestStatus === OperationStatus.STATUS_SUCCESS) return "ok";
  if (latestStatus === OperationStatus.STATUS_WARNING) return "warn";
  if (
    latestStatus === OperationStatus.STATUS_ERROR ||
    latestStatus === OperationStatus.STATUS_SYSTEM_CANCELLED
  )
    return "err";
  return "idle";
}

const STATE_COLORS: Record<PlanState, string> = {
  ok: "green.fg",
  warn: "orange.fg",
  err: "red.fg",
  run: "blue.fg",
  pending: "orange.fg",
  idle: "fg.muted",
  noSnapshots: "fg.muted",
  external: "blue.fg",
};

const STATE_PILL_TONE: Record<
  PlanState,
  "neutral" | "ok" | "warn" | "error" | "info"
> = {
  ok: "ok",
  warn: "warn",
  err: "error",
  run: "info",
  pending: "warn",
  idle: "neutral",
  noSnapshots: "neutral",
  external: "info",
};

const STATE_BG: Record<PlanState, string> = {
  ok: "green.subtle",
  warn: "orange.subtle",
  err: "red.subtle",
  run: "blue.subtle",
  pending: "orange.subtle",
  idle: "bg.muted",
  noSnapshots: "bg.muted",
  external: "blue.subtle",
};

// Worst-wins ordering used to derive the hero state across all plans.
const STATE_SEVERITY: Record<PlanState, number> = {
  err: 4,
  warn: 3,
  run: 2,
  pending: 1.5,
  ok: 1,
  noSnapshots: 0,
  idle: -1,
  external: -2,
};

const STATE_LABEL: Record<PlanState, () => string> = {
  ok: m.dashboard_state_label_ok,
  warn: m.dashboard_hero_warn,
  err: m.dashboard_state_label_err,
  run: m.dashboard_state_label_run,
  pending: m.repo_badge_pending_initialization,
  idle: m.dashboard_state_label_idle,
  noSnapshots: m.dashboard_state_label_no_snapshots,
  external: m.dashboard_state_label_external,
};

// Status fields shared by plan cards, repo cards, and the hero banner,
// derived from a summary's most recent backup and active snapshot counts.
interface SummaryStatus {
  latestTs: number;
  running: boolean;
  state: PlanState;
  color: string;
}

function summaryStatus(
  summary: SummaryDashboardResponse_Summary,
  isPendingRepo = false,
): SummaryStatus {
  if (isPendingRepo) {
    return {
      latestTs: 0,
      running: false,
      state: "pending",
      color: STATE_COLORS.pending,
    };
  }
  const rb = summary.recentBackups;
  const latestStatus = rb?.status[0];
  const latestTs = Number(rb?.timestampMs[0] ?? 0);
  const running =
    latestStatus === OperationStatus.STATUS_INPROGRESS ||
    latestStatus === OperationStatus.STATUS_PENDING;
  const hasNoBackups = !rb || rb.timestampMs.length === 0;
  const hasActiveData =
    Number(summary.protectedBytes) > 0 || Number(summary.totalSnapshots) > 0;

  let state: PlanState;
  if (running) {
    state = "run";
  } else if (hasNoBackups && hasActiveData) {
    state = "external";
  } else if (
    (latestStatus === OperationStatus.STATUS_SUCCESS ||
      latestStatus === OperationStatus.STATUS_WARNING) &&
    !hasActiveData
  ) {
    state = "noSnapshots";
  } else {
    state = planState(latestStatus, running);
  }

  return { latestTs, running, state, color: STATE_COLORS[state] };
}

const DAY_MS = 86_400_000;

// Returns the flow ID of the first backup in the chart that falls on the day
// starting at dayTimestampMs, if any.
function flowIdForDay(
  chart: SummaryDashboardResponse_BackupChart | undefined,
  dayTimestampMs: bigint,
): bigint | undefined {
  if (!chart || dayTimestampMs === 0n) return undefined;
  const start = dayTimestampMs;
  const end = start + BigInt(DAY_MS);
  for (let i = 0; i < chart.flowId.length; i++) {
    const ts = chart.timestampMs[i];
    if (ts >= start && ts < end) {
      return chart.flowId[i];
    }
  }
  return undefined;
}

// Details page link for a summary, selecting the given flow if there is one.
function detailsLink(base: string, flowId: bigint | string | undefined) {
  return flowId !== undefined ? `${base}?flowId=${flowId.toString()}` : base;
}

// ─── Progress bar (animated shimmer) ─────────────────────────────────────────

const ProgressBar = ({ pct }: { pct: number }) => (
  <Box h="7px" borderRadius="full" bg="bg.muted" overflow="hidden" my={3}>
    <motion.div
      initial={{ width: 0 }}
      animate={{ width: `${Math.max(2, clampPercent(pct))}%` }}
      transition={{ duration: 0.6, ease: "easeOut" }}
      style={{
        height: "100%",
        borderRadius: "999px",
        background:
          "linear-gradient(90deg, var(--chakra-colors-blue-500) 0%, var(--chakra-colors-blue-300) 100%)",
      }}
    />
  </Box>
);

// ─── Hero banner ──────────────────────────────────────────────────────────────

const HERO_ICON: Record<PlanState, React.ReactNode> = {
  ok: <FiCheck strokeWidth={2.4} />,
  run: <FiRefreshCw strokeWidth={2.4} />,
  warn: <FiAlertTriangle strokeWidth={2.4} />,
  err: <LuX strokeWidth={2.4} />,
  pending: <FiClock strokeWidth={2.4} />,
  idle: <FiDatabase strokeWidth={2.4} />,
  noSnapshots: <FiDatabase strokeWidth={2.4} />,
  external: <FiServer strokeWidth={2.4} />,
};

const HERO_TITLE: Record<PlanState, () => string> = {
  ok: m.dashboard_hero_ok,
  run: m.dashboard_hero_run,
  warn: m.dashboard_hero_warn,
  err: m.dashboard_hero_err,
  pending: m.dashboard_hero_pending,
  idle: m.dashboard_hero_idle,
  noSnapshots: m.dashboard_hero_no_snapshots,
  external: m.dashboard_hero_external,
};

interface HeroStats {
  state: PlanState;
  newestMs: number;
  nextMs: number | null;
}

// Worst state across all plans (a running backup takes over the hero), the
// newest backup time, and the soonest upcoming backup time.
function heroStats(
  plans: SummaryDashboardResponse_Summary[],
  pendingPlanIds?: Set<string>,
): HeroStats {
  let state: PlanState | undefined;
  let newestMs = 0;
  let nextMs: number | null = null;
  let anyRunning = false;

  for (const summary of plans) {
    const status = summaryStatus(
      summary,
      pendingPlanIds?.has(summary.id) ?? false,
    );
    anyRunning ||= status.running;
    newestMs = Math.max(newestMs, status.latestTs);
    if (
      state === undefined ||
      STATE_SEVERITY[status.state] > STATE_SEVERITY[state]
    ) {
      state = status.state;
    }
    const next = Number(summary.nextBackupTimeMs ?? 0);
    if (next > 0 && (nextMs === null || next < nextMs)) nextMs = next;
  }

  return {
    state: anyRunning ? "run" : (state ?? "idle"),
    newestMs,
    nextMs,
  };
}

const HeroBanner = ({ state, newestMs, nextMs }: HeroStats) => {
  const nextIn = nextMs ? untilText(nextMs) : null;

  return (
    <Card.Root borderRadius="2xl" shadow="sm">
      <Card.Body py={6} px={7}>
        <Flex align="center" gap={5}>
          <Flex
            flexShrink={0}
            w="60px"
            h="60px"
            borderRadius="full"
            bg={STATE_BG[state]}
            color={STATE_COLORS[state]}
            align="center"
            justify="center"
            fontSize="2xl"
          >
            {HERO_ICON[state]}
          </Flex>
          <Box>
            <Text
              fontSize="23px"
              fontWeight="650"
              letterSpacing="-0.02em"
              lineHeight={1.2}
            >
              {HERO_TITLE[state]()}
            </Text>
            <Text fontSize="14.5px" color="fg.muted" mt="3px">
              {newestMs ? (
                <Text as="span" fontWeight="semibold" color="fg.default">
                  {m.dashboard_hero_last_backup({ ago: agoText(newestMs) })}
                </Text>
              ) : (
                m.dashboard_hero_no_backups()
              )}
              {nextIn && ` · ${m.dashboard_hero_next({ when: nextIn })}`}
            </Text>
          </Box>
        </Flex>
      </Card.Body>
    </Card.Root>
  );
};

// ─── Live progress hook ───────────────────────────────────────────────────────

interface LiveProgress {
  pct: number;
  done: number;
  total: number;
}

// Pulls live backup progress out of a backup operation, if it carries any.
function progressFromOp(op: Operation): LiveProgress | null {
  if (op.op.case !== "operationBackup") return null;
  const entry = op.op.value.lastStatus?.entry;
  if (entry?.case !== "status") return null;
  return {
    pct: clampPercent(Math.round(entry.value.percentDone * 100)),
    done: Number(entry.value.bytesDone),
    total: Number(entry.value.totalBytes),
  };
}

const isActiveStatus = (s: OperationStatus) =>
  s === OperationStatus.STATUS_INPROGRESS || s === OperationStatus.STATUS_PENDING;

function pickActiveBackup(
  ops: Operation[],
  trackedId: bigint | null,
  trackedInProgress: boolean,
  expectedFlowId?: bigint,
): Operation | undefined {
  const backups = ops.filter((o) => o.op.case === "operationBackup").reverse();
  const tracked = trackedId !== null ? backups.find((o) => o.id === trackedId) : undefined;
  if (tracked && trackedInProgress) return tracked;
  return (
    backups.find((o) => o.status === OperationStatus.STATUS_INPROGRESS) ??
    tracked ??
    (expectedFlowId
      ? backups.find(
          (o) =>
            o.status === OperationStatus.STATUS_PENDING &&
            o.flowId === expectedFlowId,
        )
      : backups.find((o) => o.status === OperationStatus.STATUS_PENDING))
  );
}

const useLiveProgress = (
  planId: string,
  running: boolean,
  expectedFlowId?: bigint,
  onFinished?: () => void,
) => {
  const [progress, setProgress] = useState<LiveProgress | null>(null);

  useEffect(() => {
    if (!running) {
      setProgress(null);
      return;
    }
    let cancelled = false;
    let finished = false;
    let trackedId: bigint | null = null;
    let trackedInProgress = false;
    const selector = create(OpSelectorSchema, { planId });

    const finish = () => {
      if (finished) return;
      finished = true;
      setProgress(null);
      onFinished?.();
    };
    const track = (op: Operation) => {
      trackedId = op.id;
      trackedInProgress = op.status === OperationStatus.STATUS_INPROGRESS;
      const p = progressFromOp(op);
      if (p) setProgress(p);
    };
    const apply = (op: Operation) => {
      if (op.op.case !== "operationBackup") return;
      if (op.status === OperationStatus.STATUS_INPROGRESS) {
        if (trackedId === null || trackedId === op.id || !trackedInProgress) track(op);
      } else if (op.status === OperationStatus.STATUS_PENDING) {
        if (
          trackedId === op.id ||
          (trackedId === null && !!expectedFlowId && op.flowId === expectedFlowId)
        ) track(op);
      } else if (
        op.id === trackedId ||
        (trackedId === null && !!expectedFlowId && op.flowId === expectedFlowId)
      ) {
        finish();
      }
    };

    const seed = () => {
      getOperations(create(GetOperationsRequestSchema, { lastN: 20n, selector }))
        .then((ops) => {
          if (cancelled || finished) return;
          const active = pickActiveBackup(ops, trackedId, trackedInProgress, expectedFlowId);
          if (!active) {
            if (ops.some((o) => o.op.case === "operationBackup")) finish();
            return;
          }
          if (isActiveStatus(active.status)) track(active);
          else finish();
        })
        .catch(() => {}); // best-effort; live updates follow
    };

    // The subscription seeds on connect (and re-seeds after a gap) via
    // onConnectOrResync, then stays current from the event stream.
    const unsubscribe = operationsStream.subscribe({
      onMessage: (event) => {
        if (
          event.event.case !== "createdOperations" &&
          event.event.case !== "updatedOperations"
        ) {
          return;
        }
        for (const op of event.event.value.operations) {
          if (matchSelector(selector, op)) apply(op);
        }
      },
      onConnectOrResync: () => seed(), // seed on connect, re-seed after a gap
    });
    return () => {
      cancelled = true;
      unsubscribe();
    };
  }, [planId, running, expectedFlowId, onFinished]);

  return progress;
};

// ─── Shared card building blocks ─────────────────────────────────────────────

const CardTitle = ({ children }: { children: React.ReactNode }) => (
  <Text fontSize="16px" fontWeight="640" letterSpacing="-0.01em">
    {children}
  </Text>
);

const StatusDot = ({ color, pulsing }: { color: string; pulsing?: boolean }) =>
  pulsing ? (
    <motion.div
      animate={{ opacity: [1, 0.4, 1], scale: [1, 0.82, 1] }}
      transition={{ duration: 1.6, repeat: Infinity, ease: "easeInOut" }}
      style={{
        width: 8,
        height: 8,
        borderRadius: "50%",
        background: "currentColor",
      }}
    />
  ) : (
    <Box w="9px" h="9px" borderRadius="full" bg={color} />
  );

// One "Label value" pair in a card's meta row. When onClick is given the
// value becomes a link of its own (the click does not reach the card).
const MetaItem = ({
  label,
  children,
  onClick,
}: {
  label: string;
  children: React.ReactNode;
  onClick?: () => void;
}) => (
  <Box fontSize="12.5px" color="fg.muted">
    {label}{" "}
    <Text
      as="span"
      fontWeight="600"
      color="fg.default"
      cursor={onClick ? "pointer" : undefined}
      _hover={onClick ? { textDecoration: "underline" } : undefined}
      onClick={
        onClick
          ? (e: React.MouseEvent) => {
              e.stopPropagation();
              onClick();
            }
          : undefined
      }
    >
      {children}
    </Text>
  </Box>
);

const RetentionFooter = ({ text }: { text: string | null }) =>
  text ? (
    <Box
      mt={3}
      pt={3}
      borderTop="1px solid"
      borderColor="border.subtle"
      fontSize="12px"
      color="fg.muted"
    >
      {text}
    </Box>
  ) : null;

const SummaryCardShell = ({
  to,
  latestTo,
  historyTo,
  title,
  subtitle,
  status,
  hasOlderBackups,
  historyBuckets,
  retentionTextLine,
  children,
}: {
  to: string;
  // Target for the "X ago" line, e.g. the details page with the latest flow selected.
  latestTo?: string;
  // Target when a day in the 30-day history strip is clicked.
  historyTo?: (cell: DayCell) => string;
  title: string;
  subtitle?: string | null;
  status: SummaryStatus;
  hasOlderBackups: boolean;
  historyBuckets: SummaryDashboardResponse_Summary["historyLast30days"];
  retentionTextLine: string | null;
  children: React.ReactNode;
}) => {
  const navigate = useNavigate();
  const handleNavigate = () => navigate(to);
  const pillLabel =
    status.state === "idle" && hasOlderBackups
      ? m.dashboard_history_no_backups_30d()
      : STATE_LABEL[status.state]();

  return (
    <Card.Root
      borderRadius="2xl"
      shadow="sm"
      overflow="hidden"
      position="relative"
      cursor="pointer"
      transition="border-color 0.15s, box-shadow 0.15s"
      _hover={{ borderColor: "border.emphasized", shadow: "md" }}
      onClick={() => {
        if (!window.getSelection()?.toString()) handleNavigate();
      }}
    >
      <Card.Body px={5} py={5} display="flex" flexDirection="column" flex="1">
        <Flex justify="space-between" align="flex-start" gap={3}>
          <Box minW={0}>
            <chakra.button
              type="button"
              bg="transparent"
              border={0}
              p={0}
              textAlign="left"
              cursor="pointer"
              onClick={(e) => {
                e.stopPropagation();
                handleNavigate();
              }}
              _focusVisible={{
                outline: "2px solid",
                outlineColor: "colorPalette.focusRing",
                outlineOffset: "2px",
                borderRadius: "sm",
              }}
            >
              <CardTitle>{title}</CardTitle>
            </chakra.button>
            {subtitle && (
              <Text fontSize="12.5px" color="fg.muted" mt="2px">
                {subtitle}
              </Text>
            )}
          </Box>
          <Box flexShrink={0}>
            <StatusPill
              size="xs"
              tone={STATE_PILL_TONE[status.state]}
              icon={
                status.running ? (
                  <StatusDot color={status.color} pulsing />
                ) : status.state === "pending" ? (
                  <FiClock />
                ) : undefined
              }
            >
              {pillLabel}
            </StatusPill>
          </Box>
        </Flex>

        {status.latestTs > 0 && !status.running && status.state !== "idle" && (
          <Text
            fontSize="13px"
            color="fg.muted"
            mt={3}
            alignSelf="flex-start"
            cursor={latestTo ? "pointer" : undefined}
            _hover={latestTo ? { textDecoration: "underline" } : undefined}
            onClick={
              latestTo
                ? (e: React.MouseEvent) => {
                    e.stopPropagation();
                    navigate(latestTo);
                  }
                : undefined
            }
          >
            {agoText(status.latestTs)}
          </Text>
        )}

        {children}

        <Box mt="auto" pt={2}>
          <HistoryStrip
            buckets={historyBuckets}
            onCellClick={
              historyTo ? (cell) => navigate(historyTo(cell)) : undefined
            }
          />
          <RetentionFooter text={retentionTextLine} />
        </Box>
      </Card.Body>
    </Card.Root>
  );
};

// ─── Plan card ────────────────────────────────────────────────────────────────

const PlanCard = ({
  summary,
  onFinished,
}: {
  summary: SummaryDashboardResponse_Summary;
  onFinished?: () => void;
}) => {
  const navigate = useNavigate();
  const [config] = useConfig();

  // Plan config fields
  const planCfg = useMemo(
    () => config?.plans.find((p) => p.id === summary.id),
    [config, summary.id],
  );
  const repoCfg = useMemo(
    () => config?.repos.find((r) => r.id === planCfg?.repo),
    [config, planCfg?.repo],
  );
  const isPendingRepo = Boolean(repoCfg && !repoCfg.guid);
  const status = summaryStatus(summary, isPendingRepo);
  const { running } = status;

  const progress = useLiveProgress(summary.id, running, summary.recentBackups?.flowId[0], onFinished);
  const schedLine = scheduleText(planCfg?.schedule);
  const destLabel = planCfg?.repo ?? "";
  const nextMs = Number(summary.nextBackupTimeMs ?? 0);
  const runtimeState = useRuntimeState();
  const pausedUntilMs = runtimeState.pausedPlansUntilMs[summary.id] ?? 0;
  const isPaused = pausedUntilMs > estimatedServerNowMs(runtimeState);
  const protectedBytes = Number(summary.protectedBytes);
  const lastUploadBytes = Number(summary.recentBackups?.bytesAdded[0] ?? 0);
  const lastFlowId = summary.recentBackups?.flowId[0]?.toString();

  const repoHasScheduledForget = hasScheduledForget(repoCfg);
  const rawRetLine = retentionText(
    repoHasScheduledForget
      ? repoCfg?.forgetPolicy?.retention
      : planCfg?.retention,
  );
  const retLine =
    rawRetLine && repoHasScheduledForget
      ? m.dashboard_card_retention_repo({ policy: rawRetLine })
      : rawRetLine;

  return (
    <SummaryCardShell
      to={`/plan/${summary.id}`}
      latestTo={
        lastFlowId
          ? `/plan/${summary.id}?flowId=${lastFlowId}`
          : `/plan/${summary.id}`
      }
      historyTo={(cell) =>
        detailsLink(
          `/plan/${summary.id}`,
          cell.bucket &&
            flowIdForDay(summary.recentBackups, cell.bucket.timestampMs),
        )
      }
      title={prettyPlanId(summary.id)}
      subtitle={schedLine}
      status={status}
      hasOlderBackups={summary.historyLast30days.length >= 30}
      historyBuckets={summary.historyLast30days}
      retentionTextLine={retLine}
    >
      {isPaused && (
        <Box mt={2}>
          <StatusPill size="xs" tone="warn" icon={<FiPauseCircle />}>
            {m.plan_paused_until({ time: formatTime(pausedUntilMs) })}
          </StatusPill>
        </Box>
      )}

      {/* Progress bar when running */}
      {running && (
        <>
          <ProgressBar pct={progress?.pct ?? 0} />
          <Text fontSize="12.5px" color="fg.muted">
            {progress
              ? progress.total > 0
                ? m.dashboard_card_progress_detail({
                    pct: progress.pct,
                    done: formatBytes(progress.done),
                    total: formatBytes(progress.total),
                  })
                : m.dashboard_card_progress_pct({ pct: progress.pct })
              : m.dashboard_card_progress_scanning()}
          </Text>
        </>
      )}

      {/* Meta row (not shown while running) */}
      {!running && (
        <Flex flexWrap="wrap" gap="4px 18px" mt={3}>
          {nextMs > 0 && (
            <MetaItem
              label={m.dashboard_card_next_run()}
              onClick={() => navigate(`/plan/${summary.id}?select=pending`)}
            >
              {untilText(nextMs) ?? m.dashboard_time_soon()}
            </MetaItem>
          )}
          {destLabel && (
            <MetaItem
              label={m.dashboard_card_destination()}
              onClick={() => navigate(`/repo/${destLabel}`)}
            >
              {destLabel}
            </MetaItem>
          )}
          {protectedBytes > 0 && (
            <MetaItem label={m.dashboard_card_protected()}>
              {formatBytes(protectedBytes)}
            </MetaItem>
          )}
          {lastUploadBytes > 0 && (
            <MetaItem label={m.dashboard_card_last_upload()}>
              {formatBytes(lastUploadBytes)}
            </MetaItem>
          )}
        </Flex>
      )}
    </SummaryCardShell>
  );
};

// ─── Repo card (slimmed — no schedule/next-run) ───────────────────────────────

const RepoCard = ({
  summary,
}: {
  summary: SummaryDashboardResponse_Summary;
}) => {
  const [config] = useConfig();
  const lastFlowId = summary.recentBackups?.flowId[0]?.toString();

  const repoCfg = useMemo(
    () => config?.repos.find((r) => r.id === summary.id),
    [config, summary.id],
  );
  const isPendingRepo = Boolean(repoCfg && !repoCfg.guid);
  const status = summaryStatus(summary, isPendingRepo);
  const protectedBytes = Number(summary.protectedBytes);
  const totalSnapshots = Number(summary.totalSnapshots);
  const bytesAdded30d = Number(summary.bytesAddedLast30days);

  const retLine = hasScheduledForget(repoCfg)
    ? retentionText(repoCfg?.forgetPolicy?.retention)
    : null;

  return (
    <SummaryCardShell
      to={`/repo/${summary.id}`}
      latestTo={
        lastFlowId
          ? `/repo/${summary.id}?flowId=${lastFlowId}`
          : `/repo/${summary.id}`
      }
      historyTo={(cell) =>
        detailsLink(
          `/repo/${summary.id}`,
          cell.bucket &&
            flowIdForDay(summary.recentBackups, cell.bucket.timestampMs),
        )
      }
      title={summary.id}
      status={status}
      hasOlderBackups={summary.historyLast30days.length >= 30}
      historyBuckets={summary.historyLast30days}
      retentionTextLine={retLine}
    >
      <Flex flexWrap="wrap" gap="4px 18px" mt={3}>
        {(summary.backupsSuccessLast30days > 0n ||
          summary.backupsFailed30days > 0n) && (
          <Box fontSize="12.5px" color="fg.muted">
            {m.dashboard_repo_window_30d()}{" "}
            {summary.backupsSuccessLast30days > 0n && (
              <Text as="span" fontWeight="600" color="green.fg">
                {m.dashboard_repo_ok({
                  count: Number(summary.backupsSuccessLast30days),
                })}
              </Text>
            )}
            {summary.backupsFailed30days > 0n && (
              <Text
                as="span"
                fontWeight="600"
                color="red.fg"
                ml={summary.backupsSuccessLast30days > 0n ? 2 : 0}
              >
                {m.dashboard_repo_failed({
                  count: Number(summary.backupsFailed30days),
                })}
              </Text>
            )}
          </Box>
        )}
        {protectedBytes > 0 && (
          <MetaItem label={m.dashboard_card_protected()}>
            {formatBytes(protectedBytes)}
          </MetaItem>
        )}
        {totalSnapshots > 0 && (
          <MetaItem label={m.dashboard_card_snapshots()}>
            {totalSnapshots}
          </MetaItem>
        )}
        {bytesAdded30d > 0 && (
          <MetaItem label={m.dashboard_repo_added()}>
            {formatBytes(bytesAdded30d)}
          </MetaItem>
        )}
      </Flex>
    </SummaryCardShell>
  );
};

// ─── Recent activity timeline ─────────────────────────────────────────────────

interface ActivityRow {
  planId: string;
  flowId: bigint;
  status: OperationStatus;
  timestampMs: number;
  durationMs: number;
  bytesAdded: number;
}

function rowLabel(status: OperationStatus): string {
  if (status === OperationStatus.STATUS_SUCCESS)
    return m.dashboard_activity_row_completed();
  if (status === OperationStatus.STATUS_WARNING)
    return m.dashboard_activity_row_completed_warnings();
  if (status === OperationStatus.STATUS_ERROR)
    return m.dashboard_activity_row_failed();
  return m.dashboard_activity_row_ran();
}

const RecentActivity = ({
  summaries,
}: {
  summaries: SummaryDashboardResponse_Summary[];
}) => {
  const [config] = useConfig();
  const navigate = useNavigate();

  // planId -> destination repo ID, derived from config.
  const destByPlan = useMemo(() => {
    const map = new Map<string, string>();
    for (const plan of config?.plans ?? []) {
      map.set(plan.id, plan.repo ?? "");
    }
    return map;
  }, [config]);

  const rows = useMemo<ActivityRow[]>(() => {
    const all: ActivityRow[] = [];
    for (const s of summaries) {
      const rb = s.recentBackups;
      if (!rb) continue;
      for (let i = 0; i < rb.timestampMs.length; i++) {
        const status = rb.status[i];
        if (
          status === OperationStatus.STATUS_INPROGRESS ||
          status === OperationStatus.STATUS_PENDING
        )
          continue;
        all.push({
          planId: s.id,
          flowId: rb.flowId[i],
          status,
          timestampMs: Number(rb.timestampMs[i]),
          durationMs: Number(rb.durationMs[i]),
          bytesAdded: Number(rb.bytesAdded[i]),
        });
      }
    }
    all.sort((a, b) => b.timestampMs - a.timestampMs);
    return all.slice(0, 8);
  }, [summaries]);

  if (rows.length === 0) {
    return (
      <Card.Root borderRadius="2xl" shadow="sm">
        <Card.Body>
          <Text color="fg.muted" textAlign="center" py={8} fontSize="sm">
            {m.dashboard_activity_no_backups()}
          </Text>
        </Card.Body>
      </Card.Root>
    );
  }

  return (
    <Card.Root borderRadius="2xl" shadow="sm" overflow="hidden">
      {rows.map((row, i) => {
        const dotColor = STATE_COLORS[planState(row.status, false)];
        const dest = destByPlan.get(row.planId);

        // Muted secondary line: relative + absolute time, duration, destination.
        const detailParts: string[] = [agoText(row.timestampMs)];
        detailParts.push(formatTime(row.timestampMs));
        if (row.durationMs > 0) {
          detailParts.push(
            m.op_subtitle_took({
              duration: formatDuration(row.durationMs),
            }),
          );
        }
        if (dest) detailParts.push(dest);

        return (
          <chakra.button
            key={`${row.planId}-${row.flowId}`}
            type="button"
            w="full"
            textAlign="left"
            display="block"
            cursor="pointer"
            bg="transparent"
            border={0}
            px={5}
            py="13px"
            borderTop={i === 0 ? "none" : "1px solid"}
            borderColor="border.subtle"
            _hover={{ bg: "bg.muted" }}
            _focusVisible={{
              outline: "2px solid",
              outlineColor: "colorPalette.focusRing",
              outlineOffset: "-2px",
            }}
            onClick={() =>
              navigate(`/plan/${row.planId}?flowId=${row.flowId.toString()}`)
            }
          >
            <Flex align="center" gap="13px">
              <Box
                w="8px"
                h="8px"
                borderRadius="full"
                bg={dotColor}
                flexShrink={0}
              />
              <Box flex={1} minW={0}>
                <Flex align="baseline" gap="7px" minW={0}>
                  <Text fontSize="14px" fontWeight="550" truncate>
                    {prettyPlanId(row.planId)}
                  </Text>
                  <Text
                    fontSize="12.5px"
                    fontWeight="600"
                    color={dotColor}
                    flexShrink={0}
                  >
                    {rowLabel(row.status)}
                  </Text>
                </Flex>
                <Text fontSize="12.5px" color="fg.muted" truncate>
                  {detailParts.join(" · ")}
                </Text>
              </Box>
              {row.bytesAdded > 0 && (
                <Text
                  fontSize="12.5px"
                  color="fg.muted"
                  fontVariantNumeric="tabular-nums"
                  flexShrink={0}
                >
                  +{formatBytes(row.bytesAdded)}
                </Text>
              )}
            </Flex>
          </chakra.button>
        );
      })}
    </Card.Root>
  );
};

// ─── Root component ───────────────────────────────────────────────────────────

export const SummaryDashboard = () => {
  const [config] = useConfig();
  const navigate = useNavigate();
  const [summaryData, setSummaryData] =
    useState<SummaryDashboardResponse | null>(null);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  const refreshSummary = useCallback(async () => {
    try {
      const data = await backrestUIService.getSummaryDashboard({});
      if (!mountedRef.current) return;
      setSummaryData(data);
      setFetchError(null);
    } catch (e: unknown) {
      if (!mountedRef.current) return;
      const detail = e instanceof Error ? e.message : String(e ?? "");
      setFetchError(detail);
      alerts.error(formatErrorAlert(e, m.dashboard_error_fetch()));
    }
  }, []);

  useEffect(() => {
    const fetchIfVisible = () => {
      if (!document.hidden) {
        void refreshSummary();
      }
    };

    fetchIfVisible();
    document.addEventListener("visibilitychange", fetchIfVisible);
    const interval = setInterval(fetchIfVisible, 60000);
    return () => {
      document.removeEventListener("visibilitychange", fetchIfVisible);
      clearInterval(interval);
    };
  }, [refreshSummary]);

  useEffect(() => {
    if (!config) return;
    if (
      config.repos.length === 0 &&
      config.plans.length === 0 &&
      (config.multihost?.knownHosts.length ?? 0) === 0 &&
      (config.multihost?.authorizedClients.length ?? 0) === 0
    ) {
      navigate("/getting-started");
    }
  }, [config, navigate]);

  const pendingPlanIds = useMemo(() => {
    const pendingRepoIds = new Set(
      (config?.repos ?? []).filter((r) => !r.guid).map((r) => r.id),
    );
    const ids = new Set<string>();
    for (const plan of config?.plans ?? []) {
      if (pendingRepoIds.has(plan.repo)) {
        ids.add(plan.id);
      }
    }
    return ids;
  }, [config]);

  if (!summaryData) {
    if (fetchError !== null) {
      return (
        <EmptyState title={m.dashboard_error_fetch().replace(/[:：]\s*$/, "")} description={fetchError || undefined} icon={<FiAlertTriangle />}>
          <Button size="sm" variant="outline" onClick={() => { setFetchError(null); void refreshSummary(); }}>
            {m.app_retry()}
          </Button>
        </EmptyState>
      );
    }
    return (
      <Center h="200px">
        <Spinner size="lg" />
      </Center>
    );
  }

  const plans = summaryData.planSummaries;
  const hero = heroStats(plans, pendingPlanIds);

  return (
    <Stack gap={8} width="full">
      {/* Multihost summary */}
      <MultihostSummary multihostConfig={config?.multihost ?? null} />

      {/* Hero */}
      {plans.length > 0 && <HeroBanner {...hero} />}

      {/* Plan cards */}
      {plans.length > 0 && (
        <Stack gap={4}>
          <Heading size="md">{m.app_menu_plans()}</Heading>
          <SimpleGrid columns={{ base: 1, xl: 2 }} gap={4}>
            {plans.map((s) => (
              <PlanCard
                key={s.id}
                summary={s}
                onFinished={refreshSummary}
              />
            ))}
          </SimpleGrid>
        </Stack>
      )}

      {plans.length === 0 && (
        <Stack gap={4}>
          <Heading size="md">{m.app_menu_plans()}</Heading>
          <EmptyState title={m.dashboard_plans_empty()} icon={<FiServer />} />
        </Stack>
      )}

      {/* Recent activity */}
      {plans.length > 0 && (
        <Stack gap={4}>
          <Heading size="md">{m.dashboard_activity_title()}</Heading>
          <RecentActivity summaries={plans} />
        </Stack>
      )}

      {/* Repos */}
      <Stack gap={4}>
        <Heading size="md">{m.dashboard_repos_title()}</Heading>
        {summaryData.repoSummaries.length > 0 ? (
          <SimpleGrid columns={{ base: 1, xl: 2 }} gap={4}>
            {summaryData.repoSummaries.map((s) => (
              <RepoCard key={s.id} summary={s} />
            ))}
          </SimpleGrid>
        ) : (
          <EmptyState title={m.dashboard_repos_empty()} icon={<FiDatabase />} />
        )}
      </Stack>

      {/* System Info */}
      <Stack gap={4}>
        <Heading size="md">{m.dashboard_system_info_title()}</Heading>
        <Card.Root borderRadius="2xl" shadow="sm" overflow="hidden">
          <Card.Body px={5} py={5}>
            <DataListRoot orientation="horizontal">
              <DataListItem
                label={m.dashboard_config_path()}
                value={
                  <Text fontFamily="mono" fontSize="sm" overflowWrap="anywhere">
                    {summaryData.configPath}
                  </Text>
                }
              />
              <DataListItem
                label={m.dashboard_data_dir()}
                value={
                  <Text fontFamily="mono" fontSize="sm" overflowWrap="anywhere">
                    {summaryData.dataPath}
                  </Text>
                }
              />
            </DataListRoot>

            <AccordionRoot collapsible variant="plain" mt={3}>
              <AccordionItem value="config">
                <AccordionItemTrigger px={0}>
                  {m.dashboard_config_json()}
                </AccordionItemTrigger>
                <AccordionItemContent px={0}>
                  <Box
                    as="pre"
                    p={3}
                    bg="bg.muted"
                    color="fg.default"
                    borderWidth="1px"
                    borderColor="border.subtle"
                    borderRadius="md"
                    fontSize="xs"
                    fontFamily="mono"
                    overflowX="auto"
                  >
                    {config &&
                      toJsonString(ConfigSchema, config, { prettySpaces: 2 })}
                  </Box>
                </AccordionItemContent>
              </AccordionItem>
            </AccordionRoot>
          </Card.Body>
        </Card.Root>
      </Stack>
    </Stack>
  );
};

// ─── Multihost ────────────────────────────────────────────────────────────────

const MultihostSummary = ({
  multihostConfig,
}: {
  multihostConfig: Multihost | null;
}) => {
  const [config] = useConfig();
  const allPeerStates = useSyncStates();
  const peerStates = useMemo(() => {
    const map = new Map<string, PeerState>();
    for (const state of allPeerStates) {
      map.set(state.peerKeyid, state);
    }
    return map;
  }, [allPeerStates]);

  const sharedReposByHost = useMemo(() => {
    const map = new Map<string, string[]>();
    for (const repo of config?.repos ?? []) {
      if (repo.originInstanceId) {
        const repos = map.get(repo.originInstanceId) ?? [];
        repos.push(repo.id);
        map.set(repo.originInstanceId, repos);
      }
    }
    return map;
  }, [config?.repos]);

  const knownHostTiles: React.JSX.Element[] = [];
  for (const cfgPeer of multihostConfig?.knownHosts ?? []) {
    const peerState = peerStates.get(cfgPeer.keyid);
    if (!peerState) continue;
    knownHostTiles.push(
      <PeerStateTile
        peerState={peerState}
        sharedRepoIds={sharedReposByHost.get(peerState.peerInstanceId)}
        key={peerState.peerKeyid}
      />,
    );
  }

  const authorizedClientTiles: React.JSX.Element[] = [];
  for (const cfgPeer of multihostConfig?.authorizedClients ?? []) {
    const peerState = peerStates.get(cfgPeer.keyid);
    if (!peerState) continue;
    authorizedClientTiles.push(
      <PeerStateTile peerState={peerState} key={peerState.peerKeyid} />,
    );
  }

  if (knownHostTiles.length === 0 && authorizedClientTiles.length === 0) {
    return null;
  }

  return (
    <Stack gap={8}>
      {knownHostTiles.length > 0 && (
        <Stack gap={4}>
          <Heading size="md">{m.dashboard_remote_hosts_title()}</Heading>
          <Stack gap={4}>{knownHostTiles}</Stack>
        </Stack>
      )}
      {authorizedClientTiles.length > 0 && (
        <Stack gap={4}>
          <Heading size="md">{m.dashboard_remote_clients_title()}</Heading>
          <Stack gap={4}>{authorizedClientTiles}</Stack>
        </Stack>
      )}
    </Stack>
  );
};

const PeerStateTile = ({
  peerState,
  sharedRepoIds,
}: {
  peerState: PeerState;
  sharedRepoIds?: string[];
}) => {
  const tickState = useState(1);
  useEffect(() => {
    const interval = setInterval(() => {
      tickState[1]((prev) => prev + 1);
    }, 1000);
    return () => clearInterval(interval);
  }, [peerState.peerKeyid, peerState.lastHeartbeatMillis, tickState[1]]); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <Card.Root
      key={peerState.peerKeyid}
      width="full"
      borderRadius="2xl"
      shadow="sm"
    >
      <Card.Header>
        <Flex justify="space-between" align="center">
          <Card.Title>{peerState.peerInstanceId}</Card.Title>
          <Flex align="center" gap={2}>
            <PeerStateConnectionStatusIcon peerState={peerState} />
          </Flex>
        </Flex>
      </Card.Header>
      <Card.Body>
        <DataListRoot orientation="horizontal">
          <DataListItem
            label={m.settings_peer_instance_id()}
            value={peerState.peerInstanceId}
          />
          <DataListItem
            label={m.dashboard_peer_public_key_id()}
            value={peerState.peerKeyid}
          />
          <DataListItem
            label={m.dashboard_peer_last_state_update()}
            value={
              <TimeSinceLastHeartbeat
                lastHeartbeatMillis={Number(peerState.lastHeartbeatMillis ?? 0)}
              />
            }
          />
          {peerState.knownRepos.length > 0 && (
            <DataListItem
              label={m.dashboard_peer_shared_repos()}
              value={
                <Flex gap={1} flexWrap="wrap">
                  {peerState.knownRepos.map((repo) => (
                    <Box
                      key={repo.id}
                      px={2}
                      py={0.5}
                      bg="bg.muted"
                      borderRadius="sm"
                      fontSize="xs"
                    >
                      {repo.id}
                    </Box>
                  ))}
                </Flex>
              }
            />
          )}
          {sharedRepoIds && sharedRepoIds.length > 0 && (
            <DataListItem
              label={m.dashboard_peer_shared_repos()}
              value={
                <Flex gap={1} flexWrap="wrap">
                  {sharedRepoIds.map((repoId) => (
                    <Box
                      key={repoId}
                      px={2}
                      py={0.5}
                      bg="bg.muted"
                      borderRadius="sm"
                      fontSize="xs"
                    >
                      {repoId}
                    </Box>
                  ))}
                </Flex>
              }
            />
          )}
        </DataListRoot>
      </Card.Body>
    </Card.Root>
  );
};

const TimeSinceLastHeartbeat = ({
  lastHeartbeatMillis,
}: {
  lastHeartbeatMillis: number;
}) => {
  const [timeSince, setTimeSince] = useState(
    lastHeartbeatMillis ? Date.now() - lastHeartbeatMillis : 0,
  );

  useEffect(() => {
    const interval = setInterval(() => {
      setTimeSince(Date.now() - lastHeartbeatMillis);
    }, 1000);
    return () => clearInterval(interval);
  }, [lastHeartbeatMillis]);

  return (
    <Text>
      {formatTime(lastHeartbeatMillis)} ({formatDuration(timeSince)}{" "}
      {m.dashboard_peer_ago()})
    </Text>
  );
};
