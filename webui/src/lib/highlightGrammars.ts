import {
  languages,
  tokenizeText,
  type Grammar,
  type TokenStream,
} from "prism-code-editor/prism";
import "prism-code-editor/prism/languages/bash";
import "prism-code-editor/prism/languages/json";
import { scanSecretSpans } from "./secrets";

export type TokenKind =
  | "plain"
  | "keyword"
  | "property"
  | "string"
  | "number"
  | "variable"
  | "secret"
  | "template"
  | "punctuation"
  | "comment"
  | "error";

export interface HighlightToken {
  kind: TokenKind;
  text: string;
}

export type HighlightMode =
  | "secret-ref"
  | "json"
  | "go-template"
  | "bash-template"
  | "env-entry"
  | "flag"
  | "uri"
  | "glob";

/**
 * Single semantic palette matching CronInput's light/dark convention.
 * Only color, background, borderRadius, and textDecoration are varied —
 * never fontWeight, fontStyle, padding, border, or letterSpacing — so
 * monospace glyph metrics stay identical between overlay and native input.
 */
export const TOKEN_STYLES: Record<TokenKind, Record<string, unknown>> = {
  plain: {},
  keyword: { color: { base: "purple.700", _dark: "purple.300" } },
  property: { color: { base: "blue.700", _dark: "blue.300" } },
  string: { color: { base: "green.700", _dark: "green.300" } },
  number: { color: { base: "orange.700", _dark: "orange.300" } },
  variable: { color: { base: "cyan.700", _dark: "cyan.300" } },
  secret: {
    color: { base: "teal.700", _dark: "teal.300" },
    bg: { base: "teal.50", _dark: "teal.950/60" },
    borderRadius: "2px",
  },
  template: { color: { base: "pink.700", _dark: "pink.300" } },
  punctuation: { color: "fg.muted" },
  comment: { color: "fg.subtle" },
  error: {
    color: { base: "red.700", _dark: "red.300" },
    bg: { base: "red.50", _dark: "red.950/60" },
    textDecoration: "underline wavy",
    borderRadius: "2px",
  },
};

const PRISM_TO_SEMANTIC: Record<string, TokenKind> = {
  keyword: "keyword",
  builtin: "keyword",
  boolean: "keyword",
  null: "keyword",
  property: "property",
  function: "property",
  "function-name": "property",
  "assign-left": "property",
  string: "string",
  char: "string",
  number: "number",
  "file-descriptor": "number",
  variable: "variable",
  environment: "variable",
  constant: "variable",
  "for-or-select": "variable",
  secret: "secret",
  template: "template",
  punctuation: "punctuation",
  operator: "punctuation",
  escape: "punctuation",
  comment: "comment",
  shebang: "comment",
  error: "error",
};

function pushToken(out: HighlightToken[], kind: TokenKind, text: string) {
  if (!text) return;
  const prev = out[out.length - 1];
  if (prev && prev.kind === kind) {
    prev.text += text;
  } else {
    out.push({ kind, text });
  }
}

function resolveKind(type: string, alias?: string): TokenKind | undefined {
  if (PRISM_TO_SEMANTIC[type]) return PRISM_TO_SEMANTIC[type];
  if (alias) {
    for (const a of alias.split(" ")) {
      if (PRISM_TO_SEMANTIC[a]) return PRISM_TO_SEMANTIC[a];
    }
  }
  return undefined;
}

function flattenStream(
  stream: TokenStream,
  inherited: TokenKind = "plain",
  out: HighlightToken[] = [],
): HighlightToken[] {
  for (const item of stream) {
    if (typeof item === "string") {
      pushToken(out, inherited, item);
    } else {
      const kind = resolveKind(item.type, item.alias) ?? inherited;
      if (typeof item.content === "string") {
        pushToken(out, kind, item.content);
      } else {
        flattenStream(item.content, kind, out);
      }
    }
  }
  return out;
}

interface TextSpan {
  start: number;
  end: number;
  tokens: HighlightToken[];
}

