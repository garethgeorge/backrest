import 'dotenv/config';
import { GoogleGenerativeAI, SchemaType, type ResponseSchema } from '@google/generative-ai';
import {
  loadProjectFromDirectory,
  selectBundleNested,
  upsertBundleNested,
  saveProjectToDirectory,
} from '@inlang/sdk';
import { openRepository } from '@lix-js/client';
import fs from 'node:fs';
import nodeFs from 'node:fs/promises';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { randomUUID } from 'node:crypto';
import * as readline from 'node:readline';

// ─── Config & CLI ────────────────────────────────────────────────────────────

const PROJECT_PATH = './project.inlang';
const DEFAULT_MODEL = 'gemini-4-hydrogen';
const DEFAULT_BATCH_SIZE = 80;
const DEFAULT_CONCURRENCY = 4;
const MAX_RETRIES = 5;
const REQUEST_TIMEOUT_MS = 120_000;

const LOCALE_GUIDANCE: Record<string, string> = {
  zh: 'Use Simplified Chinese (Mainland China) software/IT terminology consistently.',
  'zh-TW':
    'Use strictly Traditional Chinese characters and Taiwan software/IT terminology (e.g. 檔案, 預設, 伺服器, 儲存庫, 排程, 快照, 保留策略, 權限). Never mix in Simplified Chinese characters or Mainland vocabulary (such as 文件, 默认, 服务器, 仓库).',
  'zh-HK':
    'Use strictly Traditional Chinese characters and Hong Kong software/IT terminology (e.g. 檔案, 預設, 伺服器, 儲存庫, 計劃, 快照, 保留策略, 權限). Never mix in Simplified Chinese characters.',
};

const GLOSSARY_ANCHOR_KEYS = [
  'app_menu_dashboard',
  'app_menu_plans',
  'app_menu_repos',
  'app_menu_settings',
  'app_breadcrumb_plan',
  'add_plan_modal_field_repository',
  'add_plan_modal_schedule',
  'add_plan_modal_retention',
  'add_repo_modal_hooks',
  'plan_button_backup',
  'repo_button_index',
  'repo_button_stats',
  'op_type_backup',
  'op_type_snapshot',
  'op_type_forget',
  'op_type_prune',
  'op_type_check',
  'op_type_restore',
  'op_type_run_command',
  'dashboard_card_snapshots',
] as const;

interface CliOptions {
  mode: 'translate' | 'reprocess';
  autoApprove: boolean;
  model: string;
  batchSize: number;
  concurrency: number;
  langs?: string[];
  dryRun: boolean;
  help: boolean;
}

const LOCALE_NAMES: Record<string, string> = {
  ar: 'Arabic',
  bn: 'Bengali',
  de: 'German',
  en: 'English',
  es: 'Spanish',
  fr: 'French',
  hi: 'Hindi',
  id: 'Indonesian',
  it: 'Italian',
  ja: 'Japanese',
  ko: 'Korean',
  pl: 'Polish',
  pt: 'Portuguese',
  ru: 'Russian',
  zh: 'Simplified Chinese',
  'zh-TW': 'Traditional Chinese (Taiwan)',
  'zh-HK': 'Traditional Chinese (Hong Kong)',
};

const localeDisplayNames = new Intl.DisplayNames(['en'], { type: 'language' });

function formatLangForPrompt(lang: string): string {
  const known = LOCALE_NAMES[lang];
  if (known) return `${lang} (${known})`;
  try {
    const resolved = localeDisplayNames.of(lang);
    if (resolved && resolved !== lang) return `${lang} (${resolved})`;
  } catch {
    // Ignore malformed tags and fall back to the raw tag.
  }
  return lang;
}

function parsePositiveInt(raw: string, flagName: string): number {
  const parsed = Number(raw);
  if (!Number.isInteger(parsed) || parsed <= 0) {
    throw new Error(`Invalid value for ${flagName}: '${raw}' (expected a positive integer).`);
  }
  return parsed;
}

function printUsage(): void {
  console.log(`Usage: tsx scripts/translate-gemini.ts [options]

Options:
  --reprocess           Review existing translations and interactively approve changes
  -y, --yes, --auto-approve
                        Automatically accept suggested changes in --reprocess mode (env: AUTO_APPROVE=1)
  --model=<name>        Gemini model to use (default: ${DEFAULT_MODEL}, env: GEMINI_MODEL)
  --lang=<codes>        Comma-separated target locale codes to process (e.g. --lang=de,zh)
  --batch-size=<n>      Strings per API batch (default: ${DEFAULT_BATCH_SIZE}, env: BATCH_SIZE)
  --concurrency=<n>     Max concurrent API requests (default: ${DEFAULT_CONCURRENCY}, env: CONCURRENCY)
  --dry-run             Inspect missing/existing item & batch counts without calling Gemini
  -h, --help            Show this help message
`);
}

