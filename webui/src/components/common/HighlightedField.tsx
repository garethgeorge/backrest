import React, {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  Box,
  Input,
  Text,
  Textarea,
  createListCollection,
  mergeRefs,
  type BoxProps,
  type InputProps,
  type TextareaProps,
} from "@chakra-ui/react";
import {
  ComboboxContent,
  ComboboxControl,
  ComboboxInput,
  ComboboxItem,
  ComboboxRoot,
} from "../ui/combobox";
import {
  resolveAutocompleteProvider,
  type AutocompleteItem,
  type HighlightedInputAutocomplete,
} from "../../lib/autocompleteProviders";
import {
  TOKEN_STYLES,
  tokenize,
  type HighlightMode,
  type HighlightToken,
} from "../../lib/highlightGrammars";
import { debounce } from "../../lib/util";

export type { HighlightMode, HighlightToken };

type HighlightInputSize = "xs" | "sm" | "md" | "lg";
type HighlightTextareaSize = "sm" | "md";

const INPUT_METRICS: Record<
  HighlightInputSize,
  { height: string; px: string; textStyle: string }
> = {
  xs: { height: "sizes.8", px: "2", textStyle: "xs" },
  sm: { height: "sizes.9", px: "2.5", textStyle: "sm" },
  md: { height: "sizes.10", px: "3", textStyle: "sm" },
  lg: { height: "sizes.11", px: "4", textStyle: "md" },
};

const TEXTAREA_METRICS: Record<
  HighlightTextareaSize,
  { px: string; py: string; lh: string; textStyle: string }
> = {
  sm: { px: "0.625rem", py: "0.5rem", lh: "1.25rem", textStyle: "sm" },
  md: { px: "0.75rem", py: "0.5rem", lh: "1.25rem", textStyle: "sm" },
};

const GROUP_LAYOUT_KEYS = new Set([
  "w",
  "width",
  "flex",
  "minW",
  "maxW",
  "style",
  "className",
  "data-group-item",
  "data-first",
  "data-last",
  "data-between",
]);

function splitGroupLayoutProps(props: Record<string, any>): {
  rootProps: BoxProps;
  controlProps: Record<string, any>;
} {
  const rootProps: Record<string, any> = {};
  const controlProps: Record<string, any> = {};
  for (const [k, v] of Object.entries(props)) {
    if (GROUP_LAYOUT_KEYS.has(k)) {
      rootProps[k] = v;
    } else {
      controlProps[k] = v;
    }
  }
  return { rootProps: rootProps as BoxProps, controlProps };
}

/** Pure React renderer for semantic HighlightTokens (no dangerouslySetInnerHTML). */
function renderTokens(tokens: readonly HighlightToken[]): React.ReactNode {
  return tokens.map((tok, i) =>
    tok.kind === "plain" ? (
      tok.text
    ) : (
      <Box as="span" key={i} {...TOKEN_STYLES[tok.kind]}>
        {tok.text}
      </Box>
    ),
  );
}

function controlHighlightStyle(
  textStyle: string,
  active: boolean,
  hasHighlight: boolean,
  isMultiline: boolean,
): Record<string, unknown> {
  const sharedTypography = {
    fontFamily: "mono",
    textStyle,
    fontWeight: "normal",
    fontStyle: "normal",
    letterSpacing: "normal",
    fontVariantLigatures: "none",
    fontFeatureSettings: "normal",
    tabSize: 4,
  } as const;
  return {
    position: "relative",
    zIndex: 1,
    ...(isMultiline
      ? {
          gridArea: "1 / 1",
          h: "100%",
          minH: 0,
          resize: "none",
          overflowY: "auto",
        }
      : {}),
    ...(active
      ? {
          ...sharedTypography,
          bg: "transparent",
          color: "transparent",
          WebkitTextFillColor: "transparent",
          caretColor: "fg",
          "&::selection": {
            bg: { _light: "blue.500/25", _dark: "blue.400/35" },
            color: "transparent",
            WebkitTextFillColor: "transparent",
          },
          "&:is(:autofill, :-webkit-autofill)": {
            color: "fg",
            WebkitTextFillColor: "var(--chakra-colors-fg)",
          },
        }
      : hasHighlight
        ? { fontFamily: "mono" }
        : {}),
  };
}

