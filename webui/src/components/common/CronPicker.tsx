import {
  Box,
  Flex,
  NumberInput,
  Popover,
  Portal,
  Stack,
  Text,
} from "@chakra-ui/react";
import { create } from "@bufbuild/protobuf";
import React, {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { FiAlertCircle, FiCalendar } from "react-icons/fi";
import {
  Schedule_Clock,
  Schedule_ClockSchema,
  ScheduleSchema,
} from "../../../gen/ts/v1/config_pb";
import { PreviewScheduleRequestSchema } from "../../../gen/ts/v1/uiservice_pb";
import { backrestUIService } from "../../api/client";
import {
  buildCronFromBuilderState,
  describeCron,
  parseCronToBuilderState,
  tokenizeCron,
  type CronBuilderState,
  type CronFieldToken,
} from "../../lib/cronUtil";
import * as m from "../../paraglide/messages";
import { useRuntimeState } from "../../state/runtimeState";
import { Button } from "../ui/button";
import {
  CronFieldLegend,
  CronInput,
  findActiveCronTokenIndex,
  getCronFieldHint,
} from "./CronInput";
import { SegmentedControl } from "./SegmentedControl";

export interface CronPickerProps {
  value: string;
  onChange: (val: string) => void;
  clock?: string;
  defaultBuilderOpen?: boolean;
}

const MINUTE_QUICK_STEPS = [5, 10, 15, 30];

const WEEKDAYS = [
  {
    value: 0,
    short: () => m.cron_weekday_short_sun(),
    full: () => m.cron_weekday_sun(),
  },
  {
    value: 1,
    short: () => m.cron_weekday_short_mon(),
    full: () => m.cron_weekday_mon(),
  },
  {
    value: 2,
    short: () => m.cron_weekday_short_tue(),
    full: () => m.cron_weekday_tue(),
  },
  {
    value: 3,
    short: () => m.cron_weekday_short_wed(),
    full: () => m.cron_weekday_wed(),
  },
  {
    value: 4,
    short: () => m.cron_weekday_short_thu(),
    full: () => m.cron_weekday_thu(),
  },
  {
    value: 5,
    short: () => m.cron_weekday_short_fri(),
    full: () => m.cron_weekday_fri(),
  },
  {
    value: 6,
    short: () => m.cron_weekday_short_sat(),
    full: () => m.cron_weekday_sat(),
  },
];

const TWO_DIGIT_FORMAT: Intl.NumberFormatOptions = {
  minimumIntegerDigits: 2,
};

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

const INTERACTIVE_TARGET_SELECTOR =
  'input, button, select, textarea, a, [tabindex], [role="button"], [role="spinbutton"]';

const isFocusableElement = (el: HTMLElement): boolean => {
  if (el.hasAttribute("disabled") || el.hasAttribute("hidden")) return false;
  if (el.tabIndex < 0) return false;
  if (el.closest("[inert], [hidden]")) return false;
  const style = window.getComputedStyle(el);
  if (style.display === "none" || style.visibility === "hidden") return false;
  return true;
};

const getFocusableElements = (container: ParentNode): HTMLElement[] =>
  Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    isFocusableElement,
  );

