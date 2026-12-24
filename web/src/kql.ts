// KQL text helpers: query blocks, the highlighter and completion context.

import { StreamLanguage, type StringStream } from '@codemirror/language';

/** One query in an editor holding several, separated by blank lines. */
export type Block = { text: string; from: number; to: number };

/** Every query of the text, as blockAt finds them. */
export function blocks(doc: string): Block[] {
  const all: Block[] = [];
  for (let at = 0; at <= doc.length;) {
    const b = blockAt(doc, at);
    if (b.text.trim() && b.from !== all.at(-1)?.from) all.push(b);
    const next = doc.indexOf('\n', Math.max(at, b.to));
    if (next < 0) break;
    at = next + 1;
  }
  return all;
}

/**
 * blockAt returns the query under position, as Sentinel runs it: blank
 * lines separate queries. On a blank line it takes the nearest query above,
 * or below when none is above.
 */
export function blockAt(doc: string, position: number): Block {
  const lines = doc.split('\n');
  const starts: number[] = [];
  let offset = 0;
  for (const line of lines) {
    starts.push(offset);
    offset += line.length + 1;
  }
  const blank = (i: number) => lines[i].trim() === '';
  let current = 0;
  while (current + 1 < lines.length && starts[current + 1] <= position) current++;
  if (blank(current)) {
    let above = current;
    while (above >= 0 && blank(above)) above--;
    if (above >= 0) current = above;
    else {
      let below = current;
      while (below < lines.length && blank(below)) below++;
      if (below >= lines.length) return { text: '', from: position, to: position };
      current = below;
    }
  }
  let first = current;
  while (first > 0 && !blank(first - 1)) first--;
  let last = current;
  while (last + 1 < lines.length && !blank(last + 1)) last++;
  const from = starts[first];
  const to = starts[last] + lines[last].length;
  return { text: doc.slice(from, to), from, to };
}

export const keywords = new Set([
  'let', 'set', 'where', 'filter', 'search', 'find', 'project', 'project-away', 'project-keep', 'project-rename',
  'project-reorder', 'extend', 'summarize', 'distinct', 'order', 'sort', 'top', 'top-nested', 'take', 'limit',
  'count', 'getschema', 'serialize', 'as', 'mv-expand', 'mv-apply', 'union', 'join', 'lookup', 'invoke', 'parse',
  'parse-where', 'parse-kv', 'render', 'evaluate', 'make-series', 'range', 'print', 'datatable', 'scan', 'partition',
  'sample', 'sample-distinct', 'facet', 'fork', 'by', 'on', 'kind', 'with', 'of', 'asc', 'desc', 'nulls', 'first',
  'last', 'step', 'from', 'to', 'in', 'and', 'or', 'not', 'between', 'has', 'has_cs', 'has_any', 'has_all', 'contains',
  'contains_cs', 'startswith', 'startswith_cs', 'endswith', 'endswith_cs', 'hasprefix', 'hasprefix_cs', 'hassuffix',
  'hassuffix_cs', 'matches', 'regex', 'default', 'materialize', 'toscalar', 'declare', 'pattern', 'inner', 'innerunique',
  'leftouter', 'rightouter', 'fullouter', 'leftanti', 'rightanti', 'leftsemi', 'rightsemi', 'anti', 'semi', 'isfuzzy',
]);

const literals = new Set(['true', 'false', 'null']);

type State = { string: string | null };