function useHighlightSync(
  controlRef: React.RefObject<HTMLInputElement | HTMLTextAreaElement | null>,
  contentRef: React.RefObject<HTMLElement | null>,
  active: boolean,
  value: string,
) {
  const rafRef = useRef<number | null>(null);
  const lastScrollRef = useRef({ x: 0, y: 0 });

  const syncScroll = useCallback(() => {
    const el = controlRef.current;
    const content = contentRef.current;
    if (!el || !content) return;
    const x = el.scrollLeft;
    const y = el.scrollTop;
    if (x === lastScrollRef.current.x && y === lastScrollRef.current.y) return;
    lastScrollRef.current = { x, y };
    content.style.transform = `translate3d(${-x}px, ${-y}px, 0)`;
  }, [controlRef, contentRef]);

  const scheduleSync = useCallback(() => {
    if (rafRef.current != null) cancelAnimationFrame(rafRef.current);
    rafRef.current = requestAnimationFrame(() => {
      rafRef.current = null;
      syncScroll();
    });
  }, [syncScroll]);

  useLayoutEffect(() => {
    if (active) syncScroll();
  }, [active, value, syncScroll]);

  useEffect(() => {
    const el = controlRef.current;
    if (!el || !active) return;
    const onPointerMove = (e: Event) => {
      if ((e as PointerEvent).buttons !== 0) syncScroll();
    };
    el.addEventListener("scroll", syncScroll, { passive: true });
    el.addEventListener("keydown", scheduleSync, { passive: true });
    el.addEventListener("keyup", syncScroll, { passive: true });
    el.addEventListener("select", syncScroll, { passive: true });
    el.addEventListener("pointermove", onPointerMove, { passive: true });
    el.addEventListener("blur", scheduleSync, { passive: true });
    return () => {
      if (rafRef.current != null) cancelAnimationFrame(rafRef.current);
      el.removeEventListener("scroll", syncScroll);
      el.removeEventListener("keydown", scheduleSync);
      el.removeEventListener("keyup", syncScroll);
      el.removeEventListener("select", syncScroll);
      el.removeEventListener("pointermove", onPointerMove);
      el.removeEventListener("blur", scheduleSync);
    };
  }, [active, controlRef, syncScroll, scheduleSync]);
}

/**
 * Stacking wrapper keeping the real native control at slot 0 (zIndex 1) and
 * the syntax-highlighted backdrop at slot 1 (zIndex 0) so toggling active
 * state never remounts the control and CSS sibling selectors (`:disabled ~ &`,
 * `:-webkit-autofill ~ &`) work natively.
 */
