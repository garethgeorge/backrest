import { Box, chakra, Flex, Text } from "@chakra-ui/react";
import React, { useMemo, useState } from "react";
import { FiChevronDown, FiChevronUp } from "react-icons/fi";
import type {
  CronFieldKind,
  CronFieldToken,
  CronParseResult,
  CronSubtokenKind,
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
  onInputBlur: (e: React.FocusEvent<HTMLInputElement>) => void;
  onInputClick: () => void;
  onInputKeyDown: (e: React.KeyboardEvent<HTMLInputElement>) => void;
  placeholder?: string;
  invalid?: boolean;
  "aria-label"?: string;
}

export interface CronFieldLegendProps {
  parseResult: CronParseResult;
  activeTokenIndex: number;
  hoveredIndex: number | null;
  onHoverChange: (index: number | null) => void;
  onSelectToken: (token?: CronFieldToken) => void;
}

interface FieldVisualStyle {
  color: { base: string; _dark: string };
  dotBg: { base: string; _dark: string };
  activeBorder: { base: string; _dark: string };
  activeBg: { base: string; _dark: string };
  label: () => string;
  hint?: () => string;
}

const FIELD_STYLES: Record<CronFieldKind, FieldVisualStyle> = {
  second: {
    color: { base: "cyan.700", _dark: "cyan.300" },
    dotBg: { base: "cyan.600", _dark: "cyan.300" },
    activeBorder: { base: "cyan.400", _dark: "cyan.500" },
    activeBg: { base: "cyan.50", _dark: "cyan.950/60" },
    label: () => m.cron_field_second(),
    hint: () => m.cron_hint_second(),
  },
  minute: {
    color: { base: "blue.700", _dark: "blue.300" },
    dotBg: { base: "blue.600", _dark: "blue.300" },
    activeBorder: { base: "blue.400", _dark: "blue.500" },
    activeBg: { base: "blue.50", _dark: "blue.950/60" },
    label: () => m.cron_field_minute(),
    hint: () => m.cron_hint_minute(),
  },
  hour: {
    color: { base: "purple.700", _dark: "purple.300" },
    dotBg: { base: "purple.600", _dark: "purple.300" },
    activeBorder: { base: "purple.400", _dark: "purple.500" },
    activeBg: { base: "purple.50", _dark: "purple.950/60" },
    label: () => m.cron_field_hour(),
    hint: () => m.cron_hint_hour(),
  },
  dom: {
    color: { base: "teal.700", _dark: "teal.300" },
    dotBg: { base: "teal.600", _dark: "teal.300" },
    activeBorder: { base: "teal.400", _dark: "teal.500" },
    activeBg: { base: "teal.50", _dark: "teal.950/60" },
    label: () => m.cron_field_dom(),
    hint: () => m.cron_hint_dom(),
  },
  month: {
    color: { base: "orange.700", _dark: "orange.300" },
    dotBg: { base: "orange.600", _dark: "orange.300" },
    activeBorder: { base: "orange.400", _dark: "orange.500" },
    activeBg: { base: "orange.50", _dark: "orange.950/60" },
    label: () => m.cron_field_month(),
    hint: () => m.cron_hint_month(),
  },
  dow: {
    color: { base: "pink.700", _dark: "pink.300" },
    dotBg: { base: "pink.600", _dark: "pink.300" },
    activeBorder: { base: "pink.400", _dark: "pink.500" },
    activeBg: { base: "pink.50", _dark: "pink.950/60" },
    label: () => m.cron_field_dow(),
    hint: () => m.cron_hint_dow(),
  },
  year: {
    color: { base: "cyan.700", _dark: "cyan.300" },
    dotBg: { base: "cyan.600", _dark: "cyan.300" },
    activeBorder: { base: "cyan.400", _dark: "cyan.500" },
    activeBg: { base: "cyan.50", _dark: "cyan.950/60" },
    label: () => m.cron_field_year(),
    hint: () => m.cron_hint_year(),
  },
  alias: {
    color: { base: "green.700", _dark: "green.300" },
    dotBg: { base: "green.600", _dark: "green.300" },
    activeBorder: { base: "green.400", _dark: "green.500" },
    activeBg: { base: "green.50", _dark: "green.950/60" },
    label: () => m.cron_field_alias(),
    hint: () => m.cron_hint_alias(),
  },
  extra: {
    color: { base: "red.700", _dark: "red.300" },
    dotBg: { base: "red.600", _dark: "red.300" },
    activeBorder: { base: "red.400", _dark: "red.500" },
    activeBg: { base: "red.50", _dark: "red.950/60" },
    label: () => m.cron_field_extra(),
  },
};

const SHARED_TEXT_METRICS = {
  fontFamily: "mono",
  fontSize: "sm",
  fontWeight: "medium",
  lineHeight: "34px",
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
  const baseFields: CronFieldKind[] =
    fieldCount === 7
      ? ["second", "minute", "hour", "dom", "month", "dow", "year"]
      : fieldCount === 6
        ? ["minute", "hour", "dom", "month", "dow", "year"]
        : ["minute", "hour", "dom", "month", "dow"];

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
    case "modifier":
      return { color: baseColor, fontWeight: "bold" as const };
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
}) => {
  const [scrollLeft, setScrollLeft] = useState(0);

  const syncCaret = () => {
    const el = inputRef.current;
    if (!el) return;
    onCaretChange(el.selectionStart);
  };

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
    <Box position="relative" width="full" height="full">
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
        <Box
          height="full"
          {...SHARED_TEXT_METRICS}
          transform={
            scrollLeft > 0 ? `translateX(-${scrollLeft}px)` : undefined
          }
        >
          {backdropNodes}
        </Box>
      </Box>
      <chakra.input
        ref={inputRef}
        type="text"
        value={value}
        onChange={(e) => {
          onChange(e.target.value);
          onCaretChange(e.target.selectionStart);
        }}
        onFocus={onInputFocus}
        onBlur={onInputBlur}
        onClick={onInputClick}
        onKeyDown={onInputKeyDown}
        onKeyUp={syncCaret}
        onSelect={syncCaret}
        onScroll={(e) => setScrollLeft(e.currentTarget.scrollLeft)}
        aria-label={ariaLabel}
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
