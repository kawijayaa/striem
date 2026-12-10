// Formatting of result values for display and for KQL.

import { h } from './dom';

const datetimePattern = /^(\d{4}-\d\d-\d\d)T(\d\d:\d\d:\d\d)(?:\.(\d+))?Z$/;

/** Splits a datetime into its shown text and its dimmed trailing zeros. */
export function datetimeParts(value: string): [string, string] | null {
  const m = datetimePattern.exec(value);
  if (!m) return null;
  const fraction = ((m[3] ?? '') + '000').slice(0, 3);
  const kept = fraction.replace(/0+$/, '');
  return [`${m[1]} ${m[2]}.${kept}`, fraction.slice(kept.length)];
}

export function isNumeric(type: string): boolean {
  return type === 'long' || type === 'int' || type === 'real' || type === 'decimal';
}

/** Plain text of a value, as copied to the clipboard. */
export function plain(value: unknown): string {
  if (value === null || value === undefined) return '';
  if (typeof value === 'string') return value;
  return JSON.stringify(value);
}

/** Renders a cell value into el. */
export function renderCell(el: HTMLElement, value: unknown, type: string): void {
  if (value === null || value === undefined) {
    el.className += ' null';
    el.textContent = '';
    return;
  }
  if (type === 'datetime' && typeof value === 'string') {
    const parts = datetimeParts(value);
    if (parts) {
      el.append(parts[0]);
      if (parts[1]) el.append(h('span', { class: 'dim' }, parts[1]));
      return;
    }
  }
  if (typeof value === 'object') {
    renderJSON(el, value, 400);
    return;
  }
  el.textContent = String(value);
}

/** Writes value as compact JSON with highlighted tokens, up to limit characters. */
export function renderJSON(el: HTMLElement, value: unknown, limit: number): void {
  let used = 0;
  const out: (Node | string)[] = [];
  const push = (text: string, cls?: string): boolean => {
    if (used >= limit) return false;
    if (used + text.length > limit) text = text.slice(0, limit - used) + '…';
    used += text.length;
    out.push(cls ? h('span', { class: cls }, text) : text);
    return used < limit;
  };
  const walk = (v: unknown): boolean => {
    if (v === null || v === undefined) return push('null', 'j-lit');
    if (typeof v === 'string') return push(JSON.stringify(v), 'j-str');
    if (typeof v === 'number' || typeof v === 'bigint') return push(String(v), 'j-num');
    if (typeof v === 'boolean') return push(String(v), 'j-lit');
    if (Array.isArray(v)) {
      if (!push('[')) return false;
      for (let i = 0; i < v.length; i++) {
        if (i > 0 && !push(',')) return false;
        if (!walk(v[i])) return false;
      }
      return push(']');
    }
    if (typeof v === 'object') {
      // Integers beyond 2^53 parsed with JSON.rawJSON stringify exactly.
      if (Object.getPrototypeOf(v) === null && 'rawJSON' in (v as object)) return push(JSON.stringify(v), 'j-num');
      const entries = Object.entries(v as Record<string, unknown>);
      if (!push('{')) return false;
      for (let i = 0; i < entries.length; i++) {
        if (i > 0 && !push(',')) return false;
        if (!push(JSON.stringify(entries[i][0]), 'j-key') || !push(':')) return false;
        if (!walk(entries[i][1])) return false;
      }
      return push('}');
    }
    return push(String(v));
  };
  walk(value);
  el.append(...out);
}

/** A KQL string literal. */
export function kqlString(s: string): string {
  return '"' + s.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n').replace(/\r/g, '\\r').replace(/\t/g, '\\t') + '"';
}

const identifier = /^[A-Za-z_][A-Za-z0-9_]*$/;

/** A column or path member as KQL writes it. */
export function kqlName(name: string): string {
  return identifier.test(name) && !reserved.has(name.toLowerCase()) ? name : `['${name.replace(/\\/g, '\\\\').replace(/'/g, "\\'")}']`;
}

const reserved = new Set(['and', 'or', 'not', 'in', 'has', 'by', 'on', 'true', 'false', 'null', 'let', 'where', 'project', 'extend', 'summarize', 'count', 'as', 'with', 'of', 'to', 'from', 'step', 'kind', 'between', 'contains']);

/** A KQL path expression for keys below a column. */
export function kqlPath(column: string, keys: (string | number)[]): string {
  let out = kqlName(column);
  for (const k of keys) {
    if (typeof k === 'number') out += `[${k}]`;
    else if (identifier.test(k) && !reserved.has(k.toLowerCase())) out += '.' + k;
    else out += `[${kqlString(k)}]`;
  }
  return out;
}

/** Counts with thousands separators. */
export function count(n: number): string {
  return n.toLocaleString('en-US');
}
