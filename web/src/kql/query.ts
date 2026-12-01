export function querySource(query: string): string | undefined {
  return query.match(/^(?:\s*)([A-Za-z_][A-Za-z0-9_]*)(?=\s*(?:\||$))/m)?.[1];
}

export function replaceQuerySource(query: string, source: string): string {
  const sourceLine = /^(\s*)[A-Za-z_][A-Za-z0-9_]*(?=\s*(?:\||$))/m;
  return sourceLine.test(query)
    ? query.replace(sourceLine, `$1${source}`)
    : `${source}\n${query.trimStart()}`;
}

export function insertAfterSource(query: string, clause: string): string {
  const sourceLine = /^(\s*[A-Za-z_][A-Za-z0-9_]*\s*)(?=\||$)/m;
  return sourceLine.test(query)
    ? query.replace(sourceLine, match => `${match.trimEnd()}\n${clause}\n`)
    : `${query.trimEnd()}\n${clause}`;
}

export function addTimeRangeFilter(query: string, start: Date, end: Date): string {
  return insertAfterSource(
    query,
    `| where TimeGenerated >= datetime("${start.toISOString()}") and TimeGenerated < datetime("${end.toISOString()}")`,
  );
}

function kqlLiteral(value: unknown): string {
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  return JSON.stringify(String(value));
}

export function addValueFilter(query: string, column: string, value: unknown, negate = false): string {
  if (value === null || value === undefined) {
    return `${query.trimEnd()}\n| where ${negate ? 'isnotnull' : 'isnull'}(${column})`;
  }
  return `${query.trimEnd()}\n| where ${column} ${negate ? '!=' : '=='} ${kqlLiteral(value)}`;
}

/** One query in an editor that holds several, separated by blank lines. */
export interface QueryBlock {
  text: string;
  from: number;
  to: number;
  /** 1-based editor line and column where text starts. */
  line: number;
  column: number;
}

/**
 * queryBlockAt returns the query under the cursor, as Sentinel runs it:
 * blank lines separate queries in one editor. A cursor on a blank line
 * selects the nearest query above it, or below when none is above.
 */
export function queryBlockAt(document: string, position: number): QueryBlock {
  const lines = document.split('\n');
  const starts: number[] = [];
  let offset = 0;
  for (const line of lines) {
    starts.push(offset);
    offset += line.length + 1;
  }
  const blank = (index: number) => lines[index]!.trim() === '';
  let current = 0;
  while (current + 1 < lines.length && starts[current + 1]! <= position) current++;
  if (blank(current)) {
    let above = current;
    while (above >= 0 && blank(above)) above--;
    if (above >= 0) current = above;
    else {
      let below = current;
      while (below < lines.length && blank(below)) below++;
      if (below >= lines.length) return { text: '', from: position, to: position, line: current + 1, column: 1 };
      current = below;
    }
  }
  let first = current;
  while (first > 0 && !blank(first - 1)) first--;
  let last = current;
  while (last + 1 < lines.length && !blank(last + 1)) last++;
  const from = starts[first]!;
  const to = starts[last]! + lines[last]!.length;
  return { text: document.slice(from, to), from, to, line: first + 1, column: 1 };
}

/** queryBlockCount reports how many blank-line-separated queries a document holds. */
export function queryBlockCount(document: string): number {
  return document.split(/\n[ \t]*\n/).filter(part => part.trim() !== '').length;
}

/** A KQL literal for a filter value. */
export function filterLiteral(value: unknown): string {
  return kqlLiteral(value);
}

/**
 * matchingEventsQuery returns a query for the events behind a summarized
 * row: the source table filtered to the row's group keys.
 */
export function matchingEventsQuery(source: string, keys: [string, unknown][]): string {
  const conditions = keys.map(([column, value]) => value === null || value === undefined
    ? `isnull(${column})` : `${column} == ${kqlLiteral(value)}`);
  return `${source}\n| where ${conditions.join(' and ')}\n| take 100`;
}

/** topValuesQuery counts the most common values of a field in a table. */
export function topValuesQuery(table: string, path: string, nested: boolean): string {
  const value = nested ? `tostring(${path})` : path;
  return `${table}\n| summarize Count=count() by Value=${value}\n| top 10 by Count desc`;
}