function parseCliOptions(argv: string[]): CliOptions {
  const envAutoApprove = process.env.AUTO_APPROVE?.trim().toLowerCase();
  const opts: CliOptions = {
    mode: 'translate',
    autoApprove: envAutoApprove === '1' || envAutoApprove === 'true',
    model: process.env.GEMINI_MODEL?.trim() || DEFAULT_MODEL,
    batchSize: process.env.BATCH_SIZE
      ? parsePositiveInt(process.env.BATCH_SIZE, 'BATCH_SIZE')
      : DEFAULT_BATCH_SIZE,
    concurrency: process.env.CONCURRENCY
      ? parsePositiveInt(process.env.CONCURRENCY, 'CONCURRENCY')
      : DEFAULT_CONCURRENCY,
    dryRun: false,
    help: false,
  };

  const readFlagValue = (args: string[], index: number, flag: string): [string, number] => {
    const arg = args[index];
    if (arg.startsWith(`${flag}=`)) {
      return [arg.slice(flag.length + 1), index];
    }
    const next = args[index + 1];
    if (!next || next.startsWith('-')) {
      throw new Error(`Missing value for ${flag}.`);
    }
    return [next, index + 1];
  };

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--') continue;
    if (arg === '--help' || arg === '-h') {
      opts.help = true;
    } else if (arg === '--reprocess') {
      opts.mode = 'reprocess';
    } else if (arg === '--auto-approve' || arg === '--yes' || arg === '-y') {
      opts.autoApprove = true;
    } else if (arg === '--dry-run') {
      opts.dryRun = true;
    } else if (arg === '--model' || arg.startsWith('--model=')) {
      const [val, nextIdx] = readFlagValue(argv, i, '--model');
      if (!val.trim()) throw new Error('Missing value for --model.');
      opts.model = val.trim();
      i = nextIdx;
    } else if (arg === '--lang' || arg.startsWith('--lang=')) {
      const [val, nextIdx] = readFlagValue(argv, i, '--lang');
      const parsed = val
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      if (parsed.length === 0) throw new Error('Invalid empty value for --lang.');
      opts.langs = [...(opts.langs ?? []), ...parsed];
      i = nextIdx;
    } else if (arg === '--batch-size' || arg.startsWith('--batch-size=')) {
      const [val, nextIdx] = readFlagValue(argv, i, '--batch-size');
      opts.batchSize = parsePositiveInt(val, '--batch-size');
      i = nextIdx;
    } else if (arg === '--concurrency' || arg.startsWith('--concurrency=')) {
      const [val, nextIdx] = readFlagValue(argv, i, '--concurrency');
      opts.concurrency = parsePositiveInt(val, '--concurrency');
      i = nextIdx;
    } else {
      throw new Error(`Unknown option: ${arg}`);
    }
  }

  return opts;
}

const BACKREST_CONTEXT = `
Context about Backrest:
- Backrest is a web UI, orchestrator, and scheduler for the "restic" backup tool.
- Core operations:
  - "Backup": Creates point-in-time snapshots of configured files/directories.
  - "Snapshot": An immutable backup point in time with file/byte statistics and an interactive snapshot browser.
  - "Prune": Removes unused data packs from the repository to reclaim space (repacks).
  - "Forget": Applies snapshot retention policies (keep last N, keep hourly/daily/weekly/monthly/yearly buckets, or keep all) and deletes expired snapshot references.
  - "Check": Verifies repository integrity.
  - "Index Snapshots": Scans a repository and imports/refreshes snapshot metadata.
  - "Stats": Computes repository size, blob counts, and compression statistics.
  - "Restore": Restores files or directories from a snapshot.
  - "Run Command": Executes raw restic CLI commands against a repository.
- Configuration concepts:
  - "Repository" (or "Repo"): Storage backend configuration (Local, S3, B2, SFTP, Rclone), credentials, environment variables, extra flags, IO/CPU priority, prune/check/forget schedules, and hooks.
  - "Plan": A scheduled backup job linking source paths, exclude/iexclude patterns, cron/interval/max-frequency schedules, retention policies, backup flags, and hooks.
  - "Hooks": Lifecycle scripts or webhook notifications (Command, Slack, Discord, Gotify, Shoutrrr, Telegram, Healthchecks) fired on events such as Snapshot Start/End/Success/Error/Warning/Skipped, Any Error, and Prune/Check/Forget lifecycle events, with configurable error behaviors (ignore/continue, cancel, fatal).
  - "Multihost Sync" / "Peers": Pairing tokens, remote repositories, and permissions for synchronizing plans/state across Backrest instances.
  - UI areas: Summary Dashboard (30-day history strip, status pills, repo charts), Plan & Repo Operation Tree/List views, Snapshot Browser, and two-pane configuration modals.
`;

const SHARED_RULES = `
Rules:
1. Maintain every placeholder variable (e.g. {name}, {count}) verbatim inside braces {}. Do not rename, translate, split, drop, or invent placeholders.
2. Keep existing escape sequences intact and do not introduce extra backslash escapes.
3. Keep UI strings concise and match the English punctuation style (do not add trailing periods to button labels, navigation items, headings, or short status pills unless present in the source).
4. Use natural, consistent backup terminology in the target language. Keep well-established product/tool/protocol names ("Backrest", "restic", "rclone", "SFTP", "Cron", "Gotify", "Shoutrrr", "Slack", "Discord", "Telegram", "Healthchecks") and literal syntax/enum tokens (such as "KEY=VALUE", "CONDITION_*", CLI flags like "--no-lock") untranslated. Restic operation/API terms ("snapshot", "repository", "forget", "prune", "check") may be localized consistently in the target language or kept in English where standard in technical usage for that locale.
5. Do not add commentary or explanations inside translated strings; return strictly valid JSON matching the schema.
6. Use each item's 'id' as UI-slot context (e.g. '*_button_*' / action keys -> concise imperative verb; '*_label*' / '*_title*' / '*_header*' -> short noun phrase; '*_tooltip*' / '*_description*' / '*_hint*' -> complete sentence).
`;

const SYSTEM_INSTRUCTION = `You are a professional localization specialist translating the Backrest backup web UI.\n${BACKREST_CONTEXT}\n${SHARED_RULES}`;

// ─── Types ────────────────────────────────────────────────────────────────────

interface GlossaryEntry {
  en: string;
  current: string;
}

interface TranslationItem {
  id: string;
  sourceText: string;
  currentText?: string; // only set in reprocess mode
  bundle: any;
}

