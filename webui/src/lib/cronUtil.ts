import cronstrue from "cronstrue";

export type CronFieldKind = "second" | "minute" | "hour" | "dom" | "month" | "dow" | "year" | "alias" | "extra";
export type CronSubtokenKind = "wildcard" | "number" | "name" | "operator" | "modifier" | "alias" | "invalid";

export interface CronSubtoken {
  kind: CronSubtokenKind;
  raw: string;
  start: number;
  end: number;
}

export interface CronFieldToken {
  field: CronFieldKind;
  raw: string;
  start: number;
  end: number;
  subtokens: CronSubtoken[];
  error?: string;
}

export interface CronParseResult {
  valid: boolean;
  error?: string;
  tokens: CronFieldToken[];
  isAlias: boolean;
  fieldCount: number;
}

export type CronBuilderCadence = "minutes" | "hourly" | "daily" | "weekly" | "monthly" | "custom";

export type CronBuilderState =
  | { cadence: "minutes"; intervalMinutes: number }
  | { cadence: "hourly"; intervalHours: number; minute: number }
  | { cadence: "daily"; hour: number; minute: number }
  | { cadence: "weekly"; days: number[]; hour: number; minute: number }
  | { cadence: "monthly"; mode: "day" | "lastDay"; day: number; hour: number; minute: number }
  | { cadence: "custom" };

const CRON_ALIASES: Record<string, string> = {
  "@hourly": "0 * * * *",
  "@daily": "0 0 * * *",
  "@weekly": "0 0 * * 0",
  "@monthly": "0 0 1 * *",
  "@yearly": "0 0 1 1 *",
  "@annually": "0 0 1 1 *",
};

const MONTH_NAMES: Record<string, number> = {
  jan: 1, january: 1, feb: 2, february: 2, mar: 3, march: 3,
  apr: 4, april: 4, may: 5, jun: 6, june: 6,
  jul: 7, july: 7, aug: 8, august: 8, sep: 9, september: 9,
  oct: 10, october: 10, nov: 11, november: 11, dec: 12, december: 12,
};

const DOW_NAMES: Record<string, number> = {
  sun: 0, sunday: 0, mon: 1, monday: 1, tue: 2, tuesday: 2,
  wed: 3, wednesday: 3, thu: 4, thursday: 4, fri: 5, friday: 5, sat: 6, saturday: 6,
};

const TWO_DIGIT_RE = /^\d{1,2}$/;
const DOW_DIGIT_RE = /^(?:[0-7]|0[0-6])$/;
const YEAR_DIGIT_RE = /^\d{4}$/;
const NTH_WEEKDAY_RE = /^[1-5]$/;
const DIGITS_RE = /^\d+$/;
const MOD_SUFFIX_RE = /^([A-Za-z0-9]+)([WL])$/i;
const HASH_RE = /^([A-Za-z0-9]+)#(\d+)$/;
const RANGE_STEP_RE = /^(\*|[A-Za-z0-9]+)(?:-([A-Za-z0-9]+))?(?:\/([A-Za-z0-9]+))?$/;

interface FieldSpec {
  label: string;
  min: number;
  max: number;
  maxStep: number;
  digitRe: RegExp;
  names?: Record<string, number>;
  allowBareL?: boolean;
  allowSuffixL?: boolean;
  allowW?: boolean;
  allowHash?: boolean;
  allowQuestion?: boolean;
}

const FIELD_SPECS: Record<Exclude<CronFieldKind, "alias" | "extra">, FieldSpec> = {
  second: { label: "second", min: 0, max: 59, maxStep: 59, digitRe: TWO_DIGIT_RE },
  minute: { label: "minute", min: 0, max: 59, maxStep: 59, digitRe: TWO_DIGIT_RE },
  hour: { label: "hour", min: 0, max: 23, maxStep: 23, digitRe: TWO_DIGIT_RE },
  dom: { label: "day-of-month", min: 1, max: 31, maxStep: 31, digitRe: TWO_DIGIT_RE, allowBareL: true, allowW: true, allowQuestion: true },
  month: { label: "month", min: 1, max: 12, maxStep: 12, digitRe: TWO_DIGIT_RE, names: MONTH_NAMES },
  dow: { label: "day-of-week", min: 0, max: 7, maxStep: 6, digitRe: DOW_DIGIT_RE, names: DOW_NAMES, allowSuffixL: true, allowHash: true, allowQuestion: true },
  year: { label: "year", min: 1970, max: 2099, maxStep: 2099, digitRe: YEAR_DIGIT_RE },
};