const HighlightOverlay: React.FC<{
  mode: "singleline" | "multiline";
  value: string;
  highlight: HighlightMode;
  highlightSecrets?: boolean;
  masked?: boolean;
  inCombobox?: boolean;
  size: HighlightInputSize;
  ps?: BoxProps["ps"];
  pe?: BoxProps["pe"];
  minRows?: number;
  maxRows?: number;
  rootProps?: BoxProps;
  controlRef: React.RefObject<HTMLInputElement | HTMLTextAreaElement | null>;
  children: React.ReactNode;
}> = ({
  mode,
  value,
  highlight,
  highlightSecrets,
  masked = false,
  inCombobox = false,
  size,
  ps,
  pe,
  minRows = 3,
  maxRows = 14,
  rootProps,
  controlRef,
  children,
}) => {
  const active = value.length > 0 && !masked;
  const rootRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLElement>(null);

  useHighlightSync(controlRef, contentRef, active, value);

  const tokens = useMemo(
    () => (active ? tokenize(value, highlight, { secrets: highlightSecrets }) : null),
    [active, value, highlight, highlightSecrets],
  );

  const updateScrollbarVar = useCallback(() => {
    const el = controlRef.current;
    const root = rootRef.current;
    if (!el || !root) return;
    const sbW = Math.max(0, el.offsetWidth - el.clientWidth - 2);
    root.style.setProperty("--hl-sb-w", `${sbW}px`);
  }, [controlRef]);

  useEffect(() => {
    if (mode !== "multiline" || typeof ResizeObserver === "undefined") return;
    const el = controlRef.current;
    if (!el) return;
    updateScrollbarVar();
    const ro = new ResizeObserver(updateScrollbarVar);
    ro.observe(el);
    return () => ro.disconnect();
  }, [mode, controlRef, updateScrollbarVar]);

  useLayoutEffect(() => {
    if (mode === "multiline") updateScrollbarVar();
  }, [mode, value, updateScrollbarVar]);

  const inputMetrics = INPUT_METRICS[size];
  const textareaMetrics = TEXTAREA_METRICS[size === "sm" ? "sm" : "md"];
  const textStyle =
    mode === "multiline" ? textareaMetrics.textStyle : inputMetrics.textStyle;

  const sharedTypography = {
    fontFamily: "mono",
    textStyle,
    fontWeight: "normal",
    fontStyle: "normal",
    letterSpacing: "normal",
    fontVariantLigatures: "none",
    fontFeatureSettings: "normal",
    tabSize: 4,
  } as const;

  const defaultPs = inCombobox
    ? "var(--combobox-input-padding-x)"
    : inputMetrics.px;
  const defaultPe = inCombobox
    ? "var(--combobox-input-padding-end)"
    : inputMetrics.px;

  return (
    <Box
      ref={rootRef}
      position="relative"
      isolation="isolate"
      display={mode === "multiline" ? "grid" : "block"}
      w="full"
      borderRadius="l2"
      css={
        mode === "singleline" && !inCombobox
          ? { "--input-height": `{${inputMetrics.height}}` }
          : undefined
      }
      {...rootProps}
    >
      {children}

      {active && tokens &&
        (mode === "singleline" ? (
          <Box
            aria-hidden="true"
            data-highlight-backdrop=""
            position="absolute"
            inset={0}
            zIndex={0}
            pointerEvents="none"
            display="flex"
            alignItems="center"
            borderWidth="1px"
            borderColor="transparent"
            ps={ps ?? defaultPs}
            pe={pe ?? defaultPe}
            css={{
              ":is(:disabled, [data-disabled]) ~ &": { opacity: 0.5 },
              ":is(:autofill, :-webkit-autofill) ~ &": { opacity: 0 },
            }}
          >
            <Box w="full" overflow="hidden" whiteSpace="pre" {...sharedTypography}>
              <Box
                as="span"
                ref={contentRef as React.RefObject<HTMLSpanElement>}
                display="inline-block"
                willChange="transform"
              >
                {renderTokens(tokens)}
              </Box>
            </Box>
          </Box>
        ) : (
          <Box
            aria-hidden="true"
            data-highlight-backdrop=""
            position="absolute"
            inset="1px"
            width="calc(100% - 2px - var(--hl-sb-w, 0px))"
            zIndex={0}
            pointerEvents="none"
            overflow="hidden"
            css={{ ":is(:disabled, [data-disabled]) ~ &": { opacity: 0.5 } }}
          >
            <Box
              as="pre"
              ref={contentRef as React.RefObject<HTMLPreElement>}
              m={0}
              px={textareaMetrics.px}
              py={textareaMetrics.py}
              whiteSpace="pre-wrap"
              overflowWrap="break-word"
              willChange="transform"
              {...sharedTypography}
            >
              {renderTokens(tokens)}
              {"\n"}
            </Box>
          </Box>
        ))}

      {mode === "multiline" && (
        <Box
          aria-hidden="true"
          data-replicated-value={`${value}\n`}
          gridArea="1 / 1"
          visibility="hidden"
          pointerEvents="none"
          overflow="hidden"
          minH={`calc(${minRows} * ${textareaMetrics.lh} + 2 * ${textareaMetrics.py} + 2px)`}
          maxH={`calc(${maxRows} * ${textareaMetrics.lh} + 2 * ${textareaMetrics.py} + 2px)`}
          _after={{
            content: "attr(data-replicated-value)",
            display: "block",
            whiteSpace: "pre-wrap",
            overflowWrap: "break-word",
            ...sharedTypography,
            ps: textareaMetrics.px,
            pe: `calc(${textareaMetrics.px} + var(--hl-sb-w, 0px))`,
            py: textareaMetrics.py,
            borderWidth: "1px",
            borderColor: "transparent",
          }}
        />
      )}
    </Box>
  );
};

