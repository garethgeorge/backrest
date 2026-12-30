import { Box, Stack, Text } from "@chakra-ui/react";
import { Radio, RadioGroup } from "../ui/radio";
import { NumberInputField } from "./NumberInput";
import { SegmentedControl } from "./SegmentedControl";
import { CronPicker } from "./CronPicker";
import { Field } from "../ui/field";
import React, { useEffect } from "react";
import {
  Schedule_Clock,
  Schedule_ClockSchema,
} from "../../../gen/ts/v1/config_pb";
import * as m from "../../paraglide/messages";

export interface ScheduleDefaults {
  maxFrequencyDays: number;
  maxFrequencyHours: number;
  cron: string;
  clock: Schedule_Clock;
}

export const ScheduleDefaultsInfrequent: ScheduleDefaults = {
  maxFrequencyDays: 30,
  maxFrequencyHours: 30 * 24,
  // 05:00 on the first day of the month
  cron: "0 5 1 * *",
  clock: Schedule_Clock.LAST_RUN_TIME,
};

export const ScheduleDefaultsDaily: ScheduleDefaults = {
  maxFrequencyDays: 1,
  maxFrequencyHours: 24,
  // every 4 hours
  cron: "0 */4 * * *",
  clock: Schedule_Clock.LOCAL,
};

export const isScheduleEnabled = (sched: any): boolean =>
  Boolean(
    sched &&
      !sched.disabled &&
      (sched.cron != null ||
        sched.maxFrequencyHours > 0 ||
        sched.maxFrequencyDays > 0),
  );

type SchedulingMode =
  "" | "disabled" | "maxFrequencyDays" | "maxFrequencyHours" | "cron";

export const ScheduleFormItem = ({
  value,
  onChange,
  defaults = ScheduleDefaultsDaily,
}: {
  value: any;
  onChange: (val: any) => void;
  defaults?: ScheduleDefaults;
}) => {
  // Ensure we have a valid object to work with
  const schedule = value || {};

  // Initialize clock if missing. Use the enum NAME (string) to match the
  // JSON form-data convention produced by protobuf-es toJson; mixing in a
  // number here causes fromJson to reject the field on submit.
  useEffect(() => {
    if (schedule && (schedule.clock === undefined || schedule.clock === null)) {
      const name = Schedule_ClockSchema.values.find(
        (v) => v.number === defaults.clock,
      )?.name;
      if (name) onChange({ ...schedule, clock: name });
    }
  }, [schedule.clock]);

  const determineMode = (): SchedulingMode => {
    if (!schedule) return "";
    if (schedule.disabled) return "disabled";
    if (schedule.maxFrequencyDays != null) return "maxFrequencyDays";
    if (schedule.maxFrequencyHours != null) return "maxFrequencyHours";
    if (schedule.cron != null) return "cron";
    return ""; // Default or nothing
  };

  const mode = determineMode();

  const handleModeChange = (newMode: string) => {
    const clock =
      schedule.clock ??
      Schedule_ClockSchema.values.find((v) => v.number === defaults.clock)
        ?.name;
    let newSchedule: any = { clock };

    if (newMode === "maxFrequencyDays") {
      newSchedule.maxFrequencyDays = defaults.maxFrequencyDays;
    } else if (newMode === "maxFrequencyHours") {
      newSchedule.maxFrequencyHours = defaults.maxFrequencyHours;
    } else if (newMode === "cron") {
      newSchedule.cron = defaults.cron;
    } else if (newMode === "disabled") {
      newSchedule.disabled = true;
    }
    onChange(newSchedule);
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
        {/* Schedule Mode */}
        <Field label={m.add_plan_modal_schedule_type_label()}>
          <SegmentedControl
            value={mode}
            onChange={handleModeChange}
            options={[
              { value: "cron", label: m.add_plan_modal_schedule_cron() },
              {
                value: "maxFrequencyHours",
                label: m.add_plan_modal_schedule_interval_hours(),
              },
              {
                value: "maxFrequencyDays",
                label: m.add_plan_modal_schedule_interval_days(),
              },
              {
                value: "disabled",
                label: m.add_plan_modal_schedule_disabled_label(),
              },
            ]}
          />
        </Field>

        {/* Mode Specific Input */}
        {mode === "cron" && (
          <Field label={m.add_plan_modal_schedule_cron_expression()}>
            <CronPicker
              value={schedule.cron ?? ""}
              onChange={(cron) => onChange({ ...schedule, cron })}
              clock={clockEnumValueToString(schedule.clock)}
            />
          </Field>
        )}

        {mode === "maxFrequencyDays" && (
          <NumberInputField
            label={m.add_plan_modal_schedule_interval_in_days()}
            value={schedule.maxFrequencyDays ?? 0}
            onValueChange={(e: any) => {
              if (!Number.isNaN(e.valueAsNumber)) {
                onChange({ ...schedule, maxFrequencyDays: e.valueAsNumber });
              }
            }}
            min={1}
            maxW="sm"
          />
        )}

        {mode === "maxFrequencyHours" && (
          <NumberInputField
            label={m.add_plan_modal_schedule_interval_in_hours()}
            value={schedule.maxFrequencyHours ?? 0}
            onValueChange={(e: any) => {
              if (!Number.isNaN(e.valueAsNumber)) {
                onChange({ ...schedule, maxFrequencyHours: e.valueAsNumber });
              }
            }}
            min={1}
            maxW="sm"
          />
        )}

        {mode !== "disabled" && (
          /* Clock Selection */
          <Field
            label={m.add_plan_modal_schedule_reference_clock()}
            helperText={m.add_plan_modal_schedule_time_zone()}
          >
            <RadioGroup
              value={clockEnumValueToString(schedule.clock)}
              onValueChange={(e) => {
                // Store the enum NAME (string) so the value round-trips
                // through fromJson on submit.
                const clk = Schedule_ClockSchema.values.find(
                  (v) => v.name === e.value,
                );
                if (clk) onChange({ ...schedule, clock: clk.name });
              }}
            >
              <Stack direction="row" gap={4} flexWrap="wrap">
                <Radio value="CLOCK_LOCAL">
                  {m.add_plan_modal_local()}
                </Radio>
                <Radio value="CLOCK_UTC">
                  {m.add_plan_modal_schedule_time_utc()}
                </Radio>
                <Radio value="CLOCK_LAST_RUN_TIME">
                  {m.add_plan_modal_schedule_time_last()}
                </Radio>
              </Stack>
            </RadioGroup>
          </Field>
        )}
        {mode === "disabled" && (
          <Text color="fg.muted" fontSize="sm">
            {m.add_plan_modal_schedule_disabled_description()}
          </Text>
        )}
      </Stack>
    </Box>
  );
};

const clockEnumValueToString = (
  clock: Schedule_Clock | string | number | undefined,
) => {
  if (clock === undefined || clock === null) return undefined;
  if (typeof clock === "string") return clock;
  return Schedule_ClockSchema.values.find((v) => v.number === clock)?.name;
};
