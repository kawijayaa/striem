// The inspector pane: the selected row as a field tree, with include (=),
// exclude (-), copy (c), add column (p) and top values (v). Empty fields are
// hidden unless shown (e), since merged tables leave most fields null.

import type { Column } from './api';
import { h, icon, selecting, store } from './dom';
import { datetimeParts, isNumeric, kqlName, kqlPath, kqlString, plain, renderJSON } from './format';

type Node = {
  column: string;
  type: string;
  keys: (string | number)[];
  label: string;
  value: unknown;
  depth: number;
};

export type InspectorActions = {
  filter: (clause: string) => void;
  addColumn: (clause: string) => void;
  copy: (text: string) => void;
  topValues: (by: string) => void;
  close: () => void;
};

export class Inspector {
  readonly el: HTMLElement;
  private list: HTMLElement;
  private nodes: Node[] = [];
  private open = new Set<string>();
  private active = 0;
  private row: unknown[] | null = null;
  private columns: Column[] = [];
  private showEmpty = store.get('showEmpty', false);
  private emptyButton: HTMLElement;

  constructor(private actions: InspectorActions) {
    this.list = h('div', { class: 'tree', role: 'tree', tabindex: 0, 'aria-label': 'Selected row' });
    this.emptyButton = h('button', { type: 'button', class: 'iempty', title: 'Show or hide empty fields (e)', onclick: () => this.toggleEmpty() });
    this.el = h('aside', { class: 'inspector', 'aria-label': 'Inspector' },
      h('div', { class: 'ihead' }, h('span', {}, 'Details'), this.emptyButton, h('span', { class: 'fill' }),
        h('button', { type: 'button', class: 'iclose', title: 'Close (Esc)', 'aria-label': 'Close details', onclick: () => this.actions.close() }, '×')),
      this.list);
    this.list.addEventListener('keydown', e => this.key(e));
    this.list.addEventListener('click', e => {
      const t = e.target as HTMLElement;
      const item = t.closest('[data-i]') as HTMLElement | null;
      if (!item) return;
      const act = t.dataset.act;
      const twisty = !!t.closest('.twisty');
      // Drawing the tree again would drop the text just selected.
      if (!act && !twisty && selecting(this.list)) return;
      this.active = Number(item.dataset.i);
      if (act) this.act(act);
      else if (twisty) this.toggle();
      const focused = this.list.contains(document.activeElement);
      this.render();
      // The clicked button is gone; keep the keys working.
      if (focused) this.list.focus({ preventScroll: true });
    });
    this.el.hidden = true;
  }

  show(row: unknown[] | null, columns: Column[]): void {
    this.row = row;
    this.columns = columns;
    this.el.hidden = !row;
    this.active = 0;
    this.render();
  }

  get visible(): boolean {
    return !this.el.hidden;
  }

  focus(): void {
    if (this.visible) this.list.focus();
  }

  private toggleEmpty(): void {
    this.showEmpty = !this.showEmpty;
    store.set('showEmpty', this.showEmpty);
    this.render();
  }

  private build(): void {
    this.nodes = [];
    if (!this.row) return;
    let hidden = 0;
    const walk = (node: Node) => {
      this.nodes.push(node);
      const v = node.value;
      if (!v || typeof v !== 'object' || isRaw(v) || !this.open.has(id(node))) return;
      const entries: [string | number, unknown][] = Array.isArray(v) ? v.map((x, i) => [i, x]) : Object.entries(v);
      for (const [k, x] of entries) {
        walk({ column: node.column, type: 'dynamic', keys: [...node.keys, k], label: typeof k === 'number' ? `[${k}]` : k, value: x, depth: node.depth + 1 });
      }
    };
    this.columns.forEach((c, k) => {
      const v = this.row![k];
      if (!this.showEmpty && (v === null || v === undefined || v === '')) hidden++;
      else walk({ column: c.name, type: c.type, keys: [], label: c.name, value: v, depth: 0 });
    });
    this.emptyButton.textContent = this.showEmpty ? 'Hide empty' : hidden ? `${hidden} empty hidden` : '';
    this.emptyButton.hidden = !this.showEmpty && !hidden;
  }