/** One batch of items for a single language, tagged with its position for logging. */
interface LangBatch {
  lang: string;
  batch: TranslationItem[];
  batchIndex: number;
  batchCount: number;
}

type TranslationResult = { id: string; translation: string };

type ReviewResult = {
  id: string;
  ok: boolean;
  newTranslation?: string | null;
  explanation?: string | null;
};

type Settled<R> = { ok: true; value: R } | { ok: false; error: unknown };

// ─── Schemas ──────────────────────────────────────────────────────────────────

const translationSchema: ResponseSchema = {
  type: SchemaType.ARRAY,
  items: {
    type: SchemaType.OBJECT,
    properties: {
      id: { type: SchemaType.STRING },
      translation: { type: SchemaType.STRING },
    },
    required: ['id', 'translation'],
  },
};

const reprocessSchema: ResponseSchema = {
  type: SchemaType.ARRAY,
  items: {
    type: SchemaType.OBJECT,
    properties: {
      id: { type: SchemaType.STRING },
      ok: { type: SchemaType.BOOLEAN },
      newTranslation: { type: SchemaType.STRING, nullable: true },
      explanation: { type: SchemaType.STRING, nullable: true },
    },
    required: ['id', 'ok'],
  },
};

// ─── Helpers ──────────────────────────────────────────────────────────────────

/** Split an array into fixed-size chunks. */
function chunk<T>(items: T[], size: number): T[][] {
  const out: T[][] = [];
  for (let i = 0; i < items.length; i += size) out.push(items.slice(i, i + size));
  return out;
}

/**
 * Build a flat, cross-language list of batches so the buffered iterator can keep
 * the API saturated across every target language at once (rather than draining
 * one language before starting the next).
 */
function buildWork(
  langs: string[],
  batchSize: number,
  getItems: (lang: string) => TranslationItem[],
  onEmpty: (lang: string) => void,
): LangBatch[] {
  const work: LangBatch[] = [];
  for (const lang of langs) {
    const items = getItems(lang);
    if (items.length === 0) {
      onEmpty(lang);
      continue;
    }
    // Sort by key prefix so related UI strings stay in the same batch for terminology consistency.
    const sorted = [...items].sort((a, b) => a.id.localeCompare(b.id));
    const batches = chunk(sorted, batchSize);
    batches.forEach((batch, batchIndex) =>
      work.push({ lang, batch, batchIndex, batchCount: batches.length }),
    );
  }
  return work;
}

/** Convert an inlang pattern array to a flat string (for display and prompts). */
function patternToText(pattern: any[]): string {
  return pattern
    .map((p) => {
      if (p.type === 'text') return p.value;
      if (p.type === 'expression') return `{${p.arg.name}}`;
      return '';
    })
    .join('');
}

/** Parse a flat string (possibly containing {var} placeholders) back to an inlang pattern. */
function parsePattern(text: string, allowedVariables?: Set<string>): any[] {
  return text
    .split(/({[^}]+})/g)
    .filter((p) => p !== '')
    .map((p) => {
      if (p.startsWith('{') && p.endsWith('}')) {
        const varName = p.slice(1, -1);
        if (!allowedVariables || allowedVariables.has(varName)) {
          return { type: 'expression', arg: { type: 'variable-reference', name: varName } };
        }
      }
      return { type: 'text', value: p };
    });
}

/** Extract `{name}` tokens matched by `parsePattern`. */
function extractPlaceholders(text: string): Set<string> {
  const vars = new Set<string>();
  const re = /\{([^{}]+)\}/g;
  let match: RegExpExecArray | null;
  while ((match = re.exec(text)) !== null) {
    vars.add(match[1]);
  }
  return vars;
}

/**
 * Validate a translated string against its source message and allowed variables.
 * Returns null if valid, or a short reason string if invalid.
 */
function validateTranslation(
  item: TranslationItem,
  translation: string,
  allowedVars?: Set<string>,
): string | null {
  if (item.sourceText.trim().length > 0 && translation.trim().length === 0) {
    return 'empty translation';
  }

  const targetPlaceholders = extractPlaceholders(translation);
  if (allowedVars) {
    for (const v of allowedVars) {
      if (!targetPlaceholders.has(v)) {
        return `missing placeholder {${v}}`;
      }
    }
  }

  const sourcePlaceholders = extractPlaceholders(item.sourceText);
  for (const p of targetPlaceholders) {
    if (!allowedVars?.has(p) && !sourcePlaceholders.has(p)) {
      return `unexpected placeholder {${p}}`;
    }
  }

  return null;
}

/** Extract an HTTP status code if attached to an API error. */
function getHttpStatus(err: any): number | undefined {
  if (typeof err?.status === 'number') return err.status;
  if (typeof err?.statusCode === 'number') return err.statusCode;
  return undefined;
}

/** Wait for `ms` milliseconds, or reject early if `signal` aborts. */
function sleepWithSignal(ms: number, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) {
    return Promise.reject(signal.reason ?? new Error('Aborted'));
  }
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal?.reason ?? new Error('Aborted'));
    };
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

/**
 * A buffered async iterator: applies `fn` to each item in `source` with up to
 * `concurrency` in-flight calls at once, yielding settled results in source order.
 */
