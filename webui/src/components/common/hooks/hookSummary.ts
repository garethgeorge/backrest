import {
  HookTypeDescriptor_TriggerMode,
  type HookTypeDescriptor,
} from "../../../../gen/ts/v1/uiservice_pb";
import { hasUnclosedGoTemplate } from "../../../lib/highlightGrammars";
import { hookEdgeLabel, hookScopeLabel } from "../../../lib/hookLabels";
import { parseSecretRefs } from "../../../lib/secrets";
import * as m from "../../../paraglide/messages";
import type { PillTone } from "../StatusPill";
import type { HookFields, HookPreview, HookTypeDef } from "./types";

export const DEFAULT_NOTIFICATION_TEMPLATE = "{{ .Summary }}";

export function onErrorShortBadge(
  onError?: string,
): { label: string; tone: PillTone } | null {
  if (!onError || onError === "ON_ERROR_IGNORE") return null;
  switch (onError) {
    case "ON_ERROR_FATAL":
      return { label: m.hooks_on_error_short_fatal(), tone: "error" };
    case "ON_ERROR_CANCEL":
      return { label: m.hooks_on_error_short_cancel(), tone: "warn" };
    case "ON_ERROR_RETRY_1MINUTE":
      return { label: m.hooks_on_error_short_retry_1m(), tone: "warn" };
    case "ON_ERROR_RETRY_10MINUTES":
      return { label: m.hooks_on_error_short_retry_10m(), tone: "warn" };
    case "ON_ERROR_RETRY_EXPONENTIAL_BACKOFF":
      return { label: m.hooks_on_error_short_retry_exp(), tone: "warn" };
    default:
      return { label: onError, tone: "warn" };
  }
}

export function summarizeTriggers(
  hook: HookFields,
  desc: HookTypeDescriptor | undefined,
  isBracket: boolean,
): {
  bracket: boolean;
  primaryLabel: string;
  primaryTone: PillTone;
  overflowCount: number;
  overflowTooltip: string;
  hasWarning: boolean;
} {
  const triggers = hook.triggers ?? [];
  if (
    desc?.triggerMode === HookTypeDescriptor_TriggerMode.BRACKET ||
    isBracket
  ) {
    const scope = triggers[0]?.scope || "SCOPE_FLOW";
    return {
      bracket: true,
      primaryLabel: hookScopeLabel(scope),
      primaryTone: "info",
      overflowCount: 0,
      overflowTooltip: "",
      hasWarning: false,
    };
  }

  if (triggers.length === 0) {
    return {
      bracket: false,
      primaryLabel: m.hooks_summary_no_triggers(),
      primaryTone: "warn",
      overflowCount: 0,
      overflowTooltip: "",
      hasWarning: true,
    };
  }

  const pairs: { label: string; missingEdge: boolean }[] = [];
  for (const row of triggers) {
    const scopeLabel = hookScopeLabel(row.scope);
    const edges = row.edges ?? [];
    if (edges.length === 0) {
      pairs.push({
        label: `${scopeLabel} · ${m.hooks_summary_no_edges()}`,
        missingEdge: true,
      });
    } else {
      for (const edge of edges) {
        pairs.push({
          label: m.op_row_hook_scope_edge({
            scope: scopeLabel,
            edge: hookEdgeLabel(edge),
          }),
          missingEdge: false,
        });
      }
    }
  }

  const first = pairs[0];
  return {
    bracket: false,
    primaryLabel: first.label,
    primaryTone: first.missingEdge ? "warn" : "neutral",
    overflowCount: Math.max(0, pairs.length - 1),
    overflowTooltip: pairs.map((p) => p.label).join("\n"),
    hasWarning: pairs.some((p) => p.missingEdge),
  };
}

export function firstMeaningfulLine(script?: string): string {
  if (!script) return "";
  const lines = script
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
  if (lines.length === 0) return "";
  const nonComment = lines.find((l) => !l.startsWith("#"));
  return (nonComment ?? lines[0]).replace(/\s+/g, " ");
}