  private render(): void {
    this.build();
    this.active = Math.min(this.active, Math.max(0, this.nodes.length - 1));
    this.list.replaceChildren(...this.nodes.map((n, i) => {
      const expandable = !!n.value && typeof n.value === 'object' && !isRaw(n.value);
      // Long strings wrap in full on the active field, so they can be read.
      const long = typeof n.value === 'string' && (n.value.length > 60 || n.value.includes('\n'));
      const value = h('span', { class: long ? 'ival long' : 'ival' });
      if (n.value === null || n.value === undefined) value.append(h('span', { class: 'dim' }, 'null'));
      else if (n.value === '') value.append(h('span', { class: 'dim' }, '""'))
      else if (typeof n.value === 'object') renderJSON(value, n.value, 200);
      else if (n.type === 'datetime' && typeof n.value === 'string') {
        const parts = datetimeParts(n.value);
        value.append(parts ? parts[0] : n.value, parts?.[1] ? h('span', { class: 'dim' }, parts[1]) : '');
      } else value.append(String(n.value));
      const item = h('div', {
        class: 'node' + (i === this.active ? ' active' : ''), role: 'treeitem', 'data-i': i, id: i === this.active ? 'inode-active' : false,
        'aria-level': n.depth + 1, 'aria-expanded': expandable ? String(this.open.has(id(n))) : false,
        title: path(n),
      },
      h('span', { class: 'twisty', 'aria-hidden': 'true' }, expandable ? icon(this.open.has(id(n)) ? 'down' : 'right') : ''),
      h('span', { class: 'ikey' }, n.label), value,
      h('span', { class: 'iact' },
        h('button', { 'data-act': '=', title: 'Include (=)', tabindex: -1 }, '='),
        h('button', { 'data-act': '-', title: 'Exclude (-)', tabindex: -1 }, '−'),
        h('button', { 'data-act': 'c', title: 'Copy (c)', tabindex: -1 }, 'c'),
        h('button', { 'data-act': 'p', title: 'Add column (p)', tabindex: -1 }, 'p'),
        h('button', { 'data-act': 'v', title: 'Top values (v)', tabindex: -1 }, 'v')));
      item.style.paddingLeft = `${16 + n.depth * 16}px`;
      return item;
    }));
    const active = this.list.children[this.active] as HTMLElement | undefined;
    active?.scrollIntoView({ block: 'nearest' });
    if (active) this.list.setAttribute('aria-activedescendant', 'inode-active');
    else this.list.removeAttribute('aria-activedescendant');
  }

  private toggle(force?: boolean): void {
    const n = this.nodes[this.active];
    if (!n || !n.value || typeof n.value !== 'object') return;
    const key = id(n);
    const open = force ?? !this.open.has(key);
    if (open) this.open.add(key);
    else this.open.delete(key);
  }

  private act(action: string): void {
    const n = this.nodes[this.active];
    if (!n) return;
    if (action === 'c') this.actions.copy(plain(n.value));
    else if (action === '=' || action === '-') this.actions.filter(filterClause(n, action === '-'));
    else if (action === 'p') this.actions.addColumn(columnClause(n));
    else if (action === 'v') this.actions.topValues(groupBy(n));
  }

  private key(e: KeyboardEvent): void {
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const n = this.nodes[this.active];
    switch (e.key) {
      case 'Escape': this.actions.close(); e.preventDefault(); return;
      case 'ArrowDown': case 'j': this.active = Math.min(this.nodes.length - 1, this.active + 1); break;
      case 'ArrowUp': case 'k': this.active = Math.max(0, this.active - 1); break;
      case 'ArrowRight': case 'l': this.toggle(true); break;
      case 'ArrowLeft': case 'h':
        if (n && this.open.has(id(n))) this.toggle(false);
        else if (n && n.depth > 0) {
          for (let i = this.active - 1; i >= 0; i--) if (this.nodes[i].depth < n.depth) { this.active = i; break; }
        }
        break;
      case 'Enter': this.toggle(); break;
      case '=': case '-': case 'c': case 'p': case 'v': this.act(e.key); break;
      case 'e': this.toggleEmpty(); return e.preventDefault();
      default: return;
    }
    e.preventDefault();
    this.render();
  }
}