function useAutocompleteProvider(
  autocomplete: HighlightedInputAutocomplete,
  value: string,
) {
  const provider = useMemo(
    () => resolveAutocompleteProvider(autocomplete),
    [autocomplete],
  );
  const [asyncItems, setAsyncItems] = useState<AutocompleteItem[]>([]);
  const abortRef = useRef<AbortController | null>(null);
  const seqRef = useRef(0);
  // Zag.js fires onOpenChange in the same turn as onInputValueChange before
  // React commits the updated `value` prop; track the latest value in a ref so
  // onOpen doesn't re-fetch with a stale value and supersede the in-flight request.
  const latestValueRef = useRef(value);
  useEffect(() => {
    latestValueRef.current = value;
  }, [value]);

  const runFetch = useCallback(
    (inputValue: string) => {
      if (!provider.fetchItems) return;
      abortRef.current?.abort();
      const ac = new AbortController();
      abortRef.current = ac;
      const reqId = ++seqRef.current;
      provider
        .fetchItems(inputValue, ac.signal)
        .then((items) => {
          if (ac.signal.aborted || reqId !== seqRef.current) return;
          setAsyncItems(items);
        })
        .catch(() => {
          if (!ac.signal.aborted && reqId === seqRef.current) {
            setAsyncItems([]);
          }
        });
    },
    [provider],
  );

  const debounceMs = provider.debounceMs ?? 0;
  const debouncedFetch = useMemo(
    () => debounce((v: string) => runFetch(v), debounceMs),
    [runFetch, debounceMs],
  );

  useEffect(
    () => () => {
      debouncedFetch.cancel();
      abortRef.current?.abort();
    },
    [debouncedFetch],
  );

  const collection = useMemo(() => {
    const items = provider.getItems
      ? provider.getItems(value)
      : asyncItems.filter((item) => item.value.startsWith(value));
    return createListCollection({
      items,
      itemToString: (item) => item.value,
    });
  }, [provider, asyncItems, value]);

  const onInput = useCallback(
    (nextVal: string) => {
      latestValueRef.current = nextVal;
      if (!provider.fetchItems) return;
      if (debounceMs <= 0 || provider.shouldFetchImmediately?.(nextVal)) {
        debouncedFetch.cancel();
        runFetch(nextVal);
      } else {
        debouncedFetch(nextVal);
      }
    },
    [provider, debounceMs, debouncedFetch, runFetch],
  );

  const onOpen = useCallback(() => {
    if (!provider.fetchItems) return;
    debouncedFetch.cancel();
    runFetch(latestValueRef.current);
  }, [provider, debouncedFetch, runFetch]);

  return { collection, onInput, onOpen };
}

export interface InputValidationFeedback {
  severity: "warning" | "error";
  message: string;
}

export type InputValidator = (
  value: string,
) => InputValidationFeedback | null | undefined;

export interface HighlightedInputProps
  extends Omit<InputProps, "size" | "variant"> {
  size?: HighlightInputSize;
  highlight?: HighlightMode;
  highlightSecrets?: boolean;
  autocomplete?: HighlightedInputAutocomplete;
  validate?: InputValidator;
  onValueChange?: (value: string) => void;
}

const ComboboxHighlightedInput = React.forwardRef<
  HTMLInputElement,
  HighlightedInputProps & {
    autocomplete: HighlightedInputAutocomplete;
    strValue: string;
  }
