import { StringList } from "../../gen/ts/types/value_pb";
import { backrestUIService } from "../api/client";
import { isWindows } from "../state/buildcfg";

export interface AutocompleteItem {
  label: string;
  value: string;
}

export interface AutocompleteProvider {
  /** Dynamic synchronous suggestions derived from the current input value. */
  getItems?: (inputValue: string) => AutocompleteItem[];
  /** Async fetcher invoked only on debounced input, immediate separator, or open. */
  fetchItems?: (
    inputValue: string,
    signal: AbortSignal,
  ) => Promise<AutocompleteItem[]>;
  debounceMs?: number;
  shouldFetchImmediately?: (inputValue: string) => boolean;
}

export type HighlightedInputAutocomplete =
  | "path"
  | "flag"
  | AutocompleteProvider;

const flagItem = (label: string): AutocompleteItem => ({
  label,
  value: label.split(" ", 1)[0],
});

const RESTIC_GLOBAL_FLAGS: AutocompleteItem[] = [
  "--cacert <file>",
  "--cache-dir <directory>",
  "--cleanup-cache",
  "--compression <mode>",
  "--http-user-agent <string>",
  "--insecure-no-password",
  "--insecure-tls",
  "--json",
  "--key-hint <key>",
  "--limit-download <rate>",
  "--limit-upload <rate>",
  "--no-cache",
  "--no-extra-verify",
  "--no-lock",
  "--option <key=value>",
  "--pack-size <size>",
  "--password-command <command>",
  "--password-file <file>",
  "--quiet",
  "--repo <repository>",
  "--repository-file <file>",
  "--retry-lock <duration>",
  "--stuck-request-timeout <duration>",
  "--tls-client-cert <file>",
  "--verbose",
].map(flagItem);

const RESTIC_BACKUP_FLAGS: AutocompleteItem[] = [
  "--dry-run",
  "--exclude <pattern>",
  "--exclude-caches",
  "--exclude-file <file>",
  "--exclude-if-present <filename[:header]>",
  "--exclude-larger-than <size>",
  "--files-from <file>",
  "--files-from-raw <file>",
  "--files-from-verbatim <file>",
  "--force",
  "--group-by <group>",
  "--host <hostname>",
  "--iexclude <pattern>",
  "--iexclude-file <file>",
  "--ignore-ctime",
  "--ignore-inode",
  "--no-scan",
  "--one-file-system",
  "--parent <snapshot>",
  "--read-concurrency <n>",
  "--skip-if-unchanged",
  "--stdin",
  "--stdin-filename <filename>",
  "--stdin-from-command",
  "--tag <tags>",
  "--time <time>",
  "--with-atime",
].map(flagItem);

const RESTIC_BACKUP_AND_GLOBAL_FLAGS: AutocompleteItem[] = [
  ...RESTIC_BACKUP_FLAGS,
  ...RESTIC_GLOBAL_FLAGS,
];

const BOOL_VALUES = ["true", "false"] as const;

const EXTENDED_OPTIONS: Record<string, readonly string[]> = {
  "azure.access-tier": ["Hot", "Cool", "Cold"],
  "azure.connections": [],
  "b2.connections": [],
  "gs.connections": [],
  "gs.region": [],
  "local.connections": [],
  "rclone.args": [],
  "rclone.connections": [],
  "rclone.program": [],
  "rclone.timeout": [],
  "rest.connections": [],
  "s3.bucket-lookup": ["auto", "dns", "path"],
  "s3.connections": [],
  "s3.disable-dualstack": BOOL_VALUES,
  "s3.enable-restore": BOOL_VALUES,
  "s3.list-objects-v1": BOOL_VALUES,
  "s3.region": [],
  "s3.restore-days": [],
  "s3.restore-tier": ["Standard", "Bulk", "Expedited"],
  "s3.restore-timeout": [],
  "s3.retries": [],
  "s3.storage-class": [
    "STANDARD",
    "STANDARD_IA",
    "ONEZONE_IA",
    "INTELLIGENT_TIERING",
    "REDUCED_REDUNDANCY",
  ],
  "s3.unsafe-anonymous-auth": BOOL_VALUES,
  "sftp.args": [],
  "sftp.command": [],
  "sftp.connections": [],
  "swift.connections": [],
};

const FLAG_ALIASES: Record<string, string> = {
  "-o": "--option",
  "-g": "--group-by",
  "-v": "--verbose",
};

interface FlagValueSpec {
  values?: readonly string[];
  kv?: Record<string, readonly string[]>;
  requireSep?: string;
}