const FIELD_ORDERS: Record<number, Exclude<CronFieldKind, "alias" | "extra">[]> = {
  6: ["minute", "hour", "dom", "month", "dow", "year"],
  7: ["second", "minute", "hour", "dom", "month", "dow", "year"],
};
const DEFAULT_ORDER: Exclude<CronFieldKind, "alias" | "extra">[] = ["minute", "hour", "dom", "month", "dow"];

export const getCronFieldOrder = (fieldCount: number): Exclude<CronFieldKind, "alias" | "extra">[] =>
  FIELD_ORDERS[fieldCount] ?? DEFAULT_ORDER;

const pushSub = (out: CronSubtoken[], kind: CronSubtokenKind, raw: string, start: number) => {
  if (raw) out.push({ kind, raw, start, end: start + raw.length });
};

const parseAtom = (raw: string, spec: FieldSpec): { value: number; kind: "number" | "name" } | null => {
  if (DIGITS_RE.test(raw)) {
    if (!spec.digitRe.test(raw)) return null;
    const n = Number(raw);
    return n >= spec.min && n <= spec.max ? { value: n, kind: "number" } : null;
  }
  const named = spec.names?.[raw.toLowerCase()];
  return named !== undefined ? { value: named, kind: "name" } : null;
};

// Shared range parser; treats Sunday (0) as 7 when it ends a DOW range (e.g. MON-SUN).
const parseRange = (aRaw: string, bRaw: string, spec: FieldSpec) => {
  const a = parseAtom(aRaw, spec);
  const b = parseAtom(bRaw, spec);
  if (!a || !b) return null;
  const end = spec.allowHash && b.value === 0 && a.value > 0 ? 7 : b.value;
  return { a, b, end, validOrder: a.value <= end };
};

