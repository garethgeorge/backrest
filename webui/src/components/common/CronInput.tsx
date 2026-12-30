import { Box, chakra, Flex, useFieldContext } from "@chakra-ui/react";
import React, { useCallback, useLayoutEffect, useMemo, useRef } from "react";
import { FiChevronDown, FiChevronUp } from "react-icons/fi";
import {
  getCronFieldOrder,
  type CronFieldKind,
  type CronFieldToken,
  type CronParseResult,
  type CronSubtokenKind,
} from "../../lib/cronUtil";
import * as m from "../../paraglide/messages";

export interface CronInputProps {
  inputRef: React.RefObject<HTMLInputElement | null>;
  value: string;
  onChange: (value: string) => void;
  parseResult: CronParseResult;
  activeTokenIndex: number;
  popdownOpen: boolean;
  onTogglePopdown: () => void;
  onCaretChange: (offset: number | null) => void;
  onInputFocus: () => void;
  onInputBlur: () => void;
  onInputClick: () => void;
  onInputKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => void;
  placeholder?: string;
  invalid?: boolean;
  "aria-label"?: string;
  "aria-describedby"?: string;
  "aria-controls"?: string;
}

export interface CronFieldLegendProps {
  parseResult: CronParseResult;
  activeTokenIndex: number;
  hoveredIndex: number | null;
  onHoverChange: (index: number | null) => void;
  onSelectToken: (token?: CronFieldToken) => void;
}

const fieldColor = (hue: string) => ({
  color: { base: `${hue}.700`, _dark: `${hue}.300` },
  dotBg: { base: `${hue}.600`, _dark: `${hue}.300` },
  activeBorder: { base: `${hue}.400`, _dark: `${hue}.500` },
  activeBg: { base: `${hue}.50`, _dark: `${hue}.950/60` },
});

interface FieldVisualStyle extends ReturnType<typeof fieldColor> {
  label: () => string;
  hint?: () => string;
}

const FIELD_STYLES: Record<CronFieldKind, FieldVisualStyle> = {
  second: { ...fieldColor("cyan"), label: m.cron_field_second, hint: m.cron_hint_second },
  minute: { ...fieldColor("blue"), label: m.cron_field_minute, hint: m.cron_hint_minute },
  hour: { ...fieldColor("purple"), label: m.cron_field_hour, hint: m.cron_hint_hour },
  dom: { ...fieldColor("teal"), label: m.cron_field_dom, hint: m.cron_hint_dom },
  month: { ...fieldColor("orange"), label: m.cron_field_month, hint: m.cron_hint_month },
  dow: { ...fieldColor("pink"), label: m.cron_field_dow, hint: m.cron_hint_dow },
  year: { ...fieldColor("cyan"), label: m.cron_field_year, hint: m.cron_hint_year },
  alias: { ...fieldColor("green"), label: m.cron_field_alias, hint: m.cron_hint_alias },
  extra: { ...fieldColor("red"), label: m.cron_field_extra },
};

const SHARED_TEXT_METRICS = {
  fontFamily: "mono",
  fontSize: "sm",
  fontWeight: "medium",
  lineHeight: "calc(2.25rem - 2px)",
  letterSpacing: "0.03em",
  whiteSpace: "pre" as const,
  fontVariantLigatures: "none" as const,
};

export const findActiveCronTokenIndex = (
  tokens: readonly CronFieldToken[],
  caretOffset: number | null,
): number => {
  if (caretOffset === null || tokens.length === 0) return -1;
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (caretOffset >= tok.start && caretOffset <= tok.end) {
      return i;
    }
  }
  return -1;
};

interface LegendEntry {
  kind: CronFieldKind;
  token?: CronFieldToken;
  tokenIndex: number;
}

const buildLegendEntries = (parseResult: CronParseResult): LegendEntry[] => {
  const { tokens, isAlias, fieldCount } = parseResult;
  if (isAlias) {
    return tokens.map((token, idx) => ({
      kind: token.field,
      token,
      tokenIndex: idx,
    }));
  }
  const baseFields = getCronFieldOrder(fieldCount);
  const entries: LegendEntry[] = baseFields.map((kind, idx) => ({
    kind,
    token: tokens[idx],
    tokenIndex: idx,
  }));
  for (let i = baseFields.length; i < tokens.length; i++) {
    entries.push({
      kind: tokens[i].field,
      token: tokens[i],
      tokenIndex: i,
    });
  }
  return entries;
};