function embedSpans(
  text: string,
  spans: TextSpan[],
  tokenizeHost: (masked: string) => HighlightToken[],
): HighlightToken[] {
  if (spans.length === 0) return tokenizeHost(text);

  let code = 0xe000;
  const nextSentinel = () => {
    while (text.includes(String.fromCharCode(code))) code++;
    return String.fromCharCode(code++);
  };
  const open = nextSentinel();
  const close = nextSentinel();

  let masked = "";
  let cursor = 0;
  for (let i = 0; i < spans.length; i++) {
    masked += text.slice(cursor, spans[i].start) + `${open}${i}${close}`;
    cursor = spans[i].end;
  }
  masked += text.slice(cursor);

  const hostTokens = tokenizeHost(masked);
  const phRe = new RegExp(`${open}(\\d+)${close}`, "g");
  const out: HighlightToken[] = [];

  for (const tok of hostTokens) {
    if (!tok.text.includes(open)) {
      pushToken(out, tok.kind, tok.text);
      continue;
    }
    let last = 0;
    phRe.lastIndex = 0;
    for (let m = phRe.exec(tok.text); m; m = phRe.exec(tok.text)) {
      if (m.index > last) {
        pushToken(out, tok.kind, tok.text.slice(last, m.index));
      }
      for (const inner of spans[Number(m[1])].tokens) {
        pushToken(out, inner.kind, inner.text);
      }
      last = m.index + m[0].length;
    }
    if (last < tok.text.length) {
      pushToken(out, tok.kind, tok.text.slice(last));
    }
  }
  return out;
}

function extractPrismSpans(
  text: string,
  grammar: Grammar,
  includeSpan?: (type: string, slice: string) => boolean,
): TextSpan[] {
  const stream = tokenizeText(text, grammar);
  const spans: TextSpan[] = [];
  let offset = 0;
  for (const item of stream) {
    if (typeof item === "string") {
      offset += item.length;
      continue;
    }
    const end = offset + item.length;
    if (!includeSpan || includeSpan(item.type, text.slice(offset, end))) {
      spans.push({
        start: offset,
        end,
        tokens: flattenStream([item]),
      });
    }
    offset = end;
  }
  return spans;
}

const flagGrammar: Grammar = {
  string: [
    { pattern: /"(?:\\[\s\S]|[^"\\])*"/g },
    { pattern: /'[^']*'/g },
  ],
  keyword: {
    pattern: /(^|\s)(?:--[A-Za-z0-9][A-Za-z0-9-]*|-[A-Za-z]+)(?=$|[\s=])/,
    lookbehind: true,
  },
  property: {
    pattern: /(^|[\s=,])[A-Za-z_][A-Za-z0-9_.-]*(?==)/,
    lookbehind: true,
  },
  number: {
    pattern:
      /(^|[\s=,])(?:(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|[smh]))+|\d+(?:\.\d+)?(?:[kKmMgGtT][iI]?[bB]?|%|\b))(?=$|[\s,])/,
    lookbehind: true,
  },
  operator: /[=,]/,
};

const BACKEND_SCHEMES = "s3|rest|sftp|rclone|b2|gs|azure|swift|local|opendal";

const schemePrefix = (pattern: RegExp) => ({
  pattern,
  inside: { keyword: /^[^:]+/, punctuation: /:$/ },
});

const uriAuthorityInside: Grammar = {
  userinfo: {
    pattern: /^[^@\s]+@/,
    inside: {
      variable: /^[^:@]+/,
      punctuation: /^:|@$/,
      string: /.+/,
    },
  },
  // Keep ipv6-host before port so `[::1]:2222` splits cleanly at `:2222`.
  "ipv6-host": { pattern: /\[[^\]]+\]/, alias: "property" },
  port: {
    pattern: /:[^:\s]+$/,
    inside: {
      punctuation: /^:/,
      number: /^\d+$/,
    },
  },
  property: /.+/,
};

