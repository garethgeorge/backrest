export function debounce<T extends (...args: any[]) => void>(
  func: T,
  wait: number,
  options: { maxWait?: number; trailing?: boolean } = {},
): T & { cancel: () => void } {
  let timeoutId: any | null = null;
  let maxWaitTimeoutId: any | null = null;
  let lastArgs: any[] | null = null;
  let lastThis: any | null = null;
  let lastCallTime: number | null = null;

  const invoke = () => {
    if (timeoutId) {
      clearTimeout(timeoutId);
      timeoutId = null;
    }
    if (maxWaitTimeoutId) {
      clearTimeout(maxWaitTimeoutId);
      maxWaitTimeoutId = null;
    }
    if (lastArgs) {
      func.apply(lastThis, lastArgs);
      lastArgs = null;
      lastThis = null;
    }
  };

  const debounced = function (this: any, ...args: any[]) {
    // eslint-disable-next-line @typescript-eslint/no-this-alias
    lastThis = this;
    lastArgs = args;
    lastCallTime = Date.now();

    if (timeoutId) {
      clearTimeout(timeoutId);
    }

    timeoutId = setTimeout(invoke, wait);

    if (options.maxWait && !maxWaitTimeoutId) {
      maxWaitTimeoutId = setTimeout(invoke, options.maxWait);
    }
  } as T & { cancel: () => void };

  debounced.cancel = () => {
    if (timeoutId) {
      clearTimeout(timeoutId);
      timeoutId = null;
    }
    if (maxWaitTimeoutId) {
      clearTimeout(maxWaitTimeoutId);
      maxWaitTimeoutId = null;
    }
  };

  return debounced;
}

export function groupBy<T>(
  array: T[],
  iteratee: (item: T) => string | number,
): Record<string, T[]> {
  const result: Record<string, T[]> = {};
  for (const item of array) {
    const key = iteratee(item);
    if (!result[key]) {
      result[key] = [];
    }
    result[key].push(item);
  }
  return result;
}

export function keyBy<T>(
  array: T[],
  iteratee: (item: T) => string | number,
): Record<string, T> {
  const result: Record<string, T> = {};
  for (const item of array) {
    const key = iteratee(item);
    result[key] = item;
  }
  return result;
}

const naturalCollator = new Intl.Collator(undefined, {
  numeric: true,
  sensitivity: "base",
});

/**
 * Compares two names in "natural" order, i.e. runs of digits are compared by
 * numeric value ("file2" sorts before "file10"). Names that only differ in
 * case or accents fall back to a plain code unit comparison so the order is
 * deterministic.
 */
export function naturalCompare(a: string, b: string): number {
  const c = naturalCollator.compare(a, b);
  if (c !== 0) return c;
  return a < b ? -1 : a > b ? 1 : 0;
}

// regex allows alphanumeric, underscore, dash, and dot
// this should be kept in sync with values permitted by SanitizeID on the backend
export const namePattern = /^[a-zA-Z0-9_\-\.]+$/;

/** Reads a nested property at `path`, returning `undefined` if any segment is missing or nullish. */
export function getAtPath(obj: unknown, path: readonly string[]): any {
  let curr: any = obj;
  for (const key of path) {
    if (curr == null || typeof curr !== "object") return undefined;
    curr = curr[key];
  }
  return curr;
}

/** Immutably updates `obj` at `path`, cloning every container along the path. */
export function setAtPath<T>(
  obj: T,
  path: readonly string[],
  value: unknown,
): T {
  if (path.length === 0) return value as T;
  const [head, ...rest] = path;
  const src =
    obj != null && typeof obj === "object"
      ? (obj as Record<string, any>)
      : ({} as Record<string, any>);
  const next: any = Array.isArray(src) ? [...src] : { ...src };
  next[head] =
    rest.length === 0 ? value : setAtPath(src[head], rest, value);
  return next as T;
}