>(function ComboboxHighlightedInput(
  {
    autocomplete,
    highlight,
    highlightSecrets,
    strValue,
    value: _value,
    onValueChange,
    onChange: _onChange,
    size = "md",
    ps,
    pe,
    type,
    disabled,
    placeholder,
    id,
    spellCheck,
    ...rest
  },
  ref,
) {
  const internalRef = useRef<HTMLInputElement>(null);
  const { collection, onInput, onOpen } = useAutocompleteProvider(
    autocomplete,
    strValue,
  );
  const hasContent = collection.items.length > 0;
  const active = Boolean(highlight && strValue.length > 0 && type !== "password");

  const inputEl = (
    <ComboboxInput
      ref={mergeRefs(ref, internalRef)}
      placeholder={placeholder}
      type={type}
      spellCheck={spellCheck ?? false}
      style={{ width: "100%" }}
      {...(highlight
        ? controlHighlightStyle(
            INPUT_METRICS[size].textStyle,
            active,
            type !== "password",
            false,
          )
        : undefined)}
      {...(rest as Record<string, any>)}
    />
  );

  return (
    <ComboboxRoot
      id={id}
      size={size}
      collection={collection}
      disabled={disabled}
      inputValue={strValue}
      onInputValueChange={(e: { inputValue: string }) => {
        onValueChange?.(e.inputValue);
        onInput(e.inputValue);
      }}
      onValueChange={(e: { value: string[] }) => {
        const picked = e.value?.[0];
        if (picked !== undefined) {
          onValueChange?.(picked);
          onInput(picked);
        }
      }}
      onOpenChange={(e: { open: boolean }) => {
        if (e.open) onOpen();
      }}
      allowCustomValue
      inputBehavior="autocomplete"
      // @ts-ignore
      width="full"
    >
      <ComboboxControl hideTrigger>
        {highlight ? (
          <HighlightOverlay
            mode="singleline"
            value={strValue}
            highlight={highlight}
            highlightSecrets={highlightSecrets}
            masked={type === "password"}
            inCombobox
            size={size}
            ps={ps}
            pe={pe}
            controlRef={internalRef}
          >
            {inputEl}
          </HighlightOverlay>
        ) : (
          inputEl
        )}
      </ComboboxControl>
      <ComboboxContent
        zIndex={2000}
        hidden={!hasContent}
        display={hasContent ? undefined : "none"}
      >
        {collection.items.map((item) => (
          <ComboboxItem key={item.value} item={item}>
            {item.label}
          </ComboboxItem>
        ))}
      </ComboboxContent>
    </ComboboxRoot>
  );
});

const PlainHighlightedInput = React.forwardRef<
  HTMLInputElement,
  HighlightedInputProps & { highlight: HighlightMode; strValue: string }
>(function PlainHighlightedInput(
  {
    highlight,
    highlightSecrets,
    strValue,
    value,
    onChange,
    onValueChange,
    size = "md",
    ps,
    pe,
    type,
    spellCheck,
    ...rest
  },
  ref,
) {
  const internalRef = useRef<HTMLInputElement>(null);
  const { rootProps, controlProps } = splitGroupLayoutProps(rest);
  const active = strValue.length > 0 && type !== "password";

  return (
    <HighlightOverlay
      mode="singleline"
      value={strValue}
      highlight={highlight}
      highlightSecrets={highlightSecrets}
      masked={type === "password"}
      size={size}
      ps={ps}
      pe={pe}
      rootProps={rootProps}
      controlRef={internalRef}
    >
      <Input
        ref={mergeRefs(ref, internalRef)}
        size={size}
        ps={ps}
        pe={pe}
        type={type}
        value={value}
        spellCheck={spellCheck ?? false}
        {...controlHighlightStyle(
          INPUT_METRICS[size].textStyle,
          active,
          type !== "password",
          false,
        )}
        {...controlProps}
        onChange={(e) => {
          onChange?.(e);
          onValueChange?.(e.target.value);
        }}
      />
    </HighlightOverlay>
  );
});

/**
 * Drop-in replacement for Chakra <Input> supporting syntax highlighting,
 * InputGroup/PasswordInput padding forwarding, and unified Combobox autocomplete.
 */
export const HighlightedInput = React.forwardRef<
  HTMLInputElement,
  HighlightedInputProps