/** Highlighting for KQL: keywords, strings, numbers and comments. */
export const kqlLanguage = StreamLanguage.define<State>({
  name: 'kql',
  startState: () => ({ string: null }),
  token(stream: StringStream, state: State): string | null {
    if (state.string) return continueString(stream, state);
    if (stream.eatSpace()) return null;
    if (stream.match('//')) {
      stream.skipToEnd();
      return 'comment';
    }
    if (stream.match('```') || stream.match('~~~')) {
      state.string = stream.current();
      return continueString(stream, state);
    }
    if (stream.match(/^[hH]?@?["']/)) {
      const cur = stream.current();
      const quote = cur[cur.length - 1];
      const verbatim = cur.includes('@');
      while (!stream.eol()) {
        const c = stream.next();
        if (c === '\\' && !verbatim) stream.next();
        else if (c === quote) {
          if (verbatim && stream.peek() === quote) stream.next();
          else return 'string';
        }
      }
      return 'string';
    }
    if (stream.match(/^\d+(\.\d+)?([eE][+-]?\d+)?(ms|microseconds?|ticks|nanoseconds?|d|h|m|s|days?|hours?|minutes?|seconds?)?\b/)) return 'number';
    if (stream.match(/^\.?[A-Za-z_][A-Za-z0-9_]*(-[a-z]+)*/)) {
      const word = stream.current();
      if (literals.has(word)) return 'number';
      if (keywords.has(word) || word.startsWith('.')) return 'keyword';
      // A hyphenated word is only a keyword; otherwise give back the tail.
      const dash = word.indexOf('-');
      if (dash > 0) stream.backUp(word.length - dash);
      return null;
    }
    stream.next();
    return null;
  },
  languageData: { commentTokens: { line: '//' } },
});

function continueString(stream: StringStream, state: State): string {
  const fence = state.string!;
  while (!stream.eol()) {
    if (stream.match(fence)) {
      state.string = null;
      return 'string';
    }
    stream.next();
  }
  return 'string';
}

/** What the text before the cursor expects next. */
export type Context = {
  /** The word being typed and where it starts. */
  word: string;
  from: number;
  /** An operator is expected: at the start of a pipe stage. */
  operator: boolean;
  /** Within summarize, where aggregates apply. */
  aggregate: boolean;
  /** Inside a string or comment: no completion. */
  quiet: boolean;
  /** Table names the block mentions. */
  tables: string[];
};

/**
 * context scans text (a query block up to the cursor) roughly: it tracks
 * strings and comments, the operator of the current pipe stage and whether
 * the cursor starts one.
 */
export function context(text: string, offset: number, tableNames: Set<string>): Context {
  let i = 0;
  let stage = '';
  let expectOperator = false;
  let depth = 0;
  const tables: string[] = [];
  let lastWord = '';
  let wordStart = -1;
  while (i < text.length) {
    const c = text[i];
    if (c === '/' && text[i + 1] === '/') {
      const nl = text.indexOf('\n', i);
      if (nl < 0) return { word: '', from: offset + text.length, operator: false, aggregate: false, quiet: true, tables };
      i = nl;
      continue;
    }
    if (c === '"' || c === "'") {
      const verbatim = text[i - 1] === '@';
      let j = i + 1;
      for (; j < text.length; j++) {
        if (text[j] === '\\' && !verbatim) j++;
        else if (text[j] === c) break;
      }
      if (j >= text.length) return { word: '', from: offset + text.length, operator: false, aggregate: false, quiet: true, tables };
      i = j + 1;
      expectOperator = false;
      continue;
    }
    if (c === '(' || c === '[' || c === '{') depth++;
    else if (c === ')' || c === ']' || c === '}') depth = Math.max(0, depth - 1);
    if (c === '|' && text[i + 1] !== '|') {
      expectOperator = true;
      stage = '';
      i++;
      continue;
    }
    // A number with its unit, such as 1d, is not a word to complete.
    if (/[0-9]/.test(c)) {
      while (i < text.length && /[\w.]/.test(text[i])) i++;
      expectOperator = false;
      lastWord = '';
      wordStart = -1;
      continue;
    }
    if (/[A-Za-z_.]/.test(c)) {
      let j = i + 1;
      while (j < text.length && /[A-Za-z0-9_-]/.test(text[j])) j++;
      const word = text.slice(i, j).replace(/-+$/, '');
      j = i + word.length;
      wordStart = i;
      lastWord = word;
      if (expectOperator) {
        stage = word.toLowerCase();
        expectOperator = false;
      }
      if (tableNames.has(word)) tables.push(word);
      i = j;
      continue;
    }
    if (c === ';') {
      stage = '';
      expectOperator = false;
    }
    if (!/\s/.test(c)) {
      expectOperator = false;
      lastWord = '';
      wordStart = -1;
    }
    i++;
  }
  // The word under the cursor runs to the end of text.
  const typing = wordStart >= 0 && wordStart + lastWord.length === text.length;
  const word = typing ? lastWord : '';
  const from = offset + (typing ? wordStart : text.length);
  const before = text.slice(0, typing ? wordStart : text.length).trimEnd();
  const operator = before.endsWith('|') && !before.endsWith('||');
  return {
    word,
    from,
    operator,
    aggregate: !operator && (stage === 'summarize' || stage === 'make-series' || stage === 'top-nested') && !/\bby\b[^|]*$/.test(before),
    quiet: false,
    tables,
  };
}
