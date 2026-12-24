// HTTP API client and response types.

export type Column = { name: string; type: string };

export type TableInfo = { name: string; rows: number; datasets: string[]; columns: Column[] };

export type Schema = {
  version: string;
  challengeName: string;
  tables: TableInfo[];
  timeSpan?: { start: string; end: string };
  functions: string[];
  aggregates: string[];
  operators: string[];
};

export type Visualization = { visualization: string; properties?: Record<string, string> };

export type QueryResult = {
  columns: Column[];
  rows: unknown[][];
  rowCount: number;
  durationMs: number;
  truncated?: 'rows' | 'size';
  rowLimit?: number;
  visualization?: Visualization;
};

export type Position = { line: number; column: number };

export class APIError extends Error {
  constructor(message: string, readonly status: number, readonly position?: Position, readonly retryAfterMs?: number, readonly body?: unknown) {
    super(message);
  }
}

export type Question = {
  id: string;
  title: string;
  prompt: string;
  attempts: number;
  solved: boolean;
  solvedAt: string | null;
  answer?: string;
};

export type ChallengeState = {
  questions: Question[];
  solvedQuestions: number;
  totalQuestions: number;
  completed: boolean;
  flag?: string;
};

export type AnswerResult = { correct: boolean; alreadySolved: boolean; retryAfterMs?: number; state: ChallengeState };

export type TimeRange = { start: string; end: string };

/** Dispatched on window when the server wants the access link. */
export const accessRequired = 'striem:access';

export async function request<T>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.method && init.method !== 'GET') {
    headers.set('X-Striem-Request', '1');
    headers.set('Content-Type', 'application/json');
  }
  const response = await fetch(url, { ...init, headers });
  const text = response.status === 204 ? '' : await response.text();
  let body: unknown = null;
  if (text) {
    try {
      body = parseExactJSON(text);
    } catch {
      throw new APIError('The server sent an unreadable response.', response.status);
    }
  }
  if (response.status === 401) window.dispatchEvent(new Event(accessRequired));
  if (!response.ok) {
    const b = (body ?? {}) as { error?: string; position?: Position; retryAfterMs?: number };
    throw new APIError(b.error || `Request failed (${response.status})`, response.status, b.position, b.retryAfterMs, body);
  }
  return body as T;
}

export const api = {
  ready: () => request<{ status: string; challengeName?: string; error?: string }>('/api/ready').catch(e => {
    if (e instanceof APIError && e.status === 503) return { status: 'loading' };
    throw e;
  }),
  schema: () => request<Schema>('/api/schema'),
  questions: () => request<ChallengeState>('/api/questions'),
  answer: (id: string, answer: string) =>
    request<AnswerResult>(`/api/questions/${encodeURIComponent(id)}/answer`, { method: 'POST', body: JSON.stringify({ answer }) }),
  query: (query: string, timeRange: TimeRange | null, signal?: AbortSignal) =>
    request<QueryResult>('/api/query', { method: 'POST', body: JSON.stringify(timeRange ? { query, timeRange } : { query }), signal }),
  validate: (query: string, signal?: AbortSignal) =>
    request<null>('/api/query/validate', { method: 'POST', body: JSON.stringify({ query }), signal }),
};

// readiness polls without treating 503 as an error, so it can report the
// loading and error states.
export async function readiness(): Promise<{ status: string; challengeName?: string; error?: string; desktop?: { workspace: string; name: string; files: number; leftOut: number } }> {
  const response = await fetch('/api/ready');
  if (response.status === 401) window.dispatchEvent(new Event(accessRequired));
  try {
    return await response.json();
  } catch {
    return { status: 'loading' };
  }
}

type RawJSON = { rawJSON(text: string): unknown };

/**
 * Parses JSON keeping integers beyond 2^53 exact: as raw JSON where the
 * browser supports JSON.rawJSON, and as strings of their digits otherwise.
 */
export function parseExactJSON(text: string): unknown {
  const json = JSON as unknown as Partial<RawJSON>;
  if (typeof json.rawJSON !== 'function') return JSON.parse(quoteUnsafeIntegers(text));
  const raw = json.rawJSON;
  return JSON.parse(text, function (_key: string, value: unknown, context?: { source?: string }) {
    if (typeof value === 'number' && !Number.isSafeInteger(value) && Number.isInteger(value)
      && context?.source && /^-?\d+$/.test(context.source)) {
      return raw(context.source);
    }
    return value;
  } as (this: unknown, key: string, value: unknown) => unknown);
}

/** Rewrites integer literals beyond 2^53, outside strings, as strings. */
export function quoteUnsafeIntegers(text: string): string {
  let out = '';
  let start = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text.charAt(i);
    if (c === '"') {
      for (i++; i < text.length && text.charAt(i) !== '"'; i++) {
        if (text.charAt(i) === '\\') i++;
      }
      continue;
    }
    if (c !== '-' && (c < '0' || c > '9')) continue;
    let end = i + 1;
    while (end < text.length && /[0-9eE.+-]/.test(text.charAt(end))) end++;
    const literal = text.slice(i, end);
    if (/^-?\d{16,}$/.test(literal) && !Number.isSafeInteger(Number(literal))) {
      out += text.slice(start, i) + '"' + literal + '"';
      start = end;
    }
    i = end - 1;
  }
  return out + text.slice(start);
}