const parseSegment = (seg: string, offset: number, spec: FieldSpec, out: CronSubtoken[]): string | undefined => {
  const fail = (msg: string): string => {
    pushSub(out, "invalid", seg, offset);
    return msg;
  };
  if (!seg) return fail(`Empty value in ${spec.label}`);
  if (seg === "*") {
    pushSub(out, "wildcard", seg, offset);
    return undefined;
  }
  if (seg === "?") {
    if (!spec.allowQuestion) return fail(`"?" is not allowed in ${spec.label}`);
    pushSub(out, "wildcard", seg, offset);
    return undefined;
  }
  const upper = seg.toUpperCase();
  if (upper === "L" || upper === "LW") {
    const ok = upper === "L" ? spec.allowBareL : spec.allowW;
    if (!ok) return fail(`"${upper}" is not allowed in ${spec.label}`);
    pushSub(out, "modifier", seg, offset);
    return undefined;
  }

  if (spec.allowW || spec.allowSuffixL) {
    const modMatch = MOD_SUFFIX_RE.exec(seg);
    if (modMatch) {
      const [, head, mod] = modMatch;
      const isW = mod.toUpperCase() === "W";
      const atom = isW
        ? spec.allowW && DIGITS_RE.test(head) ? parseAtom(head, spec) : null
        : spec.allowSuffixL ? parseAtom(head, spec) : null;
      if (!atom) {
        return fail(`Invalid modifier in "${seg}" (${spec.label} allows ${spec.min}-${spec.max})`);
      }
      pushSub(out, atom.kind, head, offset);
      pushSub(out, "modifier", mod, offset + head.length);
      return undefined;
    }
  }

  const hashMatch = HASH_RE.exec(seg);
  if (hashMatch) {
    const [, head, tail] = hashMatch;
    const atom = spec.allowHash ? parseAtom(head, spec) : null;
    if (!spec.allowHash || !atom) return fail(`Invalid weekday "${head}" in "${seg}"`);
    if (!NTH_WEEKDAY_RE.test(tail)) {
      pushSub(out, atom.kind, head, offset);
      pushSub(out, "modifier", "#", offset + head.length);
      pushSub(out, "invalid", tail, offset + head.length + 1);
      return `Invalid nth weekday "${tail}" (must be 1-5)`;
    }
    pushSub(out, atom.kind, head, offset);
    pushSub(out, "modifier", "#", offset + head.length);
    pushSub(out, "number", tail, offset + head.length + 1);
    return undefined;
  }

  const rsMatch = RANGE_STEP_RE.exec(seg);
  if (!rsMatch) return fail(`Invalid value "${seg}" (${spec.label} allows ${spec.min}-${spec.max})`);
  const [, startRaw, endRaw, stepRaw] = rsMatch;
  if (stepRaw !== undefined) {
    const step = Number(stepRaw);
    const maxStepDigits = Math.max(2, String(spec.maxStep).length);
    if (
      !DIGITS_RE.test(stepRaw) ||
      stepRaw.length > maxStepDigits ||
      step < 1 ||
      step > spec.maxStep
    ) {
      return fail(`Invalid step "${stepRaw}" (must be 1-${spec.maxStep})`);
    }
  }

  const subs: CronSubtoken[] = [];
  if (startRaw === "*") {
    if (endRaw !== undefined) return fail(`Invalid range "${startRaw}-${endRaw}"`);
    pushSub(subs, "wildcard", "*", offset);
  } else if (endRaw !== undefined) {
    const r = parseRange(startRaw, endRaw, spec);
    if (!r) return fail(`Invalid range "${startRaw}-${endRaw}" (${spec.label} allows ${spec.min}-${spec.max})`);
    if (!r.validOrder) return fail(`Invalid range "${startRaw}-${endRaw}" (start exceeds end)`);
    pushSub(subs, r.a.kind, startRaw, offset);
    pushSub(subs, "operator", "-", offset + startRaw.length);
    pushSub(subs, r.b.kind, endRaw, offset + startRaw.length + 1);
  } else {
    const atom = parseAtom(startRaw, spec);
    if (!atom) return fail(`Invalid value "${startRaw}" (${spec.label} allows ${spec.min}-${spec.max})`);
    pushSub(subs, atom.kind, startRaw, offset);
  }

  out.push(...subs);
  if (stepRaw !== undefined) {
    const stepPos = offset + seg.length - stepRaw.length - 1;
    pushSub(out, "operator", "/", stepPos);
    pushSub(out, "number", stepRaw, stepPos + 1);
  }
  return undefined;
};

const invalidToken = (field: CronFieldKind, raw: string, start: number, error: string): CronFieldToken => ({
  field,
  raw,
  start,
  end: start + raw.length,
  subtokens: [{ kind: "invalid", raw, start, end: start + raw.length }],
  error,
});

export const tokenizeCron = (expr: string): CronParseResult => {
  const rawTokens = Array.from(expr.matchAll(/\S+/g), (m) => ({ raw: m[0], start: m.index! }));
  if (rawTokens.length === 0) {
    return { valid: false, error: "Cron expression is required", tokens: [], isAlias: false, fieldCount: 0 };
  }

  if (rawTokens[0].raw.startsWith("@")) {
    const [first, ...rest] = rawTokens;
    const known = first.raw in CRON_ALIASES;
    const tokens: CronFieldToken[] = [
      known
        ? {
            field: "alias",
            raw: first.raw,
            start: first.start,
            end: first.start + first.raw.length,
            subtokens: [{ kind: "alias", raw: first.raw, start: first.start, end: first.start + first.raw.length }],
          }
        : invalidToken("alias", first.raw, first.start, `Unsupported alias "${first.raw}"`),
      ...rest.map((t) => invalidToken("extra", t.raw, t.start, `Unexpected extra token "${t.raw}" after alias`)),
    ];
    const error = tokens.find((t) => t.error)?.error;
    return { valid: !error, error, tokens, isAlias: true, fieldCount: rawTokens.length };
  }

  const order = getCronFieldOrder(rawTokens.length);
  const tokens: CronFieldToken[] = rawTokens.map((t, idx) => {
    const field = order[idx];
    if (!field) {
      return invalidToken("extra", t.raw, t.start, `Unexpected extra field "${t.raw}" (expected 5, 6, or 7 fields)`);
    }
    const subtokens: CronSubtoken[] = [];
    let error: string | undefined;
    let pos = t.start;
    t.raw.split(",").forEach((part, partIdx) => {
      if (partIdx > 0) {
        pushSub(subtokens, "operator", ",", pos);
        pos += 1;
      }
      const segErr = parseSegment(part, pos, FIELD_SPECS[field], subtokens);
      if (segErr && !error) error = segErr;
      pos += part.length;
    });
    return { field, raw: t.raw, start: t.start, end: t.start + t.raw.length, subtokens, error };
  });

  const error =
    tokens.find((t) => t.error)?.error ??
    (rawTokens.length < 5 ? `Expected 5, 6, or 7 fields (got ${rawTokens.length})` : undefined);
  return { valid: !error, error, tokens, isAlias: false, fieldCount: rawTokens.length };
};