const subtokenProps = (
  field: CronFieldKind,
  subKind: CronSubtokenKind,
  tokenHasError: boolean,
) => {
  if (subKind === "invalid") {
    return {
      color: { base: "red.700", _dark: "red.300" },
      bg: { base: "red.50", _dark: "red.950/60" },
      textDecoration: "underline wavy",
      borderRadius: "2px",
    };
  }
  const baseColor = tokenHasError
    ? { base: "red.700", _dark: "red.300" }
    : FIELD_STYLES[field].color;

  switch (subKind) {
    case "wildcard":
      return { color: baseColor, opacity: 0.72 };
    case "operator":
      return {
        color: tokenHasError
          ? { base: "red.600", _dark: "red.300" }
          : "fg.muted",
      };
    default:
      return { color: baseColor };
  }
};

export const CronInput: React.FC<CronInputProps> = ({
  inputRef,
  value,
  onChange,
  parseResult,
  activeTokenIndex,
  popdownOpen,
  onTogglePopdown,
  onCaretChange,
  onInputFocus,
  onInputBlur,
  onInputClick,
  onInputKeyDown,
  placeholder,
  invalid,
  "aria-label": ariaLabel,
  "aria-describedby": ariaDescribedBy,
  "aria-controls": ariaControls,
}) => {
  const field = useFieldContext();
  const backdropInnerRef = useRef<HTMLDivElement>(null);

  const syncScroll = useCallback(() => {
    const input = inputRef.current;
    const backdrop = backdropInnerRef.current;
    if (!input || !backdrop) return;
    backdrop.style.transform =
      input.scrollLeft > 0 ? `translateX(-${input.scrollLeft}px)` : "";
  }, [inputRef]);

  const syncCaretAndScroll = useCallback(() => {
    const el = inputRef.current;
    if (!el) return;
    onCaretChange(el.selectionStart);
    syncScroll();
  }, [inputRef, onCaretChange, syncScroll]);

  useLayoutEffect(() => {
    syncScroll();
  }, [value, syncScroll]);

  const backdropNodes = useMemo(() => {
    if (!value) {
      return placeholder ? (
        <chakra.span color="fg.subtle" fontWeight="normal">
          {placeholder}
        </chakra.span>
      ) : null;
    }

    const parts: React.ReactNode[] = [];
    let cursor = 0;
    parseResult.tokens.forEach((tok, tokIdx) => {
      if (tok.start > cursor) {
        parts.push(
          <chakra.span key={`ws-${cursor}`}>
            {value.slice(cursor, tok.start)}
          </chakra.span>,
        );
      }
      const isActive = tokIdx === activeTokenIndex;
      const hasError = Boolean(tok.error);
      parts.push(
        <chakra.span
          key={`tok-${tok.start}`}
          borderRadius="2px"
          bg={isActive ? "bg.emphasized" : undefined}
          boxShadow={
            isActive
              ? "0 0 0 2px var(--chakra-colors-bg-emphasized)"
              : undefined
          }
        >
          {tok.subtokens.map((sub) => (
            <chakra.span
              key={`sub-${sub.start}`}
              {...subtokenProps(tok.field, sub.kind, hasError)}
            >
              {value.slice(sub.start, sub.end)}
            </chakra.span>
          ))}
        </chakra.span>,
      );
      cursor = tok.end;
    });
    if (cursor < value.length) {
      parts.push(
        <chakra.span key={`ws-tail-${cursor}`}>
          {value.slice(cursor)}
        </chakra.span>,
      );
    }
    return parts;
  }, [value, placeholder, parseResult.tokens, activeTokenIndex]);

  return (
    <Box
      width="full"
      bg="bg"
      borderWidth="1px"
      borderColor={invalid ? "border.error" : "border"}
      borderRadius="md"
      height="9"
      position="relative"
      overflow="hidden"
      onClick={() => {
        inputRef.current?.focus();
        onInputClick();
      }}
      _focusWithin={{
        outline: "2px solid",
        outlineColor: invalid ? "border.error" : "focusRing",
        outlineOffset: "-1px",
      }}
    >
      <Box
        aria-hidden="true"
        position="absolute"
        inset="0"
        pl="3"
        pr="9"
        overflow="hidden"
        pointerEvents="none"
        userSelect="none"
      >
        <Box ref={backdropInnerRef} height="full" {...SHARED_TEXT_METRICS}>
          {backdropNodes}
        </Box>
      </Box>
      <chakra.input
        ref={inputRef}
        id={field?.ids.control}
        type="text"
        value={value}
        onChange={(e) => {
          onChange(e.target.value);
          onCaretChange(e.target.selectionStart);
          syncScroll();
        }}
        onFocus={onInputFocus}
        onBlur={onInputBlur}
        onClick={(e) => {
          e.stopPropagation();
          onInputClick();
        }}
        onKeyDown={onInputKeyDown}
        onKeyUp={syncCaretAndScroll}
        onSelect={syncCaretAndScroll}
        onScroll={syncScroll}
        aria-label={ariaLabel}
        aria-describedby={ariaDescribedBy}
        aria-controls={ariaControls}
        aria-invalid={invalid || undefined}
        aria-expanded={popdownOpen}
        spellCheck={false}
        autoComplete="off"
        autoCorrect="off"
        autoCapitalize="off"
        position="relative"
        zIndex={1}
        display="block"
        width="full"
        height="full"
        pl="3"
        pr="9"
        py="0"
        m="0"
        boxSizing="border-box"
        bg="transparent"
        color="transparent"
        border="none"
        outline="none"
        style={{
          caretColor: "var(--chakra-colors-fg)",
          WebkitTextFillColor: "transparent",
        }}
        _selection={{
          bg: "blue.emphasized/30",
        }}
        {...SHARED_TEXT_METRICS}
      />
      <chakra.button
        type="button"
        tabIndex={-1}
        aria-label={
          popdownOpen ? m.cron_builder_hide_aria() : m.cron_builder_show_aria()
        }
        aria-expanded={popdownOpen}
        onMouseDown={(e) => e.preventDefault()}
        onClick={(e) => {
          e.stopPropagation();
          onTogglePopdown();
        }}
        position="absolute"
        right="1"
        top="50%"
        transform="translateY(-50%)"
        zIndex={2}
        display="inline-flex"
        alignItems="center"
        justifyContent="center"
        boxSize="7"
        borderRadius="sm"
        color="fg.muted"
        bg="transparent"
        cursor="pointer"
        _hover={{ bg: "bg.muted", color: "fg" }}
      >
        {popdownOpen ? <FiChevronUp size={15} /> : <FiChevronDown size={15} />}
      </chakra.button>
    </Box>
  );
};