function isRaw(v: object): boolean {
  return Object.getPrototypeOf(v) === null && 'rawJSON' in v;
}

function id(n: Node): string {
  return JSON.stringify([n.column, ...n.keys]);
}

function path(n: Node): string {
  return n.keys.length ? kqlPath(n.column, n.keys) : kqlName(n.column);
}

/** The where clause keeping (or dropping) rows with this node's value. */
export function filterClause(n: Node, negate: boolean): string {
  const p = path(n);
  const v = n.value;
  if (v === null || v === undefined) return `| where ${negate ? 'isnotnull' : 'isnull'}(${p})`;
  // NaN equals nothing, itself included.
  if ((typeof v === 'number' && Number.isNaN(v)) || (v === 'NaN' && isNumeric(n.type))) {
    return `| where ${negate ? 'not(isnan(toreal(' + p + ')))' : 'isnan(toreal(' + p + '))'}`;
  }
  const op = negate ? '!=' : '==';
  const nested = n.keys.length > 0;
  if (!nested) {
    switch (n.type) {
      case 'datetime': return `| where ${p} ${op} datetime(${v})`;
      case 'timespan': return `| where ${p} ${op} timespan(${v})`;
      case 'string': return `| where ${p} ${op} ${kqlString(String(v))}`;
      case 'bool': return `| where ${p} ${op} ${v}`;
      case 'guid': return `| where tostring(${p}) ${op} ${kqlString(String(v))}`;
    }
    if (isNumeric(n.type)) return `| where ${p} ${op} ${literalNumber(v)}`;
  }
  if (typeof v === 'number' || typeof v === 'boolean') return `| where ${p} ${op} ${literalNumber(v)}`;
  if (typeof v === 'object' && isRaw(v)) return `| where ${p} ${op} ${JSON.stringify(v)}`;
  if (typeof v === 'string') return `| where tostring(${p}) ${op} ${kqlString(v)}`;
  // The server writes both sides, as it formats numbers and orders keys
  // differently from the browser.
  return `| where tostring(${p}) ${op} tostring(parse_json(${kqlString(JSON.stringify(v))}))`;
}

function literalNumber(v: unknown): string {
  if (typeof v === 'number') {
    if (Number.isNaN(v)) return 'real(nan)';
    if (!Number.isFinite(v)) return v > 0 ? 'real(+inf)' : 'real(-inf)';
    return Number.isInteger(v) ? String(v) : `real(${v})`;
  }
  // Large integers arrive as strings of digits; NaN and infinities as words.
  const s = String(v);
  if (/^-?\d+$/.test(s)) return s;
  if (s === 'NaN') return 'real(nan)';
  if (s === 'Infinity') return 'real(+inf)';
  if (s === '-Infinity') return 'real(-inf)';
  return `real(${s})`;
}

/** The summarize-by expression grouping rows by this node's value. */
export function groupBy(n: Node): string {
  if (!n.keys.length && n.type !== 'dynamic') return kqlName(n.column);
  const last = String(n.keys.length ? n.keys[n.keys.length - 1] : n.column);
  return `${/^[A-Za-z_]\w*$/.test(last) ? last : 'value'} = tostring(${path(n)})`;
}

/** Adds the node as a column: nested values by extend, columns moved first. */
export function columnClause(n: Node): string {
  if (!n.keys.length) return `| project-reorder ${kqlName(n.column)}`;
  const name = [n.column, ...n.keys].map(String).join('_').replace(/[^A-Za-z0-9_]/g, '_').replace(/^(\d)/, '_$1');
  return `| extend ${name} = ${path(n)}`;
}