const uriGrammar: Grammar = {
  "url-head": {
    pattern: new RegExp(
      `^(?:(?:${BACKEND_SCHEMES}):)?[a-z][a-z0-9+.-]*:\\/\\/[^/?#\\s]*`,
      "i",
    ),
    inside: {
      "backend-scheme": schemePrefix(
        new RegExp(
          `^(?:${BACKEND_SCHEMES}):(?=[a-z][a-z0-9+.-]*:\\/\\/)`,
          "i",
        ),
      ),
      protocol: {
        pattern: /[a-z][a-z0-9+.-]*:\/\//i,
        inside: { keyword: /^[^:]+/, punctuation: /:\/\// },
      },
      authority: { pattern: /.+/, inside: uriAuthorityInside },
    },
  },
  "colon-head": {
    pattern: new RegExp(
      `^(?:s3:(?:\\[[^\\]]+\\]|[^/?#\\s]+)|(?:sftp|rclone|b2|gs|azure|swift|opendal):(?:[^:@/\\s]+@)?(?:\\[[^\\]]+\\]|[^:/\\s]+)(?=:|$)|(?:${BACKEND_SCHEMES}):)`,
      "i",
    ),
    inside: {
      "backend-scheme": schemePrefix(/^[^:]+:/),
      authority: { pattern: /.+/, inside: uriAuthorityInside },
    },
  },
  query: {
    pattern: /\?[^#\s]*/,
    inside: {
      punctuation: /[?&=]/,
      property: { pattern: /(^|[?&])[^=&#]+(?==)/, lookbehind: true },
    },
  },
  fragment: { pattern: /#[^\s]*/, alias: "comment" },
  punctuation: /[/:\\]/,
};

const envEntryGrammar: Grammar = {
  "env-entry": {
    pattern: /^\s*[^\s=]+=[\s\S]*$/,
    inside: {
      "env-value": { pattern: /(=)[\s\S]*$/, lookbehind: true },
      property: /[^\s=]+/,
      operator: /=/,
    },
  },
};

const goTemplateInner: Grammar = {
  template: /^\{\{-?|-?\}\}$/,
  string: [
    { pattern: /"(?:\\[\s\S]|[^"\\])*"/g },
    { pattern: /`[^`]*`/g },
    { pattern: /'(?:\\.|[^'\\])'/g },
  ],
  keyword:
    /\b(?:if|else|end|range|with|define|template|block|nil|true|false|break|continue)\b/,
  function:
    /\b(?:and|call|html|index|slice|js|len|not|or|print|printf|println|urlquery|eq|ne|lt|le|gt|ge)\b/,
  property: /\.[A-Za-z_][A-Za-z0-9_.]*|\.(?=\s|-?\}\}|$)/,
  variable: /\$[A-Za-z0-9_]*/,
  number: /\b(?:0x[\da-fA-F]+|\d+(?:\.\d+)?)\b/,
  operator: /:=|\|/,
  punctuation: /[(),]/,
};

const goTemplateGrammar: Grammar = {
  comment: { pattern: /\{\{-?\s*\/\*[\s\S]*?\*\/\s*-?\}\}/g },
  "template-tag": {
    pattern:
      /\{\{-?(?:"(?:\\[\s\S]|[^"\\])*"|`[^`]*`|\}(?!\})|[^}"`])*?-?\}\}/g,
    inside: goTemplateInner,
  },
  error: /\{\{-?|-?\}\}/,
};

const globGrammar: Grammar = {
  keyword: /^!/,
  variable: /\*\*|\*|\?|\[[^\]]+\]/,
  punctuation: /[/\\]/,
};

const PRISM_GRAMMARS: Partial<Record<HighlightMode, Grammar>> = {
  json: languages.json,
  "go-template": goTemplateGrammar,
  "env-entry": envEntryGrammar,
  flag: flagGrammar,
  uri: uriGrammar,
  glob: globGrammar,
};

/**
 * Tokenizes text into a lossless, coalesced stream of semantic tokens.
 * Secret expansion is composed orthogonally via mask-and-splice using
 * secrets.ts so secret syntax and error spans match internal/secret/secret.go.
 */
export function tokenize(
  text: string,
  mode: HighlightMode,
  options?: { secrets?: boolean },
): HighlightToken[] {
  if (!text) return [];

  const baseHost = (s: string): HighlightToken[] => {
    if (mode === "bash-template") {
      // Only flag unclosed opening delimiters as errors inside bash so literal
      // JSON or nested bash `${a:-${b}}` closing braces stay valid shell text.
      const spans = extractPrismSpans(
        s,
        goTemplateGrammar,
        (type, slice) => type !== "error" || slice.startsWith("{{"),
      );
      return embedSpans(s, spans, (masked) =>
        flattenStream(tokenizeText(masked, languages.bash)),
      );
    }
    const grammar = PRISM_GRAMMARS[mode];
    return grammar
      ? flattenStream(tokenizeText(s, grammar))
      : [{ kind: "plain", text: s }];
  };

  const withSecrets = options?.secrets || mode === "secret-ref";
  if (!withSecrets) return baseHost(text);

  const secretSpans = scanSecretSpans(text).map<TextSpan>((s) => ({
    start: s.start,
    end: s.end,
    tokens: [
      {
        kind: s.kind === "escape" ? "punctuation" : s.kind,
        text: text.slice(s.start, s.end),
      },
    ],
  }));
  return embedSpans(text, secretSpans, baseHost);
}

/** Reports whether a Go template string contains unmatched {{ or }} delimiters. */
export function hasUnclosedGoTemplate(text: string | undefined): boolean {
  if (!text || (!text.includes("{{") && !text.includes("}}"))) {
    return false;
  }
  return tokenize(text, "go-template").some((t) => t.kind === "error");
}