const isValidTimeZone = (tz: string): boolean => {
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: tz });
    return true;
  } catch {
    return false;
  }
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
  return (
    <NumberInput.Root
      id={id}
      ids={{ input: `${id}-input`, label: `${id}-label` }}
      size="xs"
      width="76px"
      min={min}
      max={max}
      formatOptions={formatOptions}
      value={String(value)}
      onValueChange={(e) => {
        const n = e.valueAsNumber;
        if (Number.isFinite(n)) {
          onChange(Math.max(min, Math.min(max, Math.round(n))));
        }
      }}
    >
      <NumberInput.Control />
      <NumberInput.Input aria-label={ariaLabel} fontFamily="mono" />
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

interface CronPreviewProps {
  isInvalid: boolean;
  isEmpty: boolean;
  error?: string;
  description: string | null;
  nextRunsLabel: string;
  formattedRuns: string[];
  compact?: boolean;
}

const CronPreview: React.FC<CronPreviewProps> = ({
  isInvalid,
  isEmpty,
  error,
  description,
  nextRunsLabel,
  formattedRuns,
  compact = false,
}) => {
  if (isInvalid) {
    return (
      <Flex align="center" gap={1.5} color="fg.error" fontSize="xs">
        <FiAlertCircle size={13} style={{ flexShrink: 0 }} />
        <Text>
          {isEmpty
            ? m.cron_error_required()
            : error ?? m.add_plan_modal_schedule_invalid_cron()}
        </Text>
      </Flex>
    );
  }

  return (
    <Stack gap={0.5} minW={0}>
      {description && (
        <Text
          fontSize={compact ? "xs" : "sm"}
          color="fg"
          fontWeight="medium"
        >
          {description}
        </Text>
      )}
      {formattedRuns.length > 0 && (
        <Flex align="flex-start" gap={1.5} color="fg.muted" fontSize="xs">
          <Box as="span" mt="2px" flexShrink={0} display="inline-flex">
            <FiCalendar size={12} />
          </Box>
          <Text minW={0}>
            {nextRunsLabel}{" "}
            {formattedRuns.map((run, idx) => (
              <React.Fragment key={`${run}-${idx}`}>
                {idx > 0 && " · "}
                <Box as="span" whiteSpace="nowrap">
                  {run}
                </Box>
              </React.Fragment>
            ))}
          </Text>
        </Flex>
      )}
    </Stack>
  );
};

export const CronPicker: React.FC<CronPickerProps> = ({
  value,
  onChange,
  clock,
  defaultBuilderOpen = false,
}) => {
  const [popdownOpen, setPopdownOpen] = useState(defaultBuilderOpen);
  const [focused, setFocused] = useState(false);
  const [caretOffset, setCaretOffset] = useState<number | null>(null);
  const [hoveredIndex, setHoveredIndex] = useState<number | null>(null);
  const [nextRuns, setNextRuns] = useState<Date[]>([]);
  const [backendError, setBackendError] = useState<string | undefined>(
    undefined,
  );

  const anchorRef = useRef<HTMLDivElement>(null);
  const portalContainerRef = useRef<HTMLElement | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const dismissedByEscapeRef = useRef(false);
  const pointerDownInContentRef = useRef(false);
  const cleanupPointerRef = useRef<(() => void) | null>(null);

  const setAnchorRef = useCallback((node: HTMLDivElement | null) => {
    anchorRef.current = node;
    portalContainerRef.current =
      node?.closest<HTMLElement>(
        '[data-scope="dialog"][data-part="content"], [role="dialog"]',
      ) ?? null;
  }, []);

  const { serverTimezone } = useRuntimeState();

  useEffect(() => () => cleanupPointerRef.current?.(), []);

  const parseResult = useMemo(() => tokenizeCron(value), [value]);
  const description = useMemo(
    () => (parseResult.valid ? describeCron(value, parseResult) : null),
    [parseResult, value],
  );
  const builderState = useMemo(() => parseCronToBuilderState(value), [value]);

  const activeTokenIndex = focused
    ? findActiveCronTokenIndex(parseResult.tokens, caretOffset)
    : -1;

  const activeFieldHint = useMemo(
    () => getCronFieldHint(parseResult, activeTokenIndex, hoveredIndex),
    [parseResult, activeTokenIndex, hoveredIndex],
  );

  const clockEnum = useMemo(
    () =>
      Schedule_ClockSchema.values.find((v) => v.name === clock)?.number ??
      Schedule_Clock.LOCAL,
    [clock],
  );

  useEffect(() => {
    if (!value.trim() || !parseResult.valid) {
      setNextRuns([]);
      setBackendError(undefined);
      return;
    }

    let cancelled = false;
    setBackendError(undefined);
    const timer = setTimeout(() => {
      backrestUIService
        .previewSchedule(
          create(PreviewScheduleRequestSchema, {
            schedule: create(ScheduleSchema, {
              schedule: { case: "cron", value },
              clock: clockEnum,
            }),
            count: 3,
          }),
        )
        .then((resp) => {
          if (cancelled) return;
          if (!resp.valid) {
            setBackendError(
              resp.error || m.add_plan_modal_schedule_invalid_cron(),
            );
            setNextRuns([]);
          } else {
            setBackendError(undefined);
            setNextRuns(resp.nextRunTimesMs.map((ms) => new Date(Number(ms))));
          }
        })
        .catch(() => {
          if (cancelled) return;
          setNextRuns([]);
        });
    }, 150);

    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [value, clockEnum, parseResult.valid]);

  const effectiveTimeZone = useMemo(() => {
    if (clock === "CLOCK_UTC") return "UTC";
    if (
      clock === "CLOCK_LOCAL" &&
      serverTimezone &&
      isValidTimeZone(serverTimezone)
    ) {
      return serverTimezone;
    }
    return undefined;
  }, [clock, serverTimezone]);

  const formattedRuns = useMemo(() => {
    if (nextRuns.length === 0) return [];
    const formatter = new Intl.DateTimeFormat(undefined, {
      weekday: "short",
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
      ...(effectiveTimeZone ? { timeZone: effectiveTimeZone } : {}),
    });
    return nextRuns.map((d) => formatter.format(d));
  }, [nextRuns, effectiveTimeZone]);

  const nextRunsLabel = useMemo(() => {
    if (clock === "CLOCK_UTC") return m.cron_next_runs_utc();
    if (clock === "CLOCK_LAST_RUN_TIME") return m.cron_next_runs_last_run();
    if (
      clock === "CLOCK_LOCAL" &&
      serverTimezone &&
      isValidTimeZone(serverTimezone)
    ) {
      return m.cron_next_runs_server({ tz: serverTimezone });
    }
    return m.cron_next_runs_local();
  }, [clock, serverTimezone]);

  const closeKeepingFocusOnInput = useCallback(() => {
    dismissedByEscapeRef.current = true;
    setPopdownOpen(false);
    const el = inputRef.current;
    if (el && document.activeElement !== el) {
      el.focus();
    }
  }, []);

  const handleTogglePopdown = useCallback(() => {
    if (popdownOpen) {
      closeKeepingFocusOnInput();
    } else {
      dismissedByEscapeRef.current = false;
      setPopdownOpen(true);
      inputRef.current?.focus();
    }
  }, [popdownOpen, closeKeepingFocusOnInput]);

  const handleSelectToken = useCallback((token?: CronFieldToken) => {
    const el = inputRef.current;
    if (!el) return;
    dismissedByEscapeRef.current = false;
    setPopdownOpen(true);
    setFocused(true);
    el.focus();
    if (token) {
      el.setSelectionRange(token.start, token.end);
      setCaretOffset(token.start);
    }
  }, []);

  const handleCompositeBlur = useCallback(
    (e: React.FocusEvent<HTMLElement>, leavingInput: boolean) => {
      if (leavingInput) {
        setFocused(false);
        setCaretOffset(null);
      }

      const nextTarget = e.relatedTarget;
      if (nextTarget instanceof Node) {
        if (
          anchorRef.current?.contains(nextTarget) ||
          contentRef.current?.contains(nextTarget)
        ) {
          return;
        }
        setPopdownOpen(false);
        dismissedByEscapeRef.current = false;
        return;
      }

      queueMicrotask(() => {
        const active = document.activeElement;
        const inAnchor = Boolean(anchorRef.current?.contains(active));
        const inContent = Boolean(contentRef.current?.contains(active));
        if (!inAnchor) {
          setFocused(false);
          setCaretOffset(null);
        }
        if (!inAnchor && !inContent && !pointerDownInContentRef.current) {
          setPopdownOpen(false);
          dismissedByEscapeRef.current = false;
        }
      });
    },
    [],
  );

  const handleInputKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLInputElement>) => {
      if (e.key === "Escape" && popdownOpen) {
        e.preventDefault();
        e.stopPropagation();
        closeKeepingFocusOnInput();
        return;
      }

      if (e.key === "Tab" && !e.shiftKey && popdownOpen && contentRef.current) {
        const focusables = getFocusableElements(contentRef.current);
        if (focusables.length > 0) {
          e.preventDefault();
          focusables[0].focus();
        }
      }
    },
    [popdownOpen, closeKeepingFocusOnInput],
  );

  const handleContentKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLDivElement>) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        closeKeepingFocusOnInput();
        return;
      }

      if (e.key === "Tab" && contentRef.current) {
        const focusables = getFocusableElements(contentRef.current);
        if (focusables.length === 0) return;
        const active = document.activeElement;

        if (e.shiftKey && active === focusables[0]) {
          e.preventDefault();
          inputRef.current?.focus();
          return;
        }

        if (!e.shiftKey && active === focusables[focusables.length - 1]) {
          e.preventDefault();
          const anchorEl = anchorRef.current;
          const contentEl = contentRef.current;
          const scope = anchorEl?.closest('[role="dialog"]') ?? document.body;
          const outsideFocusables = getFocusableElements(scope).filter(
            (el) => !contentEl.contains(el),
          );
          let anchorLastIdx = -1;
          if (anchorEl) {
            for (let i = 0; i < outsideFocusables.length; i++) {
              if (anchorEl.contains(outsideFocusables[i])) {
                anchorLastIdx = i;
              }
            }
          }
          const nextEl =
            anchorLastIdx !== -1
              ? outsideFocusables[anchorLastIdx + 1]
              : undefined;

          setPopdownOpen(false);
          setFocused(false);
          setCaretOffset(null);

          if (nextEl) {
            dismissedByEscapeRef.current = false;
            nextEl.focus();
          } else {
            dismissedByEscapeRef.current = true;
            inputRef.current?.focus();
          }
        }
      }
    },
    [closeKeepingFocusOnInput],
  );

  const handleContentPointerDownCapture = useCallback(() => {
    pointerDownInContentRef.current = true;
    cleanupPointerRef.current?.();
    const clearFlag = () => {
      pointerDownInContentRef.current = false;
      cleanupPointerRef.current = null;
      window.removeEventListener("pointerup", clearFlag);
      window.removeEventListener("pointercancel", clearFlag);
    };
    window.addEventListener("pointerup", clearFlag);
    window.addEventListener("pointercancel", clearFlag);
    cleanupPointerRef.current = () => {
      window.removeEventListener("pointerup", clearFlag);
      window.removeEventListener("pointercancel", clearFlag);
    };
  }, []);

  const handleContentMouseDown = useCallback(
    (e: React.MouseEvent<HTMLDivElement>) => {
      const target = e.target;
      if (
        target instanceof HTMLElement &&
        target.closest(INTERACTIVE_TARGET_SELECTOR)
      ) {
        return;
      }
      e.preventDefault();
    },
    [],
  );

  const updateBuilder = (
    nextState: Exclude<CronBuilderState, { cadence: "custom" }>,
  ) => {
    onChange(buildCronFromBuilderState(nextState));
  };

  const handleCadenceChange = (cadence: string) => {
    const existingHour =
      builderState.cadence === "daily" ||
      builderState.cadence === "weekly" ||
      builderState.cadence === "monthly"
        ? builderState.hour
        : 2;
    const existingMinute =
      builderState.cadence === "hourly" ||
      builderState.cadence === "daily" ||
      builderState.cadence === "weekly" ||
      builderState.cadence === "monthly"
        ? builderState.minute
        : 0;

    switch (cadence) {
      case "minutes":
        updateBuilder({
          cadence: "minutes",
          intervalMinutes:
            builderState.cadence === "minutes"
              ? builderState.intervalMinutes
              : 15,
        });
        break;
      case "hourly":
        updateBuilder({
          cadence: "hourly",
          intervalHours:
            builderState.cadence === "hourly" ? builderState.intervalHours : 1,
          minute: existingMinute,
        });
        break;
      case "daily":
        updateBuilder({
          cadence: "daily",
          hour: existingHour,
          minute: existingMinute,
        });
        break;
      case "weekly":
        updateBuilder({
          cadence: "weekly",
          days:
            builderState.cadence === "weekly" ? builderState.days : [1, 3, 5],
          hour: existingHour,
          minute: existingMinute,
        });
        break;
      case "monthly":
        updateBuilder({
          cadence: "monthly",
          mode: builderState.cadence === "monthly" ? builderState.mode : "day",
          day: builderState.cadence === "monthly" ? builderState.day : 1,
          hour: existingHour,
          minute: existingMinute,
        });
        break;
    }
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

  const isEmpty = value.trim().length === 0;
  const effectiveError = isEmpty
    ? m.cron_error_required()
    : !parseResult.valid
      ? (parseResult.error ?? m.add_plan_modal_schedule_invalid_cron())
      : backendError;
  const isInvalid = Boolean(effectiveError);

  const previewProps: CronPreviewProps = {
    isInvalid,
    isEmpty,
    error: effectiveError,
    description,
    nextRunsLabel,
    formattedRuns,
  };

  return (
    <Stack gap={1.5} width="full">
      <Popover.Root
        open={popdownOpen}
        lazyMount
        unmountOnExit
        onOpenChange={(details) => {
          setPopdownOpen(details.open);
          if (!details.open) {
            dismissedByEscapeRef.current = false;
          }
        }}
        autoFocus={false}
        restoreFocus={false}
        closeOnInteractOutside={true}
        closeOnEscape={true}
        persistentElements={[() => anchorRef.current]}
        positioning={{
          placement: "bottom-start",
          gutter: 6,
          sameWidth: true,
          flip: true,
        }}
        onInteractOutside={(event) => {
          const target = event.detail.originalEvent.target;
          if (target instanceof Node && anchorRef.current?.contains(target)) {
            event.preventDefault();
          }
        }}
        onEscapeKeyDown={(event) => {
          event.preventDefault();
          event.stopPropagation();
          closeKeepingFocusOnInput();
        }}
      >
        <Popover.Anchor ref={setAnchorRef} width="full">
          <Box
            width="full"
            bg="bg"
            borderWidth="1px"
            borderColor={isInvalid ? "border.error" : "border"}
            borderRadius="md"
            height="9"
            position="relative"
            overflow="hidden"
            onClick={() => {
              dismissedByEscapeRef.current = false;
              setPopdownOpen(true);
              inputRef.current?.focus();
            }}
            _focusWithin={{
              outline: "2px solid",
              outlineColor: isInvalid ? "border.error" : "focusRing",
              outlineOffset: "-1px",
            }}
          >
            <CronInput
              inputRef={inputRef}
              value={value}
              onChange={onChange}
              parseResult={parseResult}
              activeTokenIndex={activeTokenIndex}
              popdownOpen={popdownOpen}
              onTogglePopdown={handleTogglePopdown}
              onCaretChange={setCaretOffset}
              onInputFocus={() => {
                setFocused(true);
                const el = inputRef.current;
                setCaretOffset(el ? el.selectionStart : null);
                if (!dismissedByEscapeRef.current) {
                  setPopdownOpen(true);
                }
              }}
              onInputBlur={(e) => handleCompositeBlur(e, true)}
              onInputClick={() => {
                const el = inputRef.current;
                setCaretOffset(el ? el.selectionStart : null);
                dismissedByEscapeRef.current = false;
                setPopdownOpen(true);
              }}
              onInputKeyDown={handleInputKeyDown}
              placeholder={m.cron_placeholder()}
              invalid={isInvalid}
              aria-label={m.add_plan_modal_schedule_cron_expression()}
            />
          </Box>
          <CronFieldLegend
            parseResult={parseResult}
            activeTokenIndex={activeTokenIndex}
            hoveredIndex={hoveredIndex}
            onHoverChange={setHoveredIndex}
            onSelectToken={handleSelectToken}
          />
        </Popover.Anchor>

        <Portal container={portalContainerRef}>
          <Popover.Positioner zIndex={2000}>
            <Popover.Content
              ref={contentRef}
              bg="bg.panel"
              borderWidth="1px"
              borderColor="border"
              borderRadius="lg"
              shadow="lg"
              p={0}
              width="auto"
              maxWidth="none"
              overflow="hidden"
              onKeyDown={handleContentKeyDown}
              onBlur={(e) => handleCompositeBlur(e, false)}
              onPointerDownCapture={handleContentPointerDownCapture}
              onMouseDown={handleContentMouseDown}
            >
              {/* Popdown body */}
              <Box p={3}>
                <Stack gap={2.5}>
                  <SegmentedControl
                    size="xs"
                    value={builderState.cadence}
                    onChange={handleCadenceChange}
                    options={[
                      {
                        value: "minutes",
                        label: m.cron_cadence_minutes(),
                      },
                      { value: "hourly", label: m.cron_cadence_hourly() },
                      { value: "daily", label: m.cron_cadence_daily() },
                      { value: "weekly", label: m.cron_cadence_weekly() },
                      {
                        value: "monthly",
                        label: m.cron_cadence_monthly(),
                      },
                    ]}
                  />

                  {parseResult.valid &&
                    !backendError &&
                    builderState.cadence === "custom" && (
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
                          updateBuilder({
                            cadence: "minutes",
                            intervalMinutes,
                          })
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
                              builderState.intervalMinutes === step
                                ? "solid"
                                : "outline"
                            }
                            onClick={() =>
                              updateBuilder({
                                cadence: "minutes",
                                intervalMinutes: step,
                              })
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
                          updateBuilder({
                            ...builderState,
                            intervalHours,
                          })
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
                        onChange={(minute) =>
                          updateBuilder({
                            ...builderState,
                            minute,
                          })
                        }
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
                          const active = builderState.days.includes(
                            day.value,
                          );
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
                          {
                            value: "day",
                            label: m.cron_builder_monthly_day(),
                          },
                          {
                            value: "lastDay",
                            label: m.cron_builder_monthly_last_day(),
                          },
                        ]}
                      />
                      {builderState.mode === "day" && (
                        <CronNumberInput
                          value={builderState.day}
                          min={1}
                          max={31}
                          ariaLabel={m.cron_builder_day_of_month_aria()}
                          onChange={(day) =>
                            updateBuilder({ ...builderState, day })
                          }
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
              </Box>

              {/* Mirrored live preview / error footer */}
              <Flex
                bg="bg.subtle"
                borderTopWidth="1px"
                borderColor="border.subtle"
                px={3}
                py={2.5}
                justify="space-between"
                align="flex-start"
                gap={2}
              >
                <Box flex={1} minW={0}>
                  <CronPreview {...previewProps} compact />
                </Box>
                <Button
                  type="button"
                  size="2xs"
                  variant="ghost"
                  flexShrink={0}
                  onClick={closeKeepingFocusOnInput}
                >
                  {m.cron_builder_done()}
                </Button>
              </Flex>
            </Popover.Content>
          </Popover.Positioner>
        </Portal>
      </Popover.Root>

      {/* Resting summary / error (hidden while popdown mirrors it to avoid duplication and layout jump) */}
      <Box
        visibility={popdownOpen ? "hidden" : "visible"}
        aria-hidden={popdownOpen || undefined}
      >
        <CronPreview {...previewProps} />
      </Box>
    </Stack>
  );
};
