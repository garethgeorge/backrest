import { Box, Stack, Grid, Text } from "@chakra-ui/react";
import { useMemo } from "react";
import * as m from "../../paraglide/messages";
import { NumberInputField } from "./NumberInput";
import { SegmentedControl } from "./SegmentedControl";
import { StatusBanner } from "./StatusBanner";

export const RetentionPolicyView = ({
  schedule,
  retention,
  onChange,
}: {
  schedule?: any;
  retention: any;
  onChange: (v: any) => void;
}) => {
  const determineMode = () => {
    if (!retention) return "policyTimeBucketed";
    if (retention.policyKeepLastN !== undefined) return "policyKeepLastN";
    if (retention.policyKeepAll) return "policyKeepAll";
    if (retention.policyTimeBucketed) return "policyTimeBucketed";
    return "policyTimeBucketed";
  };
  const mode = determineMode();

  const handleModeChange = (newMode: string) => {
    if (newMode === "policyKeepLastN") {
      onChange({ policyKeepLastN: 30 });
    } else if (newMode === "policyTimeBucketed") {
      onChange({
        policyTimeBucketed: {
          yearly: 0,
          monthly: 3,
          weekly: 4,
          daily: 7,
          hourly: 24,
          keepLastN: 0,
        },
      });
    } else {
      onChange({ policyKeepAll: true });
    }
  };

  const cronIsSubHourly = useMemo(() => {
    const cronExpr =
      typeof schedule?.cron === "string"
        ? schedule.cron
        : schedule?.schedule?.case === "cron"
          ? schedule.schedule.value
          : undefined;
    return (
      typeof cronExpr === "string" &&
      cronExpr.length > 0 &&
      !/^\d+ /.test(cronExpr)
    );
  }, [schedule]);

  const updateRetentionField = (path: string[], val: any) => {
    const next = { ...retention };
    let curr = next;
    for (let i = 0; i < path.length - 1; i++) {
      curr[path[i]] = curr[path[i]] ? { ...curr[path[i]] } : {};
      curr = curr[path[i]];
    }
    curr[path[path.length - 1]] = val;
    onChange(next);
  };

  return (
    <Box
      width="full"
      bg="bg.subtle"
      borderWidth="1px"
      borderColor="border.subtle"
      borderRadius="md"
      p={4}
    >
      <Stack gap={4}>
        <SegmentedControl
          value={mode}
          onChange={handleModeChange}
          options={[
            {
              value: "policyKeepLastN",
              label: m.add_plan_modal_retention_policy_mode_count_label(),
              tooltip:
                m.add_plan_modal_retention_policy_keep_last_n_tooltip(),
            },
            {
              value: "policyTimeBucketed",
              label: m.add_plan_modal_retention_policy_mode_time_label(),
              tooltip:
                m.add_plan_modal_retention_policy_time_bucketed_tooltip(),
            },
            {
              value: "policyKeepAll",
              label: m.add_plan_modal_retention_policy_mode_none_label(),
              tooltip: m.add_plan_modal_retention_policy_keep_all_tooltip(),
            },
          ]}
        />

        {mode === "policyKeepAll" && (
          <StatusBanner status="warning">
            <Text>{m.add_plan_modal_retention_policy_keep_all_warning()}</Text>
          </StatusBanner>
        )}

        {mode === "policyKeepLastN" && (
          <NumberInputField
            label={m.add_plan_modal_retention_policy_keep_last_n_snapshots_label()}
            value={retention?.policyKeepLastN ?? 0}
            min={1}
            onValueChange={(e: any) =>
              onChange({ ...retention, policyKeepLastN: e.valueAsNumber })
            }
            maxW="sm"
          />
        )}

        {mode === "policyTimeBucketed" && (
          <Grid
            templateColumns={{ base: "repeat(2, 1fr)", sm: "repeat(3, 1fr)" }}
            gap={3}
          >
            <NumberInputField
              label={m.add_plan_modal_retention_policy_hourly_label()}
              value={retention?.policyTimeBucketed?.hourly ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "hourly"],
                  e.valueAsNumber,
                )
              }
            />
            <NumberInputField
              label={m.add_plan_modal_retention_policy_daily_label()}
              value={retention?.policyTimeBucketed?.daily ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "daily"],
                  e.valueAsNumber,
                )
              }
            />
            <NumberInputField
              label={m.add_plan_modal_retention_policy_weekly_label()}
              value={retention?.policyTimeBucketed?.weekly ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "weekly"],
                  e.valueAsNumber,
                )
              }
            />
            <NumberInputField
              label={m.add_plan_modal_retention_policy_monthly_label()}
              value={retention?.policyTimeBucketed?.monthly ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "monthly"],
                  e.valueAsNumber,
                )
              }
            />
            <NumberInputField
              label={m.add_plan_modal_retention_policy_yearly_label()}
              value={retention?.policyTimeBucketed?.yearly ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "yearly"],
                  e.valueAsNumber,
                )
              }
            />
            <NumberInputField
              label={m.add_plan_modal_retention_policy_latest_label()}
              helperText={
                cronIsSubHourly
                  ? m.retention_policy_view_keep_recent_snapshots_highfrequency_schedule_detected()
                  : m.add_plan_modal_retention_policy_keep_regardless_label()
              }
              value={retention?.policyTimeBucketed?.keepLastN ?? 0}
              min={0}
              onValueChange={(e: any) =>
                updateRetentionField(
                  ["policyTimeBucketed", "keepLastN"],
                  e.valueAsNumber,
                )
              }
            />
          </Grid>
        )}
      </Stack>
    </Box>
  );
};