export const describeCron = (expr: string, parsed?: CronParseResult): string | null => {
  const res = parsed ?? tokenizeCron(expr);
  if (!res.valid) return null;
  const trimmed = expr.trim();
  const normalized = res.isAlias
    ? CRON_ALIASES[trimmed]
    : res.fieldCount === 6
      ? `0 ${trimmed}`
      : trimmed;
  try {
    return cronstrue.toString(normalized, { throwExceptionOnParseError: true });
  } catch {
    return null;
  }
};

const fieldMatchesMultiple = (raw: string, spec: FieldSpec): boolean => {
  const seen = new Set<number>();
  for (const part of raw.split(",")) {
    const [body, stepRaw] = part.split("/");
    const step = stepRaw ? Number(stepRaw) : 1;
    if (body === "*" || body === "?") {
      for (let v = spec.min; v <= spec.max; v += step) {
        seen.add(v);
        if (seen.size > 1) return true;
      }
      continue;
    }
    const dash = body.indexOf("-");
    if (dash !== -1) {
      const r = parseRange(body.slice(0, dash), body.slice(dash + 1), spec);
      if (!r) continue;
      for (let v = r.a.value; v <= r.end; v += step) {
        seen.add(v);
        if (seen.size > 1) return true;
      }
      continue;
    }
    const atom = parseAtom(body, spec);
    if (!atom) continue;
    const stop = stepRaw ? spec.max : atom.value;
    for (let v = atom.value; v <= stop; v += step) {
      seen.add(v);
      if (seen.size > 1) return true;
    }
  }
  return seen.size > 1;
};

export const isSubHourlyCron = (expr: string | undefined): boolean => {
  if (!expr?.trim()) return false;
  const res = tokenizeCron(expr);
  if (!res.valid || res.isAlias) return false;
  const minute = res.tokens.find((t) => t.field === "minute");
  if (minute && fieldMatchesMultiple(minute.raw, FIELD_SPECS.minute)) return true;
  const second = res.fieldCount === 7 ? res.tokens.find((t) => t.field === "second") : undefined;
  return Boolean(second && fieldMatchesMultiple(second.raw, FIELD_SPECS.second));
};

const parseDowSet = (raw: string): number[] | null => {
  const days = new Set<number>();
  for (const part of raw.split(",")) {
    const dash = part.indexOf("-");
    if (dash !== -1) {
      const r = parseRange(part.slice(0, dash), part.slice(dash + 1), FIELD_SPECS.dow);
      if (!r || !r.validOrder) return null;
      // hashicorp/cronexpr@v1.1.3 rewrites directive.last == 0 to 6, silently dropping Sunday.
      if (r.b.value === 0 || r.b.value === 7) return null;
      for (let d = r.a.value; d <= r.end; d++) days.add(d % 7);
    } else {
      const atom = parseAtom(part, FIELD_SPECS.dow);
      if (!atom) return null;
      days.add(atom.value % 7);
    }
  }
  return days.size > 0 ? Array.from(days).sort((a, b) => a - b) : null;
};

