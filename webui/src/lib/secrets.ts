export const SEALED_SECRET_PREFIX = "backrest:sealed:v1:";

export function isSealedSecret(value: unknown): value is string {
  return typeof value === "string" && value.startsWith(SEALED_SECRET_PREFIX);
}

export type SecretRef =
  | { kind: "env"; name: string; raw: string }
  | { kind: "file"; path: string; envVars: string[]; raw: string };

export type SecretSyntaxErrorCode =
  | "unclosed"
  | "empty"
  | "empty_file_path"
  | "nested_file"
  | "invalid_var";

export interface SecretSpan {
  start: number;
  end: number;
  kind: "secret" | "escape" | "error";
  error?: SecretSyntaxErrorCode;
}

export interface ParsedSecretRefs {
  refs: SecretRef[];
  isPureReference: boolean;
  hasEscapes: boolean;
  error?: SecretSyntaxErrorCode;
}

type SecretToken = SecretSpan & { ref?: SecretRef };

const VALID_VAR_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;

function findClosingBrace(s: string, openBraceIdx: number): number {
  let depth = 1;
  for (let j = openBraceIdx + 1; j < s.length; ) {
    if (s.startsWith("${", j)) {
      depth++;
      j += 2;
      continue;
    }
    if (s[j] === "}") {
      depth--;
      if (depth === 0) {
        return j;
      }
    }
    j++;
  }
  return -1;
}

function parseSegment(
  s: string,
  allowFile: boolean,
): { tokens: SecretToken[]; unescaped: string } {
  const tokens: SecretToken[] = [];
  let unescaped = "";

  for (let i = 0; i < s.length; ) {
    if (s[i] !== "$") {
      unescaped += s[i];
      i++;
      continue;
    }
    let j = i;
    while (j < s.length && s[j] === "$") {
      j++;
    }
    const count = j - i;
    if (j >= s.length || s[j] !== "{") {
      unescaped += s.slice(i, j);
      i = j;
      continue;
    }
    const pairs = Math.floor(count / 2);
    if (pairs > 0) {
      unescaped += "$".repeat(pairs);
    }
    if (count % 2 === 0) {
      tokens.push({ start: i, end: j + 1, kind: "escape" });
      unescaped += "{";
      i = j + 1;
      continue;
    }
    const refStart = j - 1;
    if (pairs > 0) {
      tokens.push({ start: i, end: refStart, kind: "escape" });
    }
    const closeIdx = findClosingBrace(s, j);
    if (closeIdx === -1) {
      tokens.push({
        start: refStart,
        end: s.length,
        kind: "error",
        error: "unclosed",
      });
      break;
    }
    const raw = s.slice(refStart, closeIdx + 1);
    const expr = s.slice(j + 1, closeIdx);
    let errCode: SecretSyntaxErrorCode | undefined;
    let parsedRef: SecretRef | undefined;

    if (expr === "") {
      errCode = "empty";
    } else if (expr.startsWith("file:")) {
      if (!allowFile) {
        errCode = "nested_file";
      } else {
        const rawPath = expr.slice("file:".length);
        if (rawPath === "") {
          errCode = "empty_file_path";
        } else {
          const nested = parseSegment(rawPath, false);
          const nestedErr = nested.tokens.find((t) => t.kind === "error")?.error;
          if (nestedErr) {
            errCode = nestedErr;
          } else {
            const envVars = nested.tokens
              .map((t) => t.ref)
              .filter(
                (r): r is Extract<SecretRef, { kind: "env" }> => r?.kind === "env",
              )
              .map((r) => r.name);
            parsedRef = {
              kind: "file",
              path: nested.unescaped,
              envVars,
              raw,
            };
          }
        }
      }
    } else if (!VALID_VAR_NAME_RE.test(expr)) {
      errCode = "invalid_var";
    } else {
      parsedRef = { kind: "env", name: expr, raw };
    }

    if (errCode) {
      tokens.push({
        start: refStart,
        end: closeIdx + 1,
        kind: "error",
        error: errCode,
      });
    } else {
      tokens.push({
        start: refStart,
        end: closeIdx + 1,
        kind: "secret",
        ref: parsedRef,
      });
    }

    unescaped += raw;
    i = closeIdx + 1;
  }

  return { tokens, unescaped };
}

/**
 * Returns non-overlapping byte-accurate spans for ${VAR}, ${file:...},
 * dollar-parity escapes before "{", and syntax errors using the same grammar
 * as backend internal/secret/secret.go. Sealed AEAD tokens and strings without
 * "$" return [].
 */
export function scanSecretSpans(value: unknown): SecretSpan[] {
  if (
    typeof value !== "string" ||
    value === "" ||
    !value.includes("$") ||
    isSealedSecret(value)
  ) {
    return [];
  }
  return parseSegment(value, true).tokens.map(({ ref: _, ...span }) => span);
}

/**
 * Parses ${VAR}, ${file:/path}, and dollar-parity escaping before "{"
 * ($$ -> $, so $$${VAR} expands after a literal $ and $$$${VAR} stays literal
 * $${VAR}) using the same grammar as backend internal/secret/secret.go. Sealed
 * AEAD tokens return empty refs.
 */
export function parseSecretRefs(value: unknown): ParsedSecretRefs {
  if (typeof value !== "string" || value === "" || isSealedSecret(value)) {
    return { refs: [], isPureReference: false, hasEscapes: false };
  }

  const { tokens } = parseSegment(value, true);
  const refs: SecretRef[] = [];
  let hasEscapes = false;
  let error: SecretSyntaxErrorCode | undefined;

  for (const tok of tokens) {
    if (tok.kind === "error") {
      error = tok.error;
      break;
    }
    if (tok.kind === "escape") {
      hasEscapes = true;
    } else if (tok.ref) {
      refs.push(tok.ref);
    }
  }

  if (error) {
    return { refs, isPureReference: false, hasEscapes, error };
  }

  const isPureReference =
    refs.length === 1 && !hasEscapes && refs[0].raw === value;
  return { refs, isPureReference, hasEscapes };
}
