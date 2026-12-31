export interface SftpUriParts {
  user?: string;
  host: string;
  port?: number;
}

export const isValidSftpPort = (port: number | null | undefined): port is number =>
  port != null && Number.isInteger(port) && port >= 1 && port <= 65535;

export const hasUnsupportedSftpQuotes = (val: string | undefined): boolean =>
  Boolean(val && /["']/.test(val));

const parseStrictPort = (raw: string): number | undefined => {
  const port = /^\d+$/.test(raw) ? Number(raw) : NaN;
  return isValidSftpPort(port) ? port : undefined;
};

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
      if (endBracket === -1) return { user, host: "" };
      const host = hostPart.slice(1, endBracket);
      const tail = hostPart.slice(endBracket + 1);
      if (tail === "") return { user, host };
      if (!tail.startsWith(":")) return { user, host: "" };
      const port = parseStrictPort(tail.slice(1));
      return port !== undefined ? { user, host, port } : { user, host };
    }
    const colon = hostPart.lastIndexOf(":");
    if (colon !== -1) {
      const port = parseStrictPort(hostPart.slice(colon + 1));
      return {
        user,
        host: hostPart.slice(0, colon),
        ...(port !== undefined ? { port } : {}),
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
    if (endBracket === -1) {
      const { user } = splitUser(rest.slice(0, bracketOpen));
      return { user, host: "" };
    }
    authority = rest.slice(0, endBracket + 1);
  } else {
    const colon = rest.indexOf(":");
    authority = colon === -1 ? rest : rest.slice(0, colon);
  }
  const { user, hostPart } = splitUser(authority);
  return { user, host: stripHostBrackets(hostPart) };
};

/**
 * Splits a shell-style string into unquoted tokens while keeping backslashes
 * literal so Windows paths retain their separators.
 */
export const splitShellTokens = (input: string): string[] => {
  const tokens: string[] = [];
  let buf = "";
  let inSingle = false;
  let inDouble = false;
  let hasToken = false;

  for (let i = 0; i < input.length; i++) {
    const c = input[i];
    if (c === "'" && !inDouble) {
      inSingle = !inSingle;
      hasToken = true;
    } else if (c === '"' && !inSingle) {
      inDouble = !inDouble;
      hasToken = true;
    } else if ((c === " " || c === "\t") && !inSingle && !inDouble) {
      if (hasToken) {
        tokens.push(buf);
        buf = "";
        hasToken = false;
      }
    } else {
      buf += c;
      hasToken = true;
    }
  }
  if (hasToken) tokens.push(buf);
  return tokens;
};

export interface SftpFieldsState {
  identityFile: string;
  port: number | null;
  knownHostsPath: string;
}

/** Reports whether a flag entry configures restic `sftp.args` or `sftp.command`. */
export const isSftpFlag = (flag: string): boolean =>
  /(?:^|[\s,"'=]|-o)sftp\.(?:args|command)(?=[\s=,'"]|$)/.test(flag || "");

const unwrapOuterValue = (raw: string): string | null => {
  if (!raw) return null;
  const q = raw[0];
  if (q === "'" || q === '"') {
    return raw.length >= 2 && raw.indexOf(q, 1) === raw.length - 1
      ? raw.slice(1, -1)
      : null;
  }
  return /[\s,"']/.test(raw) ? null : raw;
};

const hasBalancedQuotes = (s: string): boolean => {
  let inSingle = false;
  let inDouble = false;
  for (const c of s) {
    if (c === "'" && !inDouble) inSingle = !inSingle;
    else if (c === '"' && !inSingle) inDouble = !inDouble;
  }
  return !inSingle && !inDouble;
};

/**
 * Parses a standalone Backrest-managed `sftp.args` flag (`-o`/`--option`)
 * whose SSH arguments consist strictly of `-oBatchMode=yes`, `-i`, `-p`, and
 * `-oUserKnownHostsFile=`. Returns null for custom or combined flags.
 */
export const parseManagedSftpArgsFlag = (
  flag: string,
): SftpFieldsState | null => {
  const m = (flag || "")
    .trim()
    .match(/^(?:--option(?:\s+|=)|-o\s*)sftp\.args=(.+)$/);
  const inner = m ? unwrapOuterValue(m[1]) : null;
  if (inner === null || !hasBalancedQuotes(inner)) return null;

  const tokens = splitShellTokens(inner);
  let identityFile: string | undefined;
  let port: number | undefined;
  let knownHostsPath: string | undefined;

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (tok === "-oBatchMode=yes") continue;
    if (tok === "-o" && i + 1 < tokens.length) {
      const opt = tokens[++i];
      if (opt === "BatchMode=yes") continue;
      if (
        opt.toLowerCase().startsWith("userknownhostsfile=") &&
        knownHostsPath === undefined
      ) {
        knownHostsPath = opt.slice("userknownhostsfile=".length);
        continue;
      }
      return null;
    }
    if (
      tok.toLowerCase().startsWith("-ouserknownhostsfile=") &&
      knownHostsPath === undefined
    ) {
      knownHostsPath = tok.slice("-ouserknownhostsfile=".length);
      continue;
    }
    if (tok === "-i" && i + 1 < tokens.length && identityFile === undefined) {
      identityFile = tokens[++i];
      continue;
    }
    if (tok === "-p" && i + 1 < tokens.length && port === undefined) {
      const p = parseStrictPort(tokens[++i]);
      if (p === undefined) return null;
      port = p;
      continue;
    }
    return null;
  }

  return {
    identityFile: identityFile ?? "",
    port: port ?? null,
    knownHostsPath: knownHostsPath ?? "",
  };
};

/**
 * Returns true if `flags` contains any `sftp.command`, custom `sftp.args`,
 * co-located sibling flag on the same `sftp.args` entry, or multiple SFTP flags.
 */
export const hasCustomSftpFlags = (flags: string[]): boolean => {
  let managedCount = 0;
  for (const flag of flags || []) {
    if (!flag || !isSftpFlag(flag)) continue;
    if (parseManagedSftpArgsFlag(flag) !== null) {
      managedCount++;
    } else {
      return true;
    }
  }
  return managedCount > 1;
};

export const extractSftpFieldsFromFlags = (
  flags: string[],
): SftpFieldsState => {
  if (hasCustomSftpFlags(flags)) {
    return { identityFile: "", port: null, knownHostsPath: "" };
  }
  for (const flag of flags || []) {
    const parsed = parseManagedSftpArgsFlag(flag);
    if (parsed) return parsed;
  }
  return { identityFile: "", port: null, knownHostsPath: "" };
};

const formatSshArgValue = (val: string): string =>
  /\s/.test(val) ? `"${val}"` : val;

/**
 * Updates `currentFlags` with Backrest's canonical `--option=sftp.args=...`
 * entry, leaving `currentFlags` untouched when custom SFTP flags are present.
 */
export const applySftpConfigToFlags = (
  currentFlags: string[],
  fields: SftpFieldsState,
): string[] => {
  const flags = [...(currentFlags || [])];
  if (hasCustomSftpFlags(flags)) {
    return flags;
  }

  const parts: string[] = [];
  const id = fields.identityFile.trim();
  const kh = fields.knownHostsPath.trim();
  if (id && !hasUnsupportedSftpQuotes(id)) parts.push("-i", formatSshArgValue(id));
  if (isValidSftpPort(fields.port)) parts.push("-p", String(fields.port));
  if (kh && !hasUnsupportedSftpQuotes(kh)) parts.push(`-oUserKnownHostsFile=${formatSshArgValue(kh)}`);

  const managedFlag =
    parts.length > 0
      ? `--option=sftp.args='-oBatchMode=yes ${parts.join(" ")}'`
      : null;

  const idx = flags.findIndex((f) => parseManagedSftpArgsFlag(f) !== null);
  if (managedFlag === null) {
    return idx === -1 ? flags : flags.filter((_, i) => i !== idx);
  }
  if (idx === -1) {
    return [...flags, managedFlag];
  }
  flags[idx] = managedFlag;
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