async function* createBufferedIterator<T, R>(
  source: T[],
  concurrency: number,
  fn: (item: T, index: number) => Promise<R>,
  signal?: AbortSignal,
): AsyncGenerator<{ item: T; result: Settled<R>; index: number }> {
  const resolved = new Map<number, Settled<R>>();
  const inflight = new Set<number>();
  let nextToLaunch = 0;
  let nextToYield = 0;

  let wake: (() => void) | null = null;
  const signalWake = () => {
    const w = wake;
    wake = null;
    w?.();
  };

  const pump = () => {
    if (signal?.aborted) return;
    while (nextToLaunch < source.length && inflight.size < concurrency) {
      const i = nextToLaunch++;
      inflight.add(i);
      Promise.resolve()
        .then(() => fn(source[i], i))
        .then(
          (value) => resolved.set(i, { ok: true, value }),
          (error) => resolved.set(i, { ok: false, error }),
        )
        .finally(() => {
          inflight.delete(i);
          pump();
          signalWake();
        });
    }
  };

  pump();

  while (nextToYield < source.length) {
    if (resolved.has(nextToYield)) {
      const result = resolved.get(nextToYield)!;
      resolved.delete(nextToYield);
      yield { item: source[nextToYield], result, index: nextToYield };
      nextToYield++;
      continue;
    }
    if (signal?.aborted && !inflight.has(nextToYield)) {
      break;
    }
    await new Promise<void>((r) => (wake = r));
  }
}

// ─── GeminiClient ─────────────────────────────────────────────────────────────

class GeminiClient {
  private model: ReturnType<GoogleGenerativeAI['getGenerativeModel']>;

  constructor(apiKey: string, modelName: string) {
    const genAI = new GoogleGenerativeAI(apiKey);
    this.model = genAI.getGenerativeModel({
      model: modelName,
      systemInstruction: SYSTEM_INSTRUCTION,
    });
  }

  private async call<T>(prompt: string, schema: ResponseSchema, signal?: AbortSignal): Promise<T> {
    let lastErr: unknown;
    for (let attempt = 0; attempt <= MAX_RETRIES; attempt++) {
      if (signal?.aborted) {
        throw signal.reason ?? new Error('Aborted');
      }

      const attemptController = new AbortController();
      const onAbort = () => attemptController.abort(signal?.reason ?? new Error('Aborted'));
      signal?.addEventListener('abort', onAbort, { once: true });

      try {
        const result = await this.model.generateContent(
          {
            contents: [{ role: 'user', parts: [{ text: prompt }] }],
            generationConfig: {
              temperature: 0.1,
              responseMimeType: 'application/json',
              responseSchema: schema,
            },
          },
          {
            timeout: REQUEST_TIMEOUT_MS,
            signal: attemptController.signal,
          },
        );
        return JSON.parse(result.response.text()) as T;
      } catch (err: any) {
        lastErr = err;
        if (signal?.aborted) throw err;

        const status = getHttpStatus(err);
        if (status !== undefined && status >= 400 && status < 500 && status !== 429 && status !== 408) {
          throw err;
        }
        if (attempt === MAX_RETRIES) break;

        const retryAfterHeader = err?.response?.headers?.get?.('retry-after');
        const retryAfterSec = retryAfterHeader ? Number(retryAfterHeader) : NaN;
        const delay = Number.isFinite(retryAfterSec) && retryAfterSec > 0
          ? Math.min(60_000, retryAfterSec * 1_000)
          : Math.min(30_000, 1_000 * 2 ** attempt) * (0.5 + Math.random());

        const reason = status ? `HTTP ${status}` : (err?.message ?? String(err));
        console.error(
          `[gemini] Attempt ${attempt + 1}/${MAX_RETRIES + 1} failed (${reason}); retrying in ${Math.round(delay)}ms...`,
        );
        await sleepWithSignal(delay, signal);
      } finally {
        signal?.removeEventListener('abort', onAbort);
      }
    }
    throw lastErr;
  }

  private formatGuidanceAndGlossary(lang: string, glossary: GlossaryEntry[]): string {
    const sections: string[] = [];
    const note = LOCALE_GUIDANCE[lang];
    if (note) {
      sections.push(`Locale guidance for ${lang}:\n- ${note}`);
    }
    if (glossary.length > 0) {
      const lines = glossary.map((g) => `- "${g.en}" -> "${g.current}"`);
      sections.push(
        `Established terminology in this locale (stay consistent with these):\n${lines.join('\n')}`,
      );
    }
    return sections.length > 0 ? `\n${sections.join('\n\n')}\n` : '';
  }

  private translatePrompt(
    lang: string,
    items: TranslationItem[],
    glossary: GlossaryEntry[],
  ): string {
    const payload = items.map((item) => ({ id: item.id, text: item.sourceText }));
    const extras = this.formatGuidanceAndGlossary(lang, glossary);
    return `Translate the following Backrest UI strings to ${formatLangForPrompt(lang)}.
Return a JSON array containing one object per input item with 'id' and 'translation'.${extras}
Input:
${JSON.stringify(payload, null, 2)}`;
  }

  private reviewPrompt(
    lang: string,
    items: TranslationItem[],
    glossary: GlossaryEntry[],
  ): string {
    const payload = items.map((item) => ({
      id: item.id,
      english: item.sourceText,
      current: item.currentText!,
    }));
    const extras = this.formatGuidanceAndGlossary(lang, glossary);
    return `Review these existing ${formatLangForPrompt(lang)} translations for accuracy, terminology consistency, UI conciseness, and placeholder preservation.
Avoid translation churn: if a translation is already accurate and natural, keep it by returning { "id": "...", "ok": true }.
Do not flip-flop between localized terms and English restic terms (e.g., Snapshot, Repository, Prune, Forget, Check) when the existing translation is already clear and consistent with the locale's established terminology.
Only propose a replacement when there is a meaningful accuracy, terminology, formatting, or placeholder issue, returning { "id": "...", "ok": false, "newTranslation": "...", "explanation": "..." } with an English explanation for the reviewer.${extras}
Input:
${JSON.stringify(payload, null, 2)}`;
  }

  async translateBatch(
    lang: string,
    items: TranslationItem[],
    glossary: GlossaryEntry[],
    signal?: AbortSignal,
  ): Promise<TranslationResult[]> {
    return this.call<TranslationResult[]>(
      this.translatePrompt(lang, items, glossary),
      translationSchema,
      signal,
    );
  }