const FLAG_VALUE_SPECS: Record<string, FlagValueSpec> = {
  "--compression": { values: ["auto", "off", "fastest", "better", "max"] },
  "--group-by": {
    values: [
      "host,paths",
      "host,tags",
      "paths,tags",
      "host,paths,tags",
      "host",
      "paths",
      "tags",
    ],
  },
  // pflag treats `--verbose 2` as a positional arg rather than a level.
  "--verbose": { values: ["1", "2"], requireSep: "=" },
  "--option": { kv: EXTENDED_OPTIONS },
};

function matchEnumValues(
  candidates: readonly string[],
  currentVal: string,
  prefix: string,
): AutocompleteItem[] {
  const q = currentVal.toLowerCase();
  const matches = candidates.filter((v) => v.toLowerCase().startsWith(q));
  if (matches.length === 1 && matches[0] === currentVal) {
    return [];
  }
  return matches.map((v) => ({ label: v, value: `${prefix}${v}` }));
}

function getFlagSuggestions(
  inputValue: string,
  flags: readonly AutocompleteItem[],
): AutocompleteItem[] {
  const match = /^(\s*)(\S+?)(\s+|=)([\s\S]*)$/.exec(inputValue);
  if (!match) {
    return flags.filter((item) => item.value.startsWith(inputValue));
  }

  const [, leading, flagToken, sep, rawValue] = match;
  const prefix = `${leading}${flagToken}${sep}`;
  const canonical = Object.hasOwn(FLAG_ALIASES, flagToken)
    ? FLAG_ALIASES[flagToken]
    : flagToken;
  const spec = Object.hasOwn(FLAG_VALUE_SPECS, canonical)
    ? FLAG_VALUE_SPECS[canonical]
    : undefined;
  if (!spec || (spec.requireSep && sep !== spec.requireSep)) {
    return [];
  }

  if (spec.kv) {
    const eqIdx = rawValue.indexOf("=");
    if (eqIdx === -1) {
      const q = rawValue.toLowerCase();
      return Object.keys(spec.kv)
        .filter((k) => k.toLowerCase().startsWith(q))
        .map((k) => ({ label: k, value: `${prefix}${k}=` }));
    }
    const optKey = rawValue.slice(0, eqIdx);
    const known = Object.hasOwn(spec.kv, optKey) ? spec.kv[optKey] : undefined;
    return known?.length
      ? matchEnumValues(known, rawValue.slice(eqIdx + 1), `${prefix}${optKey}=`)
      : [];
  }

  return spec.values ? matchEnumValues(spec.values, rawValue, prefix) : [];
}

const pathSep = () => (isWindows ? "\\" : "/");

/**
 * Backend filesystem autocomplete reading isWindows dynamically per call so
 * platform switches and test mocks stay accurate.
 */
const pathAutocompleteProvider: AutocompleteProvider = {
  debounceMs: 300,
  shouldFetchImmediately: (inputValue) => inputValue.endsWith(pathSep()),
  fetchItems: async (inputValue, signal) => {
    const sep = pathSep();
    const lastSlash = inputValue.lastIndexOf(sep);
    // Skip non-empty slash-less relative inputs and non-filesystem URI schemes
    // (e.g. s3:, sftp:, b2:, rclone:); allow single-letter Windows drive prefixes.
    if (
      (lastSlash === -1 && inputValue !== "") ||
      /^[a-zA-Z][a-zA-Z0-9+.-]+:/.test(inputValue)
    ) {
      return [];
    }

    const searchVal = lastSlash !== -1 ? inputValue.substring(0, lastSlash) : "";
    const query = searchVal + sep;
    try {
      const res: StringList = await backrestUIService.pathAutocomplete({
        value: query,
      });
      if (signal.aborted || !res.values) {
        return [];
      }
      return res.values.map((v) => ({
        label: searchVal + sep + v,
        value: searchVal + sep + v,
      }));
    } catch (e) {
      if (!signal.aborted) {
        console.error("Path autocomplete error:", e);
      }
      return [];
    }
  },
};

export const flagAutocompleteProvider: AutocompleteProvider = {
  getItems: (inputValue) => getFlagSuggestions(inputValue, RESTIC_GLOBAL_FLAGS),
};

export const backupFlagAutocompleteProvider: AutocompleteProvider = {
  getItems: (inputValue) =>
    getFlagSuggestions(inputValue, RESTIC_BACKUP_AND_GLOBAL_FLAGS),
};

export function resolveAutocompleteProvider(
  autocomplete: HighlightedInputAutocomplete,
): AutocompleteProvider {
  if (autocomplete === "path") return pathAutocompleteProvider;
  if (autocomplete === "flag") return flagAutocompleteProvider;
  return autocomplete;
}
