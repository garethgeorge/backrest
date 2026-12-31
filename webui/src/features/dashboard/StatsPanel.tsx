import React, { useEffect, useState } from "react";
import {
  LineChart,
  Line,
  XAxis,
  YAxis,
  CartesianGrid,
  Tooltip,
  ResponsiveContainer,
} from "recharts";
import { formatBytes, formatDate, formatTime } from "../../lib/formatting";
import { Box, Center, SimpleGrid, Spinner, Text } from "@chakra-ui/react";
import { EmptyState } from "../../components/ui/empty-state";
import { Operation, OperationStats } from "../../../gen/ts/v1/operations_pb";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { getOperations } from "../../api/oplog";
import { selectorKey } from "../../api/resourceStatus";
import {
  GetOperationsRequestSchema,
  OpSelector,
} from "../../../gen/ts/v1/service_pb";
import { create } from "@bufbuild/protobuf";
import * as m from "../../paraglide/messages";

interface StatsPoint {
  time: number;
  totalSizeBytes: number;
  compressionRatio: number;
  snapshotCount: number;
  totalBlobCount: number;
}

// Tooltip label for a hovered/tapped chart position. Recharts reports the x value
// of the active axis tick, which can fall outside the data (e.g. near the chart edge
// on touch devices, where it can resolve to 0 = 1970). Snap to the nearest real
// data point so the label always shows a timestamp that exists in the stats.
export const tooltipTimeLabel = (label: unknown, data: StatsPoint[]): string => {
  const x = Number(label);
  if (!Number.isFinite(x) || data.length === 0) return "";
  let nearest = data[0];
  for (const point of data) {
    if (Math.abs(point.time - x) < Math.abs(nearest.time - x)) {
      nearest = point;
    }
  }
  return formatTime(nearest.time);
};

const fmtShortDateTime = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
});

const tooltipContentStyle: React.CSSProperties = {
  backgroundColor: "var(--chakra-colors-bg-panel)",
  borderColor: "var(--chakra-colors-border)",
  borderRadius: "8px",
  color: "var(--chakra-colors-fg)",
  fontSize: "12px",
};

const tooltipLabelStyle: React.CSSProperties = {
  color: "var(--chakra-colors-fg)",
  fontWeight: 600,
};

const axisTickStyle = {
  fill: "var(--chakra-colors-fg-muted)",
  fontSize: 11,
};

const KpiTile = ({
  label,
  value,
  subtext,
}: {
  label: string;
  value: string;
  subtext: string;
}) => (
  <Box
    bg="bg.panel"
    borderWidth="1px"
    borderColor="border"
    borderRadius="lg"
    p={4}
  >
    <Text fontSize="xs" fontWeight="medium" color="fg.muted">
      {label}
    </Text>
    <Text
      fontSize="2xl"
      fontWeight="bold"
      fontVariantNumeric="tabular-nums"
      mt={1}
    >
      {value}
    </Text>
    <Text fontSize="xs" color="fg.muted" mt={1}>
      {subtext}
    </Text>
  </Box>
);

const StatChartCard = ({
  title,
  data,
  dataKey,
  stroke,
  yAxisWidth = 64,
  yDomain,
  allowDecimals,
  formatXAxis,
  formatValue,
}: {
  title: string;
  data: StatsPoint[];
  dataKey: keyof Omit<StatsPoint, "time">;
  stroke: string;
  yAxisWidth?: number;
  yDomain?: [(dataMin: number) => number, (dataMax: number) => number];
  allowDecimals?: boolean;
  formatXAxis: (v: number) => string;
  formatValue: (v: number) => string;
}) => (
  <Box
    bg="bg.panel"
    borderWidth="1px"
    borderColor="border"
    borderRadius="lg"
    p={4}
  >
    <Text fontSize="sm" fontWeight="semibold" mb={3}>
      {title}
    </Text>
    <ResponsiveContainer width="100%" height={260}>
      <LineChart
        data={data}
        margin={{ top: 14, right: 20, left: 8, bottom: 8 }}
      >
        <CartesianGrid
          strokeDasharray="3 3"
          stroke="var(--chakra-colors-border-subtle)"
        />
        <XAxis
          dataKey="time"
          type="number"
          domain={[(dataMin: number) => dataMin, (dataMax: number) => dataMax]}
          ticks={
            data.length >= 2 && data.length <= 5
              ? data.map((d) => d.time)
              : undefined
          }
          padding={{ left: 16, right: 16 }}
          tickMargin={8}
          tickFormatter={(v) => formatXAxis(Number(v))}
          tick={axisTickStyle}
        />
        <YAxis
          yAxisId="left"
          type="number"
          dataKey={dataKey}
          width={yAxisWidth}
          domain={yDomain}
          allowDecimals={allowDecimals}
          tickMargin={6}
          tickFormatter={(v) => formatValue(Number(v))}
          tick={axisTickStyle}
        />
        <Tooltip
          contentStyle={tooltipContentStyle}
          labelStyle={tooltipLabelStyle}
          labelFormatter={(x) => tooltipTimeLabel(x, data)}
          formatter={(y) => [formatValue(Number(y ?? 0)), title]}
        />
        <Line
          yAxisId="left"
          type="monotone"
          dataKey={dataKey}
          stroke={stroke}
          strokeWidth={2}
          dot={data.length <= 1}
          name={title}
        />
      </LineChart>
    </ResponsiveContainer>
  </Box>
);