export function appendFirstSecretRef(
  base: string,
  parsed: ReturnType<typeof parseSecretRefs>,
): string {
  if (parsed.refs.length === 0) return base;
  return base ? `${base} · ${parsed.refs[0].raw}` : parsed.refs[0].raw;
}

export function formatUrlPreview(
  raw: string | undefined,
  opts: {
    includePath?: boolean;
    stripUserInfo?: boolean;
    secretValue?: string;
  } = {},
): HookPreview {
  const trimmed = (raw ?? "").trim();
  const secretParsed =
    opts.secretValue !== undefined ? parseSecretRefs(opts.secretValue) : null;

  if (!trimmed) {
    const refOnly = secretParsed ? appendFirstSecretRef("", secretParsed) : "";
    if (refOnly) {
      return { text: refOnly, mono: true, isEmpty: false };
    }
    return { text: m.hooks_preview_no_url(), mono: true, isEmpty: true };
  }

  const urlParsed = parseSecretRefs(trimmed);
  const refParsed = secretParsed ?? urlParsed;
  if (!secretParsed && urlParsed.isPureReference) {
    return { text: trimmed, mono: true, isEmpty: false };
  }

  let base = trimmed;
  if (opts.stripUserInfo) {
    // Strip userinfo@ so embedded credentials are never echoed in the summary row.
    const match = /^([a-z][a-z0-9+.-]*):\/\/(?:[^@/?#\s]*@)?([^/?#\s]*)/i.exec(
      trimmed,
    );
    if (match) {
      base = match[2] ? `${match[1]}://${match[2]}` : `${match[1]}://`;
    }
  } else {
    try {
      const url = new URL(trimmed);
      const cleanPath =
        opts.includePath && url.pathname && url.pathname !== "/"
          ? url.pathname.replace(/\/+$/, "")
          : "";
      base = `${url.host}${cleanPath}` || trimmed;
    } catch {
      // Keep raw trimmed URL when unparseable (e.g. partial typing).
    }
  }

  return {
    text: appendFirstSecretRef(base, refParsed),
    mono: true,
    isEmpty: false,
  };
}

export function isNonDefaultTimeout(
  value: number | undefined,
  defaultValue: number,
): boolean {
  return value !== undefined && value !== 0 && value !== defaultValue;
}

export function isCustomTemplate(template?: string): boolean {
  const s = (template ?? "").trim();
  return s !== "" && s !== DEFAULT_NOTIFICATION_TEMPLATE;
}

export function hasHookSecretError(
  hook: HookFields,
  def: HookTypeDef | undefined,
): boolean {
  if (!def?.secretFields?.length) return false;
  const action = hook[def.oneofKey] as Record<string, unknown> | undefined;
  return def.secretFields.some((f) => Boolean(parseSecretRefs(action?.[f]).error));
}

export function hasHookOptionsError(
  hook: HookFields,
  def: HookTypeDef | undefined,
): boolean {
  if (!def) return false;
  const action = hook[def.oneofKey] as Record<string, string | undefined> | undefined;
  if (def.templateFields?.some((f) => hasUnclosedGoTemplate(action?.[f]))) {
    return true;
  }
  return def.optionsError?.(hook) ?? false;
}

export function summarizeHookOptions(
  hook: HookFields,
  def: HookTypeDef | undefined,
): string[] {
  if (!def) return [];
  const chips: string[] = [];
  if (def.hasOnErrorOption) {
    const errBadge = onErrorShortBadge(hook.onError);
    if (errBadge) chips.push(errBadge.label);
  }
  if (def.optionsSummary) {
    chips.push(...def.optionsSummary(hook));
  }
  const action = hook[def.oneofKey] as Record<string, string | undefined> | undefined;
  if (def.templateFields?.some((f) => f === "template" && isCustomTemplate(action?.[f]))) {
    chips.push(m.hooks_options_custom_template());
  }
  return chips;
}