  async reviewBatch(
    lang: string,
    items: TranslationItem[],
    glossary: GlossaryEntry[],
    signal?: AbortSignal,
  ): Promise<ReviewResult[]> {
    return this.call<ReviewResult[]>(
      this.reviewPrompt(lang, items, glossary),
      reprocessSchema,
      signal,
    );
  }
}

// ─── TranslationProject ───────────────────────────────────────────────────────

class TranslationProject {
  private project: any | null = null;
  private _bundles: any[] = [];
  private _sourceLang = 'en';
  private _targetLangs: string[] = [];
  private _bundleVars = new Map<string, Set<string>>();
  private _dirty = false;
  // Serializes DB writes (updateBundle) against disk saves so a timer-driven
  // save never reads the DB mid-write.
  private _lock: Promise<void> = Promise.resolve();

  private withLock<T>(fn: () => Promise<T>): Promise<T> {
    const run = this._lock.then(fn, fn);
    this._lock = run.then(
      () => undefined,
      () => undefined,
    );
    return run;
  }

  async load(projectPath: string): Promise<void> {
    const repo = await openRepository(pathToFileURL(path.resolve(process.cwd())).href, {
      nodeishFs: fs as any,
    });
    this.project = await loadProjectFromDirectory({
      path: path.resolve(process.cwd(), projectPath),
      fs: fs as any,
      repo,
    } as any);

    const errors = await this.project.errors.get();
    if (errors.length > 0) {
      console.error('Project errors:', errors);
      process.exit(1);
    }

    const settings = (await this.project.settings.get()) as {
      baseLocale?: string;
      locales?: string[];
      sourceLanguageTag?: string;
      languageTags?: string[];
    };
    this._sourceLang = settings.baseLocale || settings.sourceLanguageTag || 'en';
    const configuredLocales = settings.locales || settings.languageTags || [];
    this._targetLangs = configuredLocales.filter((tag) => tag !== this._sourceLang);
    this._bundles = await selectBundleNested(this.project.db).execute();

    // Precompute variable sets for each bundle from the source message.
    for (const bundle of this._bundles) {
      const sourceMsg = bundle.messages.find((m: any) => m.locale === this._sourceLang);
      if (sourceMsg?.variants[0]) {
        const vars = new Set<string>();
        for (const node of sourceMsg.variants[0].pattern) {
          if (node.type === 'expression' && node.arg?.type === 'variable-reference') {
            vars.add(node.arg.name);
          }
        }
        this._bundleVars.set(bundle.id, vars);
      }
    }
  }

  get sourceLang(): string {
    return this._sourceLang;
  }
  get targetLangs(): string[] {
    return this._targetLangs;
  }

  /** Returns items that need translation (no target message exists yet). */
  getMissingItems(targetLang: string): TranslationItem[] {
    const items: TranslationItem[] = [];
    for (const bundle of this._bundles) {
      const sourceMsg = bundle.messages.find((m: any) => m.locale === this._sourceLang);
      if (!sourceMsg?.variants[0]) continue;
      const targetMsg = bundle.messages.find((m: any) => m.locale === targetLang);
      if (targetMsg) continue;

      items.push({
        id: bundle.id,
        sourceText: patternToText(sourceMsg.variants[0].pattern),
        bundle,
      });
    }
    return items;
  }

  /** Returns items that have an existing translation (for review/reprocess mode). */
  getExistingItems(targetLang: string): TranslationItem[] {
    const items: TranslationItem[] = [];
    for (const bundle of this._bundles) {
      const sourceMsg = bundle.messages.find((m: any) => m.locale === this._sourceLang);
      if (!sourceMsg?.variants[0]) continue;
      const targetMsg = bundle.messages.find((m: any) => m.locale === targetLang);
      if (!targetMsg?.variants[0]) continue;

      const currentText = patternToText(targetMsg.variants[0].pattern);
      if (!currentText) continue;

      items.push({
        id: bundle.id,
        sourceText: patternToText(sourceMsg.variants[0].pattern),
        currentText,
        bundle,
      });
    }
    return items;
  }

  /** Collects core already-translated terms for a locale so batches stay terminology-consistent. */
  getGlossary(targetLang: string): GlossaryEntry[] {
    const byId = new Map(this._bundles.map((b) => [b.id, b]));
    const glossary: GlossaryEntry[] = [];
    for (const key of GLOSSARY_ANCHOR_KEYS) {
      const bundle = byId.get(key);
      if (!bundle) continue;
      const sourceMsg = bundle.messages.find((m: any) => m.locale === this._sourceLang);
      const targetMsg = bundle.messages.find((m: any) => m.locale === targetLang);
      if (!sourceMsg?.variants[0] || !targetMsg?.variants[0]) continue;
      const en = patternToText(sourceMsg.variants[0].pattern);
      const current = patternToText(targetMsg.variants[0].pattern);
      if (en && current) {
        glossary.push({ en, current });
      }
    }
    return glossary;
  }

  allowedVars(bundleId: string): Set<string> | undefined {
    return this._bundleVars.get(bundleId);
  }

  async updateBundle(bundle: any, lang: string, text: string): Promise<void> {
    const allowedVars = this._bundleVars.get(bundle.id);
    const pattern = parsePattern(text, allowedVars);
    const messageId = randomUUID();
    const variantId = randomUUID();

    const newMessage = {
      id: messageId,
      bundleId: bundle.id,
      locale: lang,
      selectors: [],
      variants: [{ id: variantId, messageId, matches: [], pattern }],
    };

    const newBundle = {
      ...bundle,
      messages: [...bundle.messages.filter((m: any) => m.locale !== lang), newMessage],
    };

    // Mutate the local reference so subsequent passes see the updated message.
    bundle.messages = newBundle.messages;

    await this.withLock(() => upsertBundleNested(this.project!.db, newBundle));
    this._dirty = true;
  }