export const StatsPanel = ({ selector }: { selector: OpSelector }) => {
  const [operations, setOperations] = useState<Operation[]>([]);
  const [loading, setLoading] = useState(true);
  const key = selectorKey(selector);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const req = create(GetOperationsRequestSchema, {
      selector,
    });

    getOperations(req)
      .then((res) => {
        if (cancelled) return;
        const ops = res.filter((op) => {
          return op.op.case === "operationStats";
        });
        setOperations(ops);
        setLoading(false);
      })
      .catch((e) => {
        if (cancelled) return;
        alerts.error(
          formatErrorAlert(e, m.stats_panel_failed_to_fetch_operations()),
        );
        setLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [key]);

  const statsOperations = operations.filter((v) => {
    return v.op.case === "operationStats" && v.op.value.stats;
  });

  const dataset: StatsPoint[] = statsOperations
    .map((op) => {
      const timestampMs =
        op.unixTimeEndMs > 0n ? op.unixTimeEndMs : op.unixTimeStartMs;
      const stats = (op.op.value! as OperationStats).stats!;
      const totalSizeBytes = Number(stats.totalSize);
      const uncompressedBytes = Number(stats.totalUncompressedSize);
      const rawRatio = Number(stats.compressionRatio);
      const compressionRatio =
        Number.isFinite(rawRatio) && rawRatio > 0
          ? rawRatio
          : totalSizeBytes > 0 && uncompressedBytes > 0
            ? uncompressedBytes / totalSizeBytes
            : 1;
      return {
        time: Number(timestampMs),
        totalSizeBytes,
        compressionRatio,
        snapshotCount: Number(stats.snapshotCount),
        totalBlobCount: Number(stats.totalBlobCount),
      };
    })
    .filter((p) => p.time > 0)
    .sort((a, b) => a.time - b.time);

  if (loading) return <Center py={8}><Spinner size="lg" /></Center>;

  if (dataset.length === 0) {
    return (
      <EmptyState
        title={m.repo_tab_stats_no()}
        description={m.repo_tab_stats_yet()}
      />
    );
  }

  const latest = dataset[dataset.length - 1];
  const latestSubtext = `${m.stats_kpi_latest()} · ${formatTime(latest.time)}`;
  const spanMs = dataset.length > 1 ? latest.time - dataset[0].time : 0;
  const formatXAxis = (v: number) => {
    if (spanMs < 15 * 60 * 1000) {
      return new Date(v).toLocaleTimeString([], {
        hour: "2-digit",
        minute: "2-digit",
        second: "2-digit",
      });
    }
    if (spanMs < 24 * 60 * 60 * 1000) {
      return new Date(v).toLocaleTimeString([], {
        hour: "2-digit",
        minute: "2-digit",
      });
    }
    if (spanMs < 48 * 60 * 60 * 1000) {
      return fmtShortDateTime.format(new Date(v));
    }
    return formatDate(v);
  };

  return (
    <Box>
      <SimpleGrid columns={{ base: 2, lg: 4 }} gap={3} mb={5}>
        <KpiTile
          label={m.repo_tab_stats_size()}
          value={formatBytes(latest.totalSizeBytes)}
          subtext={latestSubtext}
        />
        <KpiTile
          label={m.repo_tab_stats_ratio()}
          value={`${latest.compressionRatio.toFixed(2)}x`}
          subtext={latestSubtext}
        />
        <KpiTile
          label={m.repo_tab_stats_count()}
          value={latest.snapshotCount.toLocaleString()}
          subtext={latestSubtext}
        />
        <KpiTile
          label={m.repo_tab_stats_blob()}
          value={latest.totalBlobCount.toLocaleString()}
          subtext={latestSubtext}
        />
      </SimpleGrid>

      <SimpleGrid columns={{ base: 1, lg: 2 }} gap={4}>
        <StatChartCard
          title={m.repo_tab_stats_size()}
          data={dataset}
          dataKey="totalSizeBytes"
          stroke="#3b82f6"
          yAxisWidth={88}
          formatXAxis={formatXAxis}
          formatValue={(v) => formatBytes(v)}
        />
        <StatChartCard
          title={m.repo_tab_stats_ratio()}
          data={dataset}
          dataKey="compressionRatio"
          stroke="#10b981"
          yAxisWidth={60}
          yDomain={[
            (dataMin) =>
              Math.max(0, Math.min(0.95, Math.floor((dataMin - 0.05) * 100) / 100)),
            (dataMax) => Math.ceil((dataMax + 0.05) * 100) / 100,
          ]}
          formatXAxis={formatXAxis}
          formatValue={(v) => `${v.toFixed(2)}x`}
        />
        <StatChartCard
          title={m.repo_tab_stats_count()}
          data={dataset}
          dataKey="snapshotCount"
          stroke="#f59e0b"
          yAxisWidth={56}
          allowDecimals={false}
          formatXAxis={formatXAxis}
          formatValue={(v) => v.toLocaleString()}
        />
        <StatChartCard
          title={m.repo_tab_stats_blob()}
          data={dataset}
          dataKey="totalBlobCount"
          stroke="#06b6d4"
          yAxisWidth={68}
          allowDecimals={false}
          formatXAxis={formatXAxis}
          formatValue={(v) => v.toLocaleString()}
        />
      </SimpleGrid>
    </Box>
  );
};

export default StatsPanel;
