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

export interface ParsedSecretRefs {
  refs: SecretRef[];
  isPureReference: boolean;
  hasEscapes: boolean;
  error?: SecretSyntaxErrorCode;
}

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
): {
  refs: SecretRef[];
  hasEscapes: boolean;
  unescaped: string;
  error?: SecretSyntaxErrorCode;
} {
  const refs: SecretRef[] = [];
  let hasEscapes = false;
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
      hasEscapes = true;
      unescaped += "$".repeat(pairs);
    }
    if (count % 2 === 0) {
      unescaped += "{";
      i = j + 1;
      continue;
    }
    const refStart = j - 1;
    const closeIdx = findClosingBrace(s, j);
    if (closeIdx === -1) {
      return { refs, hasEscapes, unescaped, error: "unclosed" };
    }
    const raw = s.slice(refStart, closeIdx + 1);
    const expr = s.slice(j + 1, closeIdx);
    if (expr === "") {
      return { refs, hasEscapes, unescaped, error: "empty" };
    }
    if (expr.startsWith("file:")) {
      if (!allowFile) {
        return { refs, hasEscapes, unescaped, error: "nested_file" };
      }
      const rawPath = expr.slice("file:".length);
      if (rawPath === "") {
        return { refs, hasEscapes, unescaped, error: "empty_file_path" };
      }
      const nested = parseSegment(rawPath, false);
      if (nested.error) {
        return { refs, hasEscapes, unescaped, error: nested.error };
      }
      const envVars = nested.refs
        .filter((r): r is Extract<SecretRef, { kind: "env" }> => r.kind === "env")
        .map((r) => r.name);
      refs.push({
        kind: "file",
        path: nested.unescaped,
        envVars,
        raw,
      });
    } else {
      if (!VALID_VAR_NAME_RE.test(expr)) {
        return { refs, hasEscapes, unescaped, error: "invalid_var" };
      }
      refs.push({ kind: "env", name: expr, raw });
    }
    unescaped += raw;
    i = closeIdx + 1;
  }

  return { refs, hasEscapes, unescaped };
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

  const parsed = parseSegment(value, true);
  if (parsed.error) {
    return {
      refs: parsed.refs,
      isPureReference: false,
      hasEscapes: parsed.hasEscapes,
      error: parsed.error,
    };
  }

  const isPureReference =
    parsed.refs.length === 1 &&
    !parsed.hasEscapes &&
    parsed.refs[0].raw === value;

  return {
    refs: parsed.refs,
    isPureReference,
    hasEscapes: parsed.hasEscapes,
  };
}