  async save(projectPath: string): Promise<void> {
    await this.withLock(() =>
      saveProjectToDirectory({
        fs: nodeFs,
        project: this.project!,
        path: path.resolve(process.cwd(), projectPath),
      }),
    );
  }

  /** Saves to disk only if there are unsaved edits. Returns true if it saved. */
  async saveIfDirty(projectPath: string): Promise<boolean> {
    if (!this._dirty) return false;
    this._dirty = false;
    try {
      await this.save(projectPath);
      return true;
    } catch (err) {
      this._dirty = true; // leave dirty so the next tick/save retries
      throw err;
    }
  }
}

// ─── UserReviewer ─────────────────────────────────────────────────────────────

class UserReviewer {
  private rl: readline.Interface;

  constructor(onInterrupt?: () => void) {
    this.rl = readline.createInterface({ input: process.stdin, output: process.stdout });
    if (onInterrupt) {
      this.rl.on('SIGINT', onInterrupt);
    }
  }

  private ask(query: string, signal?: AbortSignal): Promise<string | null> {
    if (signal?.aborted) return Promise.resolve(null);
    return new Promise((resolve) => {
      const onAbort = () => resolve(null);
      signal?.addEventListener('abort', onAbort, { once: true });
      this.rl.question(query, (answer) => {
        signal?.removeEventListener('abort', onAbort);
        resolve(answer);
      });
    });
  }

  async promptReview(
    lang: string,
    item: TranslationItem,
    suggestion: string,
    explanation: string,
    signal?: AbortSignal,
  ): Promise<'accept' | 'skip' | 'all' | 'quit'> {
    const dashes = '─'.repeat(Math.max(1, 40 - lang.length));
    console.log(`\n┌─ Review Required [${lang}] ${dashes}`);
    console.log(`│  Key       : ${item.id}`);
    console.log(`│  English   : ${item.sourceText}`);
    console.log(`│  Current   : ${item.currentText}`);
    console.log(`│  Suggestion: ${suggestion}`);
    console.log(`│  Reason    : ${explanation}`);
    console.log(`└${'─'.repeat(48)}`);

    const raw = await this.ask('  Accept change? (y/N/a/q): ', signal);
    if (raw === null) return 'quit';
    const answer = raw.trim().toLowerCase();
    if (answer === 'q' || answer === 'quit') return 'quit';
    if (answer === 'a' || answer === 'all') return 'all';
    if (answer === 'y' || answer === 'yes') return 'accept';
    return 'skip';
  }

  close(): void {
    this.rl.close();
  }
}

// ─── Main ─────────────────────────────────────────────────────────────────────

interface RunStats {
  updated: number;
  skippedInvalid: number;
  missingFromResponse: number;
  skippedByReviewer: number;
  failedBatches: number;
  stoppedEarly: boolean;
}

async function runTranslate(
  gemini: GeminiClient,
  project: TranslationProject,
  langs: string[],
  opts: CliOptions,
  signal: AbortSignal,
): Promise<RunStats> {
  const stats: RunStats = {
    updated: 0,
    skippedInvalid: 0,
    missingFromResponse: 0,
    skippedByReviewer: 0,
    failedBatches: 0,
    stoppedEarly: false,
  };

  const work = buildWork(
    langs,
    opts.batchSize,
    (lang) => project.getMissingItems(lang),
    (lang) => console.error(`[${lang}] Nothing to translate. Skipping.`),
  );
  if (work.length === 0) {
    console.log('Nothing to translate.');
    return stats;
  }
  console.error(`${work.length} batches to translate across ${langs.length} language(s).`);

  const glossaryByLang = new Map(langs.map((l) => [l, project.getGlossary(l)]));

  for await (const { item: w, result } of createBufferedIterator(
    work,
    opts.concurrency,
    async (batchItem) => {
      process.stderr.write(
        `[${batchItem.lang}] Fetching batch ${batchItem.batchIndex + 1}/${batchItem.batchCount}...\n`,
      );
      return await gemini.translateBatch(
        batchItem.lang,
        batchItem.batch,
        glossaryByLang.get(batchItem.lang) ?? [],
        signal,
      );
    },
    signal,
  )) {
    if (!result.ok) {
      if (!signal.aborted) {
        stats.failedBatches++;
        console.error(
          `\n[${w.lang}] ERROR: batch ${w.batchIndex + 1}/${w.batchCount} failed: ${(result.error as any)?.message ?? result.error}`,
        );
      } else {
        stats.stoppedEarly = true;
      }
      continue;
    }

    if (!Array.isArray(result.value)) {
      stats.failedBatches++;
      console.error(`[${w.lang}] ERROR: batch ${w.batchIndex + 1}/${w.batchCount} returned non-array JSON.`);
      continue;
    }

    const expectedById = new Map(w.batch.map((i) => [i.id, i]));
    const seenIds = new Set<string>();

    for (const trans of result.value) {
      if (!trans || typeof trans.id !== 'string' || typeof trans.translation !== 'string') {
        stats.skippedInvalid++;
        console.error(`[${w.lang}] Warning: Gemini returned malformed entry, skipping.`);
        continue;
      }
      const item = expectedById.get(trans.id);
      if (!item) {
        stats.skippedInvalid++;
        console.error(`[${w.lang}] Warning: Gemini returned unknown id '${trans.id}', skipping.`);
        continue;
      }
      if (seenIds.has(trans.id)) {
        continue;
      }
      seenIds.add(trans.id);

      const errReason = validateTranslation(item, trans.translation, project.allowedVars(item.id));
      if (errReason) {
        stats.skippedInvalid++;
        console.error(`[${w.lang}] Warning: invalid translation for '${item.id}' (${errReason}), skipping.`);
        continue;
      }

      await project.updateBundle(item.bundle, w.lang, trans.translation);
      console.log(`[${w.lang}] ✓ ${item.id}`);
      stats.updated++;
    }

    for (const item of w.batch) {
      if (!seenIds.has(item.id)) {
        stats.missingFromResponse++;
        console.error(`[${w.lang}] Warning: Gemini omitted '${item.id}' in batch ${w.batchIndex + 1}.`);
      }
    }
  }

  if (signal.aborted) stats.stoppedEarly = true;
  console.log(
    `\nTranslation complete. ${stats.updated} translated, ${stats.skippedInvalid} invalid/unknown skipped, ${stats.missingFromResponse} omitted by model, ${stats.failedBatches} failed batch(es).`,
  );
  return stats;
}

