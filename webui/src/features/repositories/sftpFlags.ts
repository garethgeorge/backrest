export interface SftpUriParts {
  user?: string;
  host: string;
  port?: number;
}

/**
 * Parses restic's two sftp URI shapes:
 * - scp-style: `sftp:[user@]host:/path` (no port; supports `[ipv6]`)
 * - URL-style: `sftp://[user@]host[:port]/path` (supports `[::1]:port`)
 */
export const parseSftpUri = (uri: string): SftpUriParts => {
  if (!uri || !uri.startsWith("sftp:")) {
    return { host: "" };
  }
  let rest = uri.replace(/^sftp:/, "");

  const splitUser = (
    authority: string,
  ): { user?: string; hostPart: string } => {
    const at = authority.lastIndexOf("@");
    if (at === -1) return { hostPart: authority };
    return { user: authority.slice(0, at), hostPart: authority.slice(at + 1) };
  };

  const stripHostBrackets = (h: string): string =>
    h.startsWith("[") && h.endsWith("]") ? h.slice(1, -1) : h;

  if (rest.startsWith("//")) {
    rest = rest.slice(2);
    const slash = rest.indexOf("/");
    const authority = slash === -1 ? rest : rest.slice(0, slash);
    const { user, hostPart } = splitUser(authority);
    if (hostPart.startsWith("[")) {
      const endBracket = hostPart.indexOf("]");
      if (endBracket !== -1) {
        const host = hostPart.slice(1, endBracket);
        const tail = hostPart.slice(endBracket + 1);
        if (tail.startsWith(":")) {
          const port = parseInt(tail.slice(1), 10);
          return { user, host, port: Number.isNaN(port) ? undefined : port };
        }
        return { user, host };
      }
    }
    const colon = hostPart.lastIndexOf(":");
    if (colon !== -1) {
      const port = parseInt(hostPart.slice(colon + 1), 10);
      return {
        user,
        host: hostPart.slice(0, colon),
        port: Number.isNaN(port) ? undefined : port,
      };
    }
    return { user, host: hostPart };
  }

  // scp-style: [user@]host:/path or [user@][ipv6]:/path
  const bracketOpen = rest.indexOf("[");
  const hasBracketedHost =
    bracketOpen === 0 ||
    (bracketOpen > 0 &&
      rest[bracketOpen - 1] === "@" &&
      !rest.slice(0, bracketOpen - 1).includes("/") &&
      !rest.slice(0, bracketOpen - 1).includes(":"));

  let authority = rest;
  if (hasBracketedHost) {
    const endBracket = rest.indexOf("]", bracketOpen);
    if (endBracket !== -1) {
      authority = rest.slice(0, endBracket + 1);
    }
  } else {
    const colon = rest.indexOf(":");
    authority = colon === -1 ? rest : rest.slice(0, colon);
  }
  const { user, hostPart } = splitUser(authority);
  return { user, host: stripHostBrackets(hostPart) };
};

export interface ShellToken {
  value: string;
  start: number;
  end: number;
}

/**
 * Splits a shell-style string into unquoted tokens with source character spans,
 * respecting single/double quotes and keeping backslashes literal (Windows paths).
 */
export const tokenizeShellWithSpans = (input: string): ShellToken[] => {
  const tokens: ShellToken[] = [];
  let buf = "";
  let inSingle = false;
  let inDouble = false;
  let hasToken = false;
  let tokenStart = 0;

  for (let i = 0; i < input.length; i++) {
    const c = input[i];
    if (c === "'" && !inDouble) {
      if (!hasToken) tokenStart = i;
      inSingle = !inSingle;
      hasToken = true;
    } else if (c === '"' && !inSingle) {
      if (!hasToken) tokenStart = i;
      inDouble = !inDouble;
      hasToken = true;
    } else if ((c === " " || c === "\t") && !inSingle && !inDouble) {
      if (hasToken) {
        tokens.push({ value: buf, start: tokenStart, end: i });
        buf = "";
        hasToken = false;
      }
    } else {
      if (!hasToken) tokenStart = i;
      buf += c;
      hasToken = true;
    }
  }
  if (hasToken) {
    tokens.push({ value: buf, start: tokenStart, end: input.length });
  }
  return tokens;
};

/** Splits a shell-style string into tokens using `tokenizeShellWithSpans`. */
export const splitShellTokens = (input: string): string[] =>
  tokenizeShellWithSpans(input).map((t) => t.value);

const unwrapMatchingQuotes = (s: string): string => {
  if (
    s.length >= 2 &&
    ((s.startsWith("'") && s.endsWith("'")) ||
      (s.startsWith('"') && s.endsWith('"')))
  ) {
    return s.slice(1, -1);
  }
  return s;
};

interface ResticOptionMatch {
  opt: string;
  startFlagIndex: number;
  startOffset: number;
  endFlagIndex: number;
  endOffset: number;
}