>(function HighlightedInput(props, ref) {
  const generatedId = useId();
  const { validate, ...inputProps } = props;
  const strValue =
    typeof inputProps.value === "string"
      ? inputProps.value
      : inputProps.value == null
        ? ""
        : String(inputProps.value);

  const feedback = validate?.(strValue) ?? null;
  const feedbackId = feedback ? generatedId : undefined;
  const describedBy =
    [inputProps["aria-describedby"], feedbackId].filter(Boolean).join(" ") ||
    undefined;
  const controlProps: Omit<HighlightedInputProps, "validate"> = feedback
    ? {
        ...inputProps,
        "aria-describedby": describedBy,
        "aria-invalid":
          feedback.severity === "error" ? true : inputProps["aria-invalid"],
      }
    : inputProps;

  let control: React.ReactElement;
  if (controlProps.autocomplete) {
    control = (
      <ComboboxHighlightedInput
        ref={ref}
        {...controlProps}
        autocomplete={controlProps.autocomplete}
        strValue={strValue}
      />
    );
  } else if (!controlProps.highlight) {
    const {
      autocomplete: _ac,
      highlight: _hl,
      highlightSecrets: _hs,
      onValueChange,
      onChange,
      ...rest
    } = controlProps;
    control = (
      <Input
        ref={ref}
        {...rest}
        onChange={(e) => {
          onChange?.(e);
          onValueChange?.(e.target.value);
        }}
      />
    );
  } else {
    control = (
      <PlainHighlightedInput
        ref={ref}
        {...controlProps}
        highlight={controlProps.highlight}
        strValue={strValue}
      />
    );
  }

  if (!validate) {
    return control;
  }

  return (
    <Box width="full">
      {control}
      {feedback && (
        <Text
          id={feedbackId}
          role={feedback.severity === "error" ? "alert" : "status"}
          fontSize="xs"
          color={feedback.severity === "error" ? "fg.error" : "orange.fg"}
          mt={1}
        >
          {feedback.message}
        </Text>
      )}
    </Box>
  );
});

export interface HighlightedTextareaProps
  extends Omit<TextareaProps, "size" | "variant"> {
  size?: HighlightTextareaSize;
  highlight: HighlightMode;
  highlightSecrets?: boolean;
  onValueChange?: (value: string) => void;
  minRows?: number;
  maxRows?: number;
}

/**
 * Drop-in replacement for Chakra <Textarea> with syntax highlighting and
 * CSS Grid ::after auto-grow sizing (no modal scroll-jump on resize).
 */
export const HighlightedTextarea = React.forwardRef<
  HTMLTextAreaElement,
  HighlightedTextareaProps
>(function HighlightedTextarea(
  {
    highlight,
    highlightSecrets,
    onValueChange,
    onChange,
    size = "sm",
    minRows = 3,
    maxRows = 14,
    value,
    spellCheck,
    ...rest
  },
  ref,
) {
  const internalRef = useRef<HTMLTextAreaElement>(null);
  const strValue =
    typeof value === "string" ? value : value == null ? "" : String(value);
  const { rootProps, controlProps } = splitGroupLayoutProps(rest);
  const metrics = TEXTAREA_METRICS[size];

  return (
    <HighlightOverlay
      mode="multiline"
      value={strValue}
      highlight={highlight}
      highlightSecrets={highlightSecrets}
      size={size}
      minRows={minRows}
      maxRows={maxRows}
      rootProps={rootProps}
      controlRef={internalRef}
    >
      <Textarea
        ref={mergeRefs(ref, internalRef)}
        size={size}
        px={metrics.px}
        py={metrics.py}
        value={value}
        spellCheck={spellCheck ?? false}
        {...controlHighlightStyle(metrics.textStyle, strValue.length > 0, true, true)}
        {...controlProps}
        onChange={(e) => {
          onChange?.(e);
          onValueChange?.(e.target.value);
        }}
      />
    </HighlightOverlay>
  );
});

export interface HighlightedCodeProps extends BoxProps {
  code: string;
  language: HighlightMode;
  highlightSecrets?: boolean;
}

/** Read-only flat `<pre><code>` block using the shared semantic token renderer. */
export const HighlightedCode: React.FC<HighlightedCodeProps> = ({
  code,
  language,
  highlightSecrets,
  ...rest
}) => {
  const tokens = useMemo(
    () => tokenize(code, language, { secrets: highlightSecrets }),
    [code, language, highlightSecrets],
  );
  return (
    <Box
      as="pre"
      display="block"
      bg="bg.muted"
      fontFamily="mono"
      overflowX="auto"
      m={0}
      {...rest}
    >
      <Box as="code" whiteSpace="pre">
        {renderTokens(tokens)}
      </Box>
    </Box>
  );
};
