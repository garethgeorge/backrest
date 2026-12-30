import { Flex, NumberInput, Stack, Text } from "@chakra-ui/react";
import React, { useEffect, useId, useRef, useState } from "react";
import {
  buildCronFromBuilderState,
  switchBuilderCadence,
  type CronBuilderState,
} from "../../lib/cronUtil";
import * as m from "../../paraglide/messages";
import { Button } from "../ui/button";
import { SegmentedControl } from "./SegmentedControl";

const MINUTE_QUICK_STEPS = [5, 10, 15, 30];

const WEEKDAYS = [
  { value: 0, short: m.cron_weekday_short_sun, full: m.cron_weekday_sun },
  { value: 1, short: m.cron_weekday_short_mon, full: m.cron_weekday_mon },
  { value: 2, short: m.cron_weekday_short_tue, full: m.cron_weekday_tue },
  { value: 3, short: m.cron_weekday_short_wed, full: m.cron_weekday_wed },
  { value: 4, short: m.cron_weekday_short_thu, full: m.cron_weekday_thu },
  { value: 5, short: m.cron_weekday_short_fri, full: m.cron_weekday_fri },
  { value: 6, short: m.cron_weekday_short_sat, full: m.cron_weekday_sat },
];

const TWO_DIGIT_FORMAT: Intl.NumberFormatOptions = {
  minimumIntegerDigits: 2,
};

interface CronNumberInputProps {
  value: number;
  min: number;
  max: number;
  ariaLabel: string;
  formatOptions?: Intl.NumberFormatOptions;
  onChange: (value: number) => void;
}

const CronNumberInput: React.FC<CronNumberInputProps> = ({
  value,
  min,
  max,
  ariaLabel,
  formatOptions,
  onChange,
}) => {
  const id = useId();
  const [externalKey, setExternalKey] = useState(0);
  const [isFocused, setIsFocused] = useState(false);
  const lastEmittedRef = useRef(value);

  useEffect(() => {
    if (!isFocused && value !== lastEmittedRef.current) {
      lastEmittedRef.current = value;
      setExternalKey((k) => k + 1);
    }
  }, [value, isFocused]);

  const clamp = (n: number) => Math.max(min, Math.min(max, Math.round(n)));

  return (
    <NumberInput.Root
      key={externalKey}
      id={id}
      ids={{ input: `${id}-input`, label: `${id}-label` }}
      size="xs"
      width="76px"
      min={min}
      max={max}
      clampValueOnBlur
      formatOptions={formatOptions}
      defaultValue={String(value)}
      onValueChange={(e) => {
        const trimmed = e.value.trim();
        if (trimmed !== "" && /^\d+$/.test(trimmed)) {
          const n = Number(trimmed);
          if (n >= min && n <= max) {
            lastEmittedRef.current = n;
            onChange(n);
          }
        }
      }}
    >
      <NumberInput.Control />
      <NumberInput.Input
        aria-label={ariaLabel}
        fontFamily="mono"
        onFocus={() => setIsFocused(true)}
        onBlur={(e) => {
          setIsFocused(false);
          const trimmed = e.currentTarget.value.trim();
          const parsed = Number(trimmed);
          const isValidInt = trimmed !== "" && /^\d+$/.test(trimmed);
          const next =
            trimmed !== "" && Number.isFinite(parsed) ? clamp(parsed) : value;
          lastEmittedRef.current = next;
          if (next !== value) {
            onChange(next);
          }
          if (!isValidInt) {
            setExternalKey((k) => k + 1);
          }
        }}
      />
    </NumberInput.Root>
  );
};

const TimeSelectors: React.FC<{
  hour: number;
  minute: number;
  onChange: (hour: number, minute: number) => void;
}> = ({ hour, minute, onChange }) => (
  <Flex align="center" gap={1.5}>
    <Text fontSize="xs" color="fg.muted">
      {m.cron_builder_at_time()}
    </Text>
    <CronNumberInput
      value={hour}
      min={0}
      max={23}
      formatOptions={TWO_DIGIT_FORMAT}
      ariaLabel={m.cron_builder_hour_aria()}
      onChange={(nextHour) => onChange(nextHour, minute)}
    />
    <Text fontSize="xs" color="fg.muted" fontFamily="mono">
      :
    </Text>
    <CronNumberInput
      value={minute}
      min={0}
      max={59}
      formatOptions={TWO_DIGIT_FORMAT}
      ariaLabel={m.cron_builder_minute_aria()}
      onChange={(nextMinute) => onChange(hour, nextMinute)}
    />
  </Flex>
);

export interface CronBuilderPanelProps {
  builderState: CronBuilderState;
  showCustomNotice: boolean;
  activeFieldHint?: string;
  onChange: (cron: string) => void;
}