// Mirrors Go backend's forEachResticOption across tokenized flags[] entries.
const findResticOptions = (flags: string[]): ResticOptionMatch[] => {
  const flattened: { flagIndex: number; token: ShellToken }[] = [];
  for (let flagIndex = 0; flagIndex < (flags || []).length; flagIndex++) {
    const f = flags[flagIndex];
    if (!f) continue;
    for (const token of tokenizeShellWithSpans(f)) {
      flattened.push({ flagIndex, token });
    }
  }

  const matches: ResticOptionMatch[] = [];
  for (let i = 0; i < flattened.length; i++) {
    const cur = flattened[i];
    const val = cur.token.value;
    if (val.startsWith("--option=")) {
      matches.push({
        opt: val.slice("--option=".length),
        startFlagIndex: cur.flagIndex,
        startOffset: cur.token.start,
        endFlagIndex: cur.flagIndex,
        endOffset: cur.token.end,
      });
    } else if (val.startsWith("-o") && val.length > 2) {
      matches.push({
        opt: val.slice(2),
        startFlagIndex: cur.flagIndex,
        startOffset: cur.token.start,
        endFlagIndex: cur.flagIndex,
        endOffset: cur.token.end,
      });
    } else if ((val === "-o" || val === "--option") && i + 1 < flattened.length) {
      const next = flattened[++i];
      matches.push({
        opt: next.token.value,
        startFlagIndex: cur.flagIndex,
        startOffset: cur.token.start,
        endFlagIndex: next.flagIndex,
        endOffset: next.token.end,
      });
    }
  }
  return matches;
};

const hasOptionKey = (opt: string, key: string): boolean => {
  if (opt.startsWith(`${key}=`)) return true;
  return opt.split(",").some((part) => part.trim().startsWith(`${key}=`));
};

const extractOptionValue = (opt: string, key: string): string | null => {
  const trimmed = unwrapMatchingQuotes(opt.trim());
  if (!trimmed.startsWith(`${key}=`)) return null;
  return unwrapMatchingQuotes(trimmed.slice(key.length + 1));
};

export const hasSftpCommandFlag = (flags: string[]): boolean =>
  findResticOptions(flags || []).some((m) =>
    hasOptionKey(unwrapMatchingQuotes(m.opt.trim()), "sftp.command"),
  );

export interface ParsedSftpArgs {
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
  hasExplicitBatchMode: boolean;
  extraTokens: string[];
}

const parseSftpArgsValue = (val: string): ParsedSftpArgs => {
  const tokens = splitShellTokens(val);
  let identityFile = "";
  let port: number | null = null;
  let knownHostsPath = "";
  let hasExplicitBatchMode = false;
  const extraTokens: string[] = [];

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    const lower = tok.toLowerCase();
    if (tok === "-i" && i + 1 < tokens.length) {
      identityFile = tokens[++i].replace(/^@/, "");
    } else if (tok.startsWith("-i") && tok.length > 2) {
      identityFile = tok.slice(2).replace(/^@/, "");
    } else if (tok === "-p" && i + 1 < tokens.length) {
      const parsed = parseInt(tokens[++i], 10);
      if (!Number.isNaN(parsed)) port = parsed;
    } else if (
      tok.startsWith("-p") &&
      tok.length > 2 &&
      /^\d+$/.test(tok.slice(2))
    ) {
      port = parseInt(tok.slice(2), 10);
    } else if (lower.startsWith("-ouserknownhostsfile=")) {
      knownHostsPath = tok.slice("-oUserKnownHostsFile=".length);
    } else if (
      tok === "-o" &&
      i + 1 < tokens.length &&
      tokens[i + 1].toLowerCase().startsWith("userknownhostsfile=")
    ) {
      knownHostsPath = tokens[++i].slice("UserKnownHostsFile=".length);
    } else if (lower.startsWith("-obatchmode=")) {
      hasExplicitBatchMode = true;
      if (!lower.endsWith("=yes")) {
        extraTokens.push(tok);
      }
    } else if (
      tok === "-o" &&
      i + 1 < tokens.length &&
      tokens[i + 1].toLowerCase().startsWith("batchmode=")
    ) {
      hasExplicitBatchMode = true;
      const next = tokens[++i];
      if (!next.toLowerCase().endsWith("=yes")) {
        extraTokens.push("-o", next);
      }
    } else {
      extraTokens.push(tok);
    }
  }

  return {
    identityFile,
    port,
    knownHostsPath,
    hasExplicitBatchMode,
    extraTokens,
  };
};

export const parseSftpArgsFlag = (flag: string): ParsedSftpArgs | null => {
  if (!flag) return null;
  for (const match of findResticOptions([flag])) {
    const val = extractOptionValue(match.opt, "sftp.args");
    if (val !== null) {
      return parseSftpArgsValue(val);
    }
  }
  return null;
};

export interface SftpFieldsState {
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
}

export const extractSftpFieldsFromFlags = (flags: string[]): SftpFieldsState => {
  for (const match of findResticOptions(flags || [])) {
    const val = extractOptionValue(match.opt, "sftp.args");
    if (val !== null) {
      const parsed = parseSftpArgsValue(val);
      return {
        identityFile: parsed.identityFile,
        port: parsed.port,
        knownHostsPath: parsed.knownHostsPath,
      };
    }
  }
  return { identityFile: "", port: null, knownHostsPath: "" };
};

