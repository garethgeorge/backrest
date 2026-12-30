import { Box, Flex, Popover, Stack, Text } from "@chakra-ui/react";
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
  describeCron,
  parseCronToBuilderState,
  tokenizeCron,
  type CronFieldToken,
} from "../../lib/cronUtil";
import * as m from "../../paraglide/messages";
import { useRuntimeState } from "../../state/runtimeState";
import { Button } from "../ui/button";
import { CronBuilderPanel } from "./CronBuilderPanel";
import {
  CronFieldLegend,
  CronInput,
  findActiveCronTokenIndex,
  getCronFieldHint,
} from "./CronInput";

export interface CronPickerProps {
  value: string;
  onChange: (val: string) => void;
  clock?: string;
}

const isValidTimeZone = (tz: string): boolean => {
  try {
    new Intl.DateTimeFormat("en-US", { timeZone: tz });
    return true;
  } catch {
    return false;
  }
};

interface CronPreviewProps {
  error?: string;
  errorId?: string;
  description: string | null;
  nextRunsLabel: string;
  formattedRuns: string[];
  compact?: boolean;
}

const CronPreview: React.FC<CronPreviewProps> = ({
  error,
  errorId,
  description,
  nextRunsLabel,
  formattedRuns,
  compact = false,
}) => {
  if (error) {
    return (
      <Flex
        id={errorId}
        role={errorId ? "alert" : undefined}
        align="center"
        gap={1.5}
        color="fg.error"
        fontSize="xs"
      >
        <FiAlertCircle size={13} style={{ flexShrink: 0 }} />
        <Text>{error}</Text>
      </Flex>
    );
  }

  return (
    <Stack gap={0.5} minW={0}>
      {description && (
        <Text fontSize={compact ? "xs" : "sm"} color="fg" fontWeight="medium">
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
}) => {
  const popdownId = useId();
  const errorId = useId();

  const [popdownOpen, setPopdownOpen] = useState(false);
  const [focused, setFocused] = useState(false);
  const [caretOffset, setCaretOffset] = useState<number | null>(null);
  const [hoveredIndex, setHoveredIndex] = useState<number | null>(null);
  const [nextRuns, setNextRuns] = useState<Date[]>([]);
  const [backendError, setBackendError] = useState<string | undefined>(
    undefined,
  );

  const anchorRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const dismissedByEscapeRef = useRef(false);

  const { serverTimezone } = useRuntimeState();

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
    setNextRuns([]);
    setBackendError(undefined);
    if (!value.trim() || !parseResult.valid) {
      return;
    }

    const controller = new AbortController();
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
          { signal: controller.signal },
        )
        .then((resp) => {
          if (controller.signal.aborted) return;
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
          if (controller.signal.aborted) return;
          setNextRuns([]);
        });
    }, 150);

    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [value, clockEnum, parseResult.valid]);

  const hasValidServerTz = useMemo(
    () => Boolean(serverTimezone && isValidTimeZone(serverTimezone)),
    [serverTimezone],
  );

  const effectiveTimeZone = useMemo(() => {
    if (clock === "CLOCK_UTC") return "UTC";
    return hasValidServerTz ? serverTimezone : undefined;
  }, [clock, hasValidServerTz, serverTimezone]);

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
    if (clock === "CLOCK_LAST_RUN_TIME") {
      return hasValidServerTz
        ? m.cron_next_runs_last_run_server({ tz: serverTimezone })
        : m.cron_next_runs_last_run();
    }
    return hasValidServerTz
      ? m.cron_next_runs_server({ tz: serverTimezone })
      : m.cron_next_runs_local();
  }, [clock, hasValidServerTz, serverTimezone]);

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

  const handleInputKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLInputElement>) => {
      if (e.key === "Escape" && popdownOpen) {
        e.preventDefault();
        e.stopPropagation();
        closeKeepingFocusOnInput();
      }
    },
    [popdownOpen, closeKeepingFocusOnInput],
  );

  const effectiveError = !value.trim()
    ? m.cron_error_required()
    : !parseResult.valid
      ? (parseResult.error ?? m.add_plan_modal_schedule_invalid_cron())
      : backendError;
  const isInvalid = Boolean(effectiveError);

  const previewProps: Omit<CronPreviewProps, "errorId" | "compact"> = {
    error: effectiveError,
    description,
    nextRunsLabel,
    formattedRuns,
  };

  return (
    <Stack gap={1.5} width="full">
      <Popover.Root
        open={popdownOpen}
        ids={{ content: popdownId }}
        portalled={false}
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
        <Popover.Anchor ref={anchorRef} width="full">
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
              setCaretOffset(inputRef.current?.selectionStart ?? null);
              if (!dismissedByEscapeRef.current) {
                setPopdownOpen(true);
              }
            }}
            onInputBlur={() => {
              setFocused(false);
              setCaretOffset(null);
            }}
            onInputClick={() => {
              setCaretOffset(inputRef.current?.selectionStart ?? null);
              dismissedByEscapeRef.current = false;
              setPopdownOpen(true);
            }}
            onInputKeyDown={handleInputKeyDown}
            placeholder={m.cron_placeholder()}
            invalid={isInvalid}
            aria-label={m.add_plan_modal_schedule_cron_expression()}
            aria-describedby={isInvalid ? errorId : undefined}
            aria-controls={popdownOpen ? popdownId : undefined}
          />
          <CronFieldLegend
            parseResult={parseResult}
            activeTokenIndex={activeTokenIndex}
            hoveredIndex={hoveredIndex}
            onHoverChange={setHoveredIndex}
            onSelectToken={handleSelectToken}
          />
        </Popover.Anchor>

        <Popover.Positioner zIndex={2000}>
          <Popover.Content
            bg="bg.panel"
            borderWidth="1px"
            borderColor="border"
            borderRadius="lg"
            shadow="lg"
            p={0}
            width="auto"
            overflow="hidden"
          >
            <Box p={3}>
              <CronBuilderPanel
                builderState={builderState}
                showCustomNotice={parseResult.valid && !backendError}
                activeFieldHint={activeFieldHint}
                onChange={onChange}
              />
            </Box>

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
                <CronPreview
                  {...previewProps}
                  errorId={popdownOpen ? errorId : undefined}
                  compact
                />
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
      </Popover.Root>

      {/* Resting summary / error (hidden while popdown mirrors it to avoid duplication and layout jump) */}
      <Box
        visibility={popdownOpen ? "hidden" : "visible"}
        aria-hidden={popdownOpen || undefined}
      >
        <CronPreview
          {...previewProps}
          errorId={!popdownOpen ? errorId : undefined}
        />
      </Box>
    </Stack>
  );
};