export const parseCronToBuilderState = (expr: string): CronBuilderState => {
  const res = tokenizeCron(expr);
  if (!res.valid) return { cadence: "custom" };
  let fields = res.tokens.map((t) => t.raw);
  if (res.isAlias) {
    const key = fields[0];
    if (key === "@yearly" || key === "@annually") return { cadence: "custom" };
    fields = CRON_ALIASES[key].split(" ");
  }
  if (fields.length !== 5 || fields[3] !== "*") return { cadence: "custom" };
  const [min, hour, dom, , dow] = fields;

  if (hour === "*" && dom === "*" && dow === "*") {
    if (min === "*") return { cadence: "minutes", intervalMinutes: 1 };
    const m = /^(?:\*|0)\/(\d+)$/.exec(min);
    if (m && Number(m[1]) >= 1 && Number(m[1]) <= 59) return { cadence: "minutes", intervalMinutes: Number(m[1]) };
  }
  if (DIGITS_RE.test(min) && dom === "*" && dow === "*") {
    const minute = Number(min);
    if (hour === "*") return { cadence: "hourly", intervalHours: 1, minute };
    const h = /^(?:\*|0)\/(\d+)$/.exec(hour);
    if (h && Number(h[1]) >= 1 && Number(h[1]) <= 23) return { cadence: "hourly", intervalHours: Number(h[1]), minute };
  }
  if (DIGITS_RE.test(min) && DIGITS_RE.test(hour)) {
    const [minute, hr] = [Number(min), Number(hour)];
    if (dom === "*" && dow === "*") return { cadence: "daily", hour: hr, minute };
    if (dom === "*") {
      const days = parseDowSet(dow);
      if (days) return { cadence: "weekly", days, hour: hr, minute };
    }
    if (dow === "*" && dom.toUpperCase() === "L") return { cadence: "monthly", mode: "lastDay", day: 1, hour: hr, minute };
    if (dow === "*" && DIGITS_RE.test(dom)) return { cadence: "monthly", mode: "day", day: Number(dom), hour: hr, minute };
  }
  return { cadence: "custom" };
};

export const switchBuilderCadence = (
  prev: CronBuilderState,
  cadence: string,
): Exclude<CronBuilderState, { cadence: "custom" }> | null => {
  const hour =
    prev.cadence === "daily" || prev.cadence === "weekly" || prev.cadence === "monthly"
      ? prev.hour
      : 2;
  const minute =
    prev.cadence === "hourly" ||
    prev.cadence === "daily" ||
    prev.cadence === "weekly" ||
    prev.cadence === "monthly"
      ? prev.minute
      : 0;

  switch (cadence) {
    case "minutes":
      return {
        cadence: "minutes",
        intervalMinutes: prev.cadence === "minutes" ? prev.intervalMinutes : 15,
      };
    case "hourly":
      return {
        cadence: "hourly",
        intervalHours: prev.cadence === "hourly" ? prev.intervalHours : 1,
        minute,
      };
    case "daily":
      return { cadence: "daily", hour, minute };
    case "weekly":
      return {
        cadence: "weekly",
        days: prev.cadence === "weekly" ? prev.days : [1, 3, 5],
        hour,
        minute,
      };
    case "monthly":
      return {
        cadence: "monthly",
        mode: prev.cadence === "monthly" ? prev.mode : "day",
        day: prev.cadence === "monthly" ? prev.day : 1,
        hour,
        minute,
      };
    default:
      return null;
  }
};

const formatDowList = (days: number[]): string => {
  const sorted = Array.from(new Set(days.map((d) => d % 7))).sort((a, b) => a - b);
  const parts: string[] = [];
  for (let i = 0; i < sorted.length; ) {
    let j = i;
    while (j + 1 < sorted.length && sorted[j + 1] === sorted[j] + 1) j++;
    parts.push(j - i >= 2 ? `${sorted[i]}-${sorted[j]}` : sorted.slice(i, j + 1).join(","));
    i = j + 1;
  }
  return parts.join(",");
};

export const buildCronFromBuilderState = (state: CronBuilderState): string => {
  switch (state.cadence) {
    case "minutes":
      return state.intervalMinutes <= 1 ? "* * * * *" : `*/${state.intervalMinutes} * * * *`;
    case "hourly":
      return state.intervalHours <= 1 ? `${state.minute} * * * *` : `${state.minute} */${state.intervalHours} * * *`;
    case "daily":
      return `${state.minute} ${state.hour} * * *`;
    case "weekly":
      return `${state.minute} ${state.hour} * * ${formatDowList(state.days)}`;
    case "monthly":
      return `${state.minute} ${state.hour} ${state.mode === "lastDay" ? "L" : state.day} * *`;
    case "custom":
      return "";
  }
};