const formatSshArgValue = (val: string): string => {
  const clean = val.replace(/"/g, "");
  return /\s/.test(clean) ? `"${clean}"` : clean;
};

const formatSshOption = (optionFlag: string, val: string): string => {
  const clean = val.replace(/"/g, "");
  return /\s/.test(clean)
    ? `${optionFlag}="${clean}"`
    : `${optionFlag}=${clean}`;
};

const formatSshRawToken = (tok: string): string => {
  if (/\s/.test(tok) && !tok.includes('"')) {
    const eqIdx = tok.indexOf("=");
    if (eqIdx !== -1) {
      return `${tok.slice(0, eqIdx)}="${tok.slice(eqIdx + 1)}"`;
    }
    return `"${tok}"`;
  }
  return tok;
};

const replaceOptionInFlags = (
  flags: string[],
  match: ResticOptionMatch,
  replacement: string | null,
): string[] => {
  const next = [...flags];
  if (match.startFlagIndex === match.endFlagIndex) {
    const line = next[match.startFlagIndex] || "";
    const before = line.slice(0, match.startOffset).trimEnd();
    const after = line.slice(match.endOffset).trimStart();
    const updated = [before, replacement, after].filter(Boolean).join(" ");
    if (updated) {
      next[match.startFlagIndex] = updated;
    } else {
      next.splice(match.startFlagIndex, 1);
    }
    return next;
  }

  const startLine = next[match.startFlagIndex] || "";
  const endLine = next[match.endFlagIndex] || "";
  const newStart = startLine.slice(0, match.startOffset).trimEnd();
  const afterEnd = endLine.slice(match.endOffset).trimStart();
  const newEnd = [replacement, afterEnd].filter(Boolean).join(" ");

  next[match.startFlagIndex] = newStart;
  next[match.endFlagIndex] = newEnd;
  return next.filter((f, idx) =>
    idx === match.startFlagIndex || idx === match.endFlagIndex ? f !== "" : true,
  );
};

export const applySftpConfigToFlags = (
  currentFlags: string[],
  fields: SftpFieldsState,
): string[] => {
  let flags = [...(currentFlags || [])];
  if (hasSftpCommandFlag(flags)) {
    return flags;
  }

  const matches = findResticOptions(flags).filter(
    (m) => extractOptionValue(m.opt, "sftp.args") !== null,
  );
  const firstMatch = matches[0] ?? null;
  const parsedExisting = firstMatch
    ? parseSftpArgsValue(extractOptionValue(firstMatch.opt, "sftp.args")!)
    : null;
  const extraTokens = parsedExisting?.extraTokens ?? [];

  const cleanIdentity = fields.identityFile.startsWith("@")
    ? fields.identityFile.slice(1)
    : fields.identityFile;
  const validPort =
    fields.port != null &&
    !Number.isNaN(fields.port) &&
    fields.port > 0 &&
    fields.port !== 22
      ? fields.port
      : null;
  const knownHostsPath = fields.knownHostsPath;

  const hasCustomExtra = extraTokens.length > 0;
  if (!cleanIdentity && !validPort && !knownHostsPath && !hasCustomExtra) {
    // Nothing custom to pass via sftp.args; leave sibling flags intact so
    // repo.go supplies -oBatchMode=yes at runtime.
    for (let i = matches.length - 1; i >= 0; i--) {
      flags = replaceOptionInFlags(flags, matches[i], null);
    }
    return flags;
  }

  const parts: string[] = [];
  const hasExplicitBatchMode = extraTokens.some((t) =>
    t.toLowerCase().includes("batchmode="),
  );
  if (!hasExplicitBatchMode) {
    parts.push("-oBatchMode=yes");
  }
  for (const tok of extraTokens) {
    parts.push(formatSshRawToken(tok));
  }
  if (cleanIdentity) {
    parts.push("-i", formatSshArgValue(cleanIdentity));
  }
  if (validPort !== null) {
    parts.push("-p", String(validPort));
  }
  if (knownHostsPath) {
    parts.push(formatSshOption("-oUserKnownHostsFile", knownHostsPath));
  }

  // Outer single quotes keep Windows backslashes and inner double-quoted
  // spaced paths literal through shlex.Split; repo.go rewrites inner quotes
  // for restic's CSV --option parser at execution time.
  const sftpArgs = parts.join(" ");
  const flagStr = `--option=sftp.args='${sftpArgs}'`;

  if (firstMatch) {
    for (let i = matches.length - 1; i >= 1; i--) {
      flags = replaceOptionInFlags(flags, matches[i], null);
    }
    return replaceOptionInFlags(flags, firstMatch, flagStr);
  }
  flags.push(flagStr);
  return flags;
};

/**
 * Detects ssh host-key verification failures in an error message.
 * Kept in sync with the Go-side markers in internal/api/backresthandler.go.
 */
export const isHostKeyError = (message: string | undefined): boolean => {
  if (!message) return false;
  const lower = message.toLowerCase();
  return (
    lower.includes("host key verification failed") ||
    lower.includes("remote host identification has changed")
  );
};