async function runReprocess(
  gemini: GeminiClient,
  project: TranslationProject,
  reviewer: UserReviewer | null,
  langs: string[],
  opts: CliOptions,
  signal: AbortSignal,
): Promise<RunStats> {
  const stats: RunStats = {
    updated: 0,
    skippedInvalid: 0,
    missingFromResponse: 0,
    skippedByReviewer: 0,
    failedBatches: 0,
    stoppedEarly: false,
  };
  let autoApprove = opts.autoApprove || reviewer === null;

  const work = buildWork(
    langs,
    opts.batchSize,
    (lang) => project.getExistingItems(lang),
    (lang) => console.error(`[${lang}] No existing translations found. Skipping.`),
  );
  if (work.length === 0) {
    console.log('No existing translations to review.');
    return stats;
  }
  console.error(`Reviewing ${work.length} batches across ${langs.length} language(s).`);

  const glossaryByLang = new Map(langs.map((l) => [l, project.getGlossary(l)]));

  for await (const { item: w, result } of createBufferedIterator(
    work,
    opts.concurrency,
    async (batchItem) => {
      process.stderr.write(
        `[${batchItem.lang}] Fetching review for batch ${batchItem.batchIndex + 1}/${batchItem.batchCount}...\n`,
      );
      return await gemini.reviewBatch(
        batchItem.lang,
        batchItem.batch,
        glossaryByLang.get(batchItem.lang) ?? [],
        signal,
      );
    },
    signal,
  )) {
    if (!result.ok) {
      if (!signal.aborted) {
        stats.failedBatches++;
        console.error(
          `\n[${w.lang}] ERROR: batch ${w.batchIndex + 1}/${w.batchCount} failed: ${(result.error as any)?.message ?? result.error}`,
        );
      } else {
        stats.stoppedEarly = true;
      }
      continue;
    }

    if (!Array.isArray(result.value)) {
      stats.failedBatches++;
      console.error(`[${w.lang}] ERROR: batch ${w.batchIndex + 1}/${w.batchCount} returned non-array JSON.`);
      continue;
    }

    const expectedById = new Map(w.batch.map((i) => [i.id, i]));
    const seenIds = new Set<string>();
    const suggestions: Array<{ item: TranslationItem; newTranslation: string; explanation: string }> = [];

    for (const review of result.value) {
      if (!review || typeof review.id !== 'string') {
        stats.skippedInvalid++;
        continue;
      }
      const item = expectedById.get(review.id);
      if (!item) {
        stats.skippedInvalid++;
        console.error(`[${w.lang}] Warning: Gemini returned unknown id '${review.id}', skipping.`);
        continue;
      }
      if (seenIds.has(review.id)) continue;
      seenIds.add(review.id);

      const proposed = review.newTranslation?.trim() ? review.newTranslation : '';
      if (review.ok || !proposed || proposed === item.currentText) {
        continue;
      }

      const errReason = validateTranslation(item, proposed, project.allowedVars(item.id));
      if (errReason) {
        stats.skippedInvalid++;
        console.error(
          `[${w.lang}] Warning: ignoring invalid suggestion for '${item.id}' (${errReason}).`,
        );
        continue;
      }

      suggestions.push({
        item,
        newTranslation: proposed,
        explanation: review.explanation?.trim() || 'No explanation provided.',
      });
    }

    for (const item of w.batch) {
      if (!seenIds.has(item.id)) {
        stats.missingFromResponse++;
      }
    }

    if (suggestions.length === 0) {
      process.stderr.write(
        `[${w.lang}] Batch ${w.batchIndex + 1}/${w.batchCount}: all translations OK.\n`,
      );
      continue;
    }

    process.stderr.write(
      `[${w.lang}] Batch ${w.batchIndex + 1}/${w.batchCount}: ${suggestions.length} suggestion(s) ${autoApprove ? 'auto-applying...' : 'to review.'}\n`,
    );

    let quitRequested = false;
    for (const review of suggestions) {
      if (signal.aborted) {
        quitRequested = true;
        stats.stoppedEarly = true;
        break;
      }

      if (autoApprove) {
        await project.updateBundle(review.item.bundle, w.lang, review.newTranslation);
        console.log(`[${w.lang}] ✓ ${review.item.id}`);
        console.log(`  - ${review.item.currentText}`);
        console.log(`  + ${review.newTranslation}`);
        console.log(`  # ${review.explanation}`);
        stats.updated++;
        continue;
      }

      const decision = await reviewer!.promptReview(
        w.lang,
        review.item,
        review.newTranslation,
        review.explanation,
        signal,
      );
      if (decision === 'quit') {
        quitRequested = true;
        stats.stoppedEarly = true;
        break;
      }
      if (decision === 'all') {
        autoApprove = true;
        await project.updateBundle(review.item.bundle, w.lang, review.newTranslation);
        console.log('  → Updated (auto-approve enabled for remaining suggestions).');
        stats.updated++;
        continue;
      }
      if (decision === 'accept') {
        await project.updateBundle(review.item.bundle, w.lang, review.newTranslation);
        console.log('  → Updated.');
        stats.updated++;
      } else {
        console.log('  → Skipped.');
        stats.skippedByReviewer++;
      }
    }

    if (quitRequested) {
      break;
    }
  }

  if (signal.aborted) stats.stoppedEarly = true;
  console.log(
    `\nReview complete. ${stats.updated} accepted, ${stats.skippedByReviewer} skipped, ${stats.skippedInvalid} invalid skipped, ${stats.failedBatches} failed batch(es).`,
  );
  return stats;
}