export const CronBuilderPanel: React.FC<CronBuilderPanelProps> = ({
  builderState,
  showCustomNotice,
  activeFieldHint,
  onChange,
}) => {
  const updateBuilder = (
    nextState: Exclude<CronBuilderState, { cadence: "custom" }>,
  ) => {
    onChange(buildCronFromBuilderState(nextState));
  };

  const toggleWeekday = (day: number) => {
    if (builderState.cadence !== "weekly") return;
    const exists = builderState.days.includes(day);
    if (exists && builderState.days.length === 1) return;
    const nextDays = exists
      ? builderState.days.filter((d) => d !== day)
      : [...builderState.days, day].sort((a, b) => a - b);
    updateBuilder({ ...builderState, days: nextDays });
  };

  return (
    <Stack gap={2.5}>
      <SegmentedControl
        size="xs"
        value={builderState.cadence}
        onChange={(cadence) => {
          const next = switchBuilderCadence(builderState, cadence);
          if (next) updateBuilder(next);
        }}
        options={[
          { value: "minutes", label: m.cron_cadence_minutes() },
          { value: "hourly", label: m.cron_cadence_hourly() },
          { value: "daily", label: m.cron_cadence_daily() },
          { value: "weekly", label: m.cron_cadence_weekly() },
          { value: "monthly", label: m.cron_cadence_monthly() },
        ]}
      />

      {showCustomNotice && builderState.cadence === "custom" && (
        <Text
          fontSize="xs"
          color="fg.muted"
          bg="bg.subtle"
          borderWidth="1px"
          borderColor="border.subtle"
          borderRadius="sm"
          px={2.5}
          py={1.5}
        >
          {m.cron_builder_custom_notice()}
        </Text>
      )}

      {builderState.cadence === "minutes" && (
        <Flex align="center" gap={2} flexWrap="wrap">
          <Text fontSize="xs" color="fg.muted">
            {m.cron_builder_every()}
          </Text>
          <CronNumberInput
            value={builderState.intervalMinutes}
            min={1}
            max={59}
            ariaLabel={m.cron_builder_interval_minutes_aria()}
            onChange={(intervalMinutes) =>
              updateBuilder({ cadence: "minutes", intervalMinutes })
            }
          />
          <Text fontSize="xs" color="fg.muted">
            {m.cron_builder_minutes_unit()}
          </Text>
          <Flex gap={1} align="center">
            {MINUTE_QUICK_STEPS.map((step) => (
              <Button
                key={step}
                type="button"
                size="2xs"
                variant={
                  builderState.intervalMinutes === step ? "solid" : "outline"
                }
                onClick={() =>
                  updateBuilder({ cadence: "minutes", intervalMinutes: step })
                }
              >
                {step}m
              </Button>
            ))}
          </Flex>
        </Flex>
      )}

      {builderState.cadence === "hourly" && (
        <Flex align="center" gap={2} flexWrap="wrap">
          <Text fontSize="xs" color="fg.muted">
            {m.cron_builder_every()}
          </Text>
          <CronNumberInput
            value={builderState.intervalHours}
            min={1}
            max={23}
            ariaLabel={m.cron_builder_interval_hours_aria()}
            onChange={(intervalHours) =>
              updateBuilder({ ...builderState, intervalHours })
            }
          />
          <Text fontSize="xs" color="fg.muted">
            {m.cron_builder_hours_unit()}
          </Text>
          <Text fontSize="xs" color="fg.muted">
            {m.cron_builder_at_minute()}
          </Text>
          <CronNumberInput
            value={builderState.minute}
            min={0}
            max={59}
            formatOptions={TWO_DIGIT_FORMAT}
            ariaLabel={m.cron_builder_minute_aria()}
            onChange={(minute) => updateBuilder({ ...builderState, minute })}
          />
        </Flex>
      )}

      {builderState.cadence === "daily" && (
        <TimeSelectors
          hour={builderState.hour}
          minute={builderState.minute}
          onChange={(hour, minute) =>
            updateBuilder({ cadence: "daily", hour, minute })
          }
        />
      )}

      {builderState.cadence === "weekly" && (
        <Flex align="center" gap={3} flexWrap="wrap">
          <Flex gap={1} align="center">
            {WEEKDAYS.map((day) => {
              const active = builderState.days.includes(day.value);
              return (
                <Button
                  key={day.value}
                  type="button"
                  size="xs"
                  width="8"
                  height="8"
                  px="0"
                  borderRadius="full"
                  variant={active ? "solid" : "outline"}
                  aria-label={day.full()}
                  aria-pressed={active}
                  onClick={() => toggleWeekday(day.value)}
                >
                  {day.short()}
                </Button>
              );
            })}
          </Flex>
          <TimeSelectors
            hour={builderState.hour}
            minute={builderState.minute}
            onChange={(hour, minute) =>
              updateBuilder({ ...builderState, hour, minute })
            }
          />
        </Flex>
      )}

      {builderState.cadence === "monthly" && (
        <Flex align="center" gap={3} flexWrap="wrap">
          <SegmentedControl
            size="xs"
            value={builderState.mode}
            onChange={(mode) => {
              if (mode === "day" || mode === "lastDay") {
                updateBuilder({ ...builderState, mode });
              }
            }}
            options={[
              { value: "day", label: m.cron_builder_monthly_day() },
              { value: "lastDay", label: m.cron_builder_monthly_last_day() },
            ]}
          />
          {builderState.mode === "day" && (
            <CronNumberInput
              value={builderState.day}
              min={1}
              max={31}
              ariaLabel={m.cron_builder_day_of_month_aria()}
              onChange={(day) => updateBuilder({ ...builderState, day })}
            />
          )}
          <TimeSelectors
            hour={builderState.hour}
            minute={builderState.minute}
            onChange={(hour, minute) =>
              updateBuilder({ ...builderState, hour, minute })
            }
          />
        </Flex>
      )}

      <Text
        fontSize="xs"
        color="fg.muted"
        fontFamily={activeFieldHint ? undefined : "mono"}
      >
        {activeFieldHint ?? m.cron_builder_syntax_ref()}
      </Text>
    </Stack>
  );
};