export const getCronFieldHint = (
  parseResult: CronParseResult,
  activeTokenIndex: number,
  hoveredIndex: number | null,
): string | undefined => {
  const legendEntries = buildLegendEntries(parseResult);
  let hintEntry: LegendEntry | undefined;
  if (hoveredIndex !== null && legendEntries[hoveredIndex]) {
    hintEntry = legendEntries[hoveredIndex];
  } else if (activeTokenIndex !== -1) {
    hintEntry = legendEntries.find((e) => e.tokenIndex === activeTokenIndex);
  }
  return hintEntry ? FIELD_STYLES[hintEntry.kind].hint?.() : undefined;
};

export const CronFieldLegend: React.FC<CronFieldLegendProps> = ({
  parseResult,
  activeTokenIndex,
  hoveredIndex,
  onHoverChange,
  onSelectToken,
}) => {
  const legendEntries = useMemo(
    () => buildLegendEntries(parseResult),
    [parseResult],
  );

  return (
    <Flex gap={1.5} mt={1.5} px={0.5} align="center" flexWrap="wrap">
      {legendEntries.map((entry, idx) => {
        const style = FIELD_STYLES[entry.kind];
        const hasError = Boolean(entry.token?.error);
        const isActive =
          entry.tokenIndex === activeTokenIndex || hoveredIndex === idx;
        return (
          <chakra.button
            key={`${entry.kind}-${idx}`}
            type="button"
            tabIndex={-1}
            onMouseEnter={() => onHoverChange(idx)}
            onMouseLeave={() => onHoverChange(null)}
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => onSelectToken(entry.token)}
            display="inline-flex"
            alignItems="center"
            gap="1"
            px="1"
            py="0.5"
            borderRadius="sm"
            borderWidth="1px"
            borderColor={
              hasError
                ? { base: "red.400", _dark: "red.500" }
                : isActive
                  ? style.activeBorder
                  : "transparent"
            }
            bg={
              hasError
                ? { base: "red.50", _dark: "red.950/60" }
                : isActive
                  ? style.activeBg
                  : "transparent"
            }
            color={
              hasError
                ? { base: "red.700", _dark: "red.300" }
                : isActive
                  ? style.color
                  : "fg.muted"
            }
            fontSize="2xs"
            fontWeight={isActive || hasError ? "semibold" : "medium"}
            lineHeight="1.3"
            cursor="pointer"
            transition="colors 120ms ease"
            _hover={{
              bg: hasError
                ? { base: "red.100", _dark: "red.900/60" }
                : style.activeBg,
              color: hasError
                ? { base: "red.800", _dark: "red.200" }
                : style.color,
            }}
          >
            <Box
              as="span"
              boxSize="6px"
              borderRadius="full"
              flexShrink={0}
              bg={
                hasError
                  ? { base: "red.600", _dark: "red.400" }
                  : style.dotBg
              }
            />
            {style.label()}
          </chakra.button>
        );
      })}
    </Flex>
  );
};