function runDrySummary(project: TranslationProject, langs: string[], opts: CliOptions): void {
  let totalItems = 0;
  let totalBatches = 0;
  const approveNote = opts.mode === 'reprocess' ? `, autoApprove=${opts.autoApprove}` : '';
  console.log(`Dry run (mode=${opts.mode}, model=${opts.model}, batchSize=${opts.batchSize}, concurrency=${opts.concurrency}${approveNote}):`);
  for (const lang of langs) {
    const items =
      opts.mode === 'reprocess' ? project.getExistingItems(lang) : project.getMissingItems(lang);
    const batches = Math.ceil(items.length / opts.batchSize);
    totalItems += items.length;
    totalBatches += batches;
    console.log(`  [${lang}] ${items.length} string(s) in ${batches} batch(es)`);
  }
  console.log(`Total: ${totalItems} string(s), ${totalBatches} batch(es) across ${langs.length} locale(s).`);
}

async function main() {
  let opts: CliOptions;
  try {
    opts = parseCliOptions(process.argv.slice(2));
  } catch (err: any) {
    console.error(`Error: ${err.message}\n`);
    printUsage();
    process.exit(1);
  }

  if (opts.help) {
    printUsage();
    process.exit(0);
  }

  if (!opts.dryRun && !process.env.GEMINI_API_KEY) {
    console.error('Error: GEMINI_API_KEY environment variable is not set.');
    process.exit(1);
  }

  const project = new TranslationProject();

  const modeFlags = [
    opts.mode === 'reprocess' && opts.autoApprove ? 'auto-approve' : null,
    opts.dryRun ? 'dry-run' : null,
  ]
    .filter(Boolean)
    .join(', ');
  console.error(`Mode: ${opts.mode}${modeFlags ? ` (${modeFlags})` : ''}, Model: ${opts.model}`);
  console.error('Loading project...');
  await project.load(PROJECT_PATH);

  let targetLangs = project.targetLangs;
  if (opts.langs) {
    const available = new Set(project.targetLangs);
    const unknown = opts.langs.filter((l) => !available.has(l));
    if (unknown.length > 0) {
      console.error(
        `Error: unknown target locale(s): ${unknown.join(', ')}. Available: ${project.targetLangs.join(', ')}`,
      );
      process.exit(1);
    }
    const requested = new Set(opts.langs);
    targetLangs = project.targetLangs.filter((l) => requested.has(l));
  }

  if (targetLangs.length === 0) {
    console.log('No target languages configured. Nothing to do.');
    process.exit(0);
  }

  console.error(`Source: ${project.sourceLang} → Targets: ${targetLangs.join(', ')}`);

  if (opts.dryRun) {
    runDrySummary(project, targetLangs, opts);
    process.exit(0);
  }

  const gemini = new GeminiClient(process.env.GEMINI_API_KEY!, opts.model);
  const controller = new AbortController();
  let signalReceived: NodeJS.Signals | null = null;

  const onSignal = (sig: NodeJS.Signals) => {
    if (signalReceived) {
      console.error(`\nReceived ${sig} again; exiting immediately.`);
      process.exit(sig === 'SIGINT' ? 130 : 143);
    }
    signalReceived = sig;
    console.error(`\nReceived ${sig}; aborting pending requests and saving progress...`);
    controller.abort(new Error(`Interrupted by ${sig}`));
  };
  process.on('SIGINT', onSignal);
  process.on('SIGTERM', onSignal);

  // Periodically flush new edits to disk so an interrupted long run isn't lost.
  const autosave = setInterval(() => {
    project
      .saveIfDirty(PROJECT_PATH)
      .then((saved) => saved && console.error('[autosave] saved.'))
      .catch((err) => console.error(`[autosave] failed: ${err.message}`));
  }, 60_000);
  autosave.unref();

  let stats: RunStats | undefined;
  try {
    if (opts.mode === 'reprocess') {
      const reviewer = opts.autoApprove ? null : new UserReviewer(() => onSignal('SIGINT'));
      try {
        stats = await runReprocess(gemini, project, reviewer, targetLangs, opts, controller.signal);
      } finally {
        reviewer?.close();
      }
    } else {
      stats = await runTranslate(gemini, project, targetLangs, opts, controller.signal);
    }
  } finally {
    clearInterval(autosave);
    process.off('SIGINT', onSignal);
    process.off('SIGTERM', onSignal);
    console.error('Saving project to disk...');
    await project.saveIfDirty(PROJECT_PATH);
    console.error('Done.');
  }

  if (signalReceived) {
    process.exit(signalReceived === 'SIGINT' ? 130 : 143);
  }
  if (stats && stats.failedBatches > 0) {
    process.exit(1);
  }
  process.exit(0);
}

main().catch((err) => {
  console.error('Fatal error:', err);
  process.exit(1);
});
