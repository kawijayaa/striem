// The left rail, with two tabs: Schema (tables with row counts, then the
// current table's fields) and Queries (saved and recent).

import type { Schema, TableInfo } from './api';
import { h, icon } from './dom';
import { menuButton, type MenuItem } from './menu';
import { count, kqlName, kqlPath } from './format';

const typeLetter: Record<string, string> = {
  string: 's', long: 'l', int: 'l', real: 'r', decimal: 'r', datetime: 'd', timespan: 't', bool: 'b', dynamic: '{', guid: 'g',
};

// Value types from gettype(), for keys inside dynamic columns.
const valueLetter: Record<string, string> = {
  string: 's', long: 'l', int: 'l', real: 'r', decimal: 'r', datetime: 'd', timespan: 't', bool: 'b', dictionary: '{', array: '[', guid: 'g',
};

export type SavedQuery = { name: string; query: string };
export type NestedKey = { name: string; type: string };

export class Rail {
  readonly el: HTMLElement;
  private schemaView: HTMLElement;
  private queriesView: HTMLElement;
  private tabs: HTMLButtonElement[];
  private tables: HTMLElement;
  private fields: HTMLElement;
  private fieldHead: HTMLElement;
  private current = '';
  // Expanded dynamic paths, by table then path expression.
  private open = new Set<string>();

  constructor(private schema: Schema, private actions: {
    openTable: (name: string) => void;
    insert: (text: string) => void;
    /** Counts the values of the expression by (with its column name) over table. */
    topValues: (table: TableInfo, by: string) => void;
    /** The keys under a dynamic path in table, most common first. */
    keys: (table: string, path: string) => Promise<NestedKey[]>;
    queries: () => { saved: SavedQuery[]; recent: string[] };
    openQuery: (query: string) => void;
    /** What can be done with a saved query. */
    savedMenu: (saved: SavedQuery) => MenuItem[];
  }) {
    this.tables = h('ul', { class: 'rtables', 'aria-label': 'Tables' });
    this.fieldHead = h('div', { class: 'rhead' });
    this.fields = h('ul', { class: 'rfields', 'aria-label': 'Fields' });
    this.schemaView = h('div', { role: 'tabpanel', id: 'rail-schema', 'aria-label': 'Schema' }, h('div', { class: 'rhead' }, 'Tables'), this.tables, this.fieldHead, this.fields);
    this.queriesView = h('div', { role: 'tabpanel', id: 'rail-queries', 'aria-label': 'Queries' });
    this.tabs = ['Schema', 'Queries'].map((label, i) => {
      const tab = h('button', { type: 'button', class: 'rtab', role: 'tab', 'aria-controls': i ? 'rail-queries' : 'rail-schema' }, label) as HTMLButtonElement;
      tab.addEventListener('click', () => this.show(i === 1));
      return tab;
    });
    this.el = h('nav', { class: 'rail', 'aria-label': 'Schema and queries' },
      h('div', { class: 'rtabs', role: 'tablist' }, ...this.tabs), this.schemaView, this.queriesView);
    this.show(false);
    this.renderTables();
    this.setTable(schema.tables[0]?.name ?? '');
  }

  /** Shows the Queries tab when queries is true, else the Schema tab. */
  show(queries: boolean): void {
    this.tabs.forEach((t, i) => t.setAttribute('aria-selected', String(i === Number(queries))));
    this.schemaView.hidden = queries;
    this.queriesView.hidden = !queries;
    if (queries) this.renderQueries();
  }

  /** Redraws the Queries tab when it is showing. */
  refreshQueries(): void {
    if (!this.queriesView.hidden) this.renderQueries();
  }

  private renderQueries(): void {
    const { saved, recent } = this.actions.queries();
    const oneLine = (q: string) => q.replace(/\s*\n\s*/g, ' ');
    // A saved query shows its text under its name, unless that is its name.
    const item = (label: string, query: string, more?: HTMLElement) => {
      const text = more && oneLine(query);
      const b = h('button', { type: 'button', class: 'ritem query', title: query }, h('span', { class: 'rname' }, label),
        text && !text.startsWith(label) && h('span', { class: 'rquery' }, text));
      b.addEventListener('click', () => this.actions.openQuery(query));
      return h('li', { class: 'rfield' }, h('div', { class: 'rrow' }, b, more));
    };
    this.queriesView.replaceChildren(
      h('div', { class: 'rhead' }, 'Saved'),
      saved.length ? h('ul', { 'aria-label': 'Saved queries' }, ...saved.map(x => item(x.name, x.query,
        menuButton(null, { class: 'rmore', title: `Actions for ${x.name}`, 'aria-label': `Actions for ${x.name}` }, () => this.actions.savedMenu(x)))))
        : h('p', { class: 'rnone' }, 'Save a query with the Save button.'),
      h('div', { class: 'rhead' }, 'Recent'),
      recent.length ? h('ul', { 'aria-label': 'Recent queries' }, ...recent.map(q => item(oneLine(q), q)))
        : h('p', { class: 'rnone' }, 'Queries you run appear here.'));
  }

  private renderTables(): void {
    this.tables.replaceChildren(...this.schema.tables.map(t => {
      const b = h('button', { type: 'button', class: 'ritem' + (t.name === this.current ? ' active' : ''), title: `${t.name}: ${count(t.rows)} rows${t.datasets.length ? ' from ' + t.datasets.join(', ') : ''}` },
        h('span', { class: 'rname' }, t.name), h('span', { class: 'rcount' }, compact(t.rows)));
      b.addEventListener('click', () => {
        this.setTable(t.name);
        this.actions.openTable(t.name);
      });
      return h('li', {}, b);
    }));
  }

  /** Shows the fields of table, when it exists. */
  setTable(name: string): void {
    const table = this.schema.tables.find(t => t.name === name);
    if (!table || name === this.current) return;
    this.current = name;
    this.renderTables();
    this.renderFields(table);
  }

  private renderFields(t: TableInfo): void {
    this.fieldHead.textContent = `${t.name} fields`;
    this.fields.replaceChildren(...t.columns.map(c => this.field(t, c.name, [], c.type, typeLetter[c.type] ?? '?', c.type === 'dynamic')));
  }

  /** One field row: a column (no keys) or a key path below one. Dynamic
   * values expand into their keys, loaded on first open. */
  private field(t: TableInfo, column: string, keys: string[], type: string, letter: string, expandable: boolean): HTMLElement {
    const name = keys.length ? keys[keys.length - 1] : column;
    const path = kqlPath(column, keys);
    const id = `${t.name}\u0000${path}`;
    const li = h('li', { class: 'rfield', style: `--depth:${keys.length}` });
    const row = h('div', { class: 'rrow' });
    const chevron = h('button', { type: 'button', class: 'rexp', tabindex: '-1', 'aria-hidden': 'true' }) as HTMLButtonElement;
    const b = h('button', { type: 'button', class: 'ritem field', title: `${path}: ${type}` },
      h('span', { class: 'rtype', 'aria-label': type }, letter), h('span', { class: 'rname' }, name));
    b.addEventListener('click', () => this.actions.insert(path));
    const by = type === 'dynamic' || keys.length ? `${kqlName(name)} = tostring(${path})` : path;
    const top = h('button', { type: 'button', class: 'rtop', title: `Top values of ${path}`, 'aria-label': `Top values of ${path}` }, 'Top');
    top.addEventListener('click', () => this.actions.topValues(t, by));
    row.append(chevron, b, top);
    li.append(row);
    if (!expandable) return li;

    const children = h('ul', { 'aria-label': `Keys of ${path}` });
    const set = (open: boolean) => {
      chevron.replaceChildren(icon(open ? 'down' : 'right'));
      b.setAttribute('aria-expanded', String(open));
      children.hidden = !open;
      if (open) this.open.add(id);
      else this.open.delete(id);
    };
    let loaded = false;
    const expand = () => {
      set(true);
      if (loaded) return;
      loaded = true;
      children.replaceChildren(h('li', { class: 'rnone' }, 'Loading keys…'));
      void this.actions.keys(t.name, path).then(found => {
        children.replaceChildren(...(found.length
          ? found.map(k => this.field(t, column, [...keys, k.name], k.type, valueLetter[k.type] ?? '?', k.type === 'dictionary'))
          : [h('li', { class: 'rnone' }, 'No keys in the sample.')]));
      }, (e: unknown) => {
        loaded = false;
        const limited = (e as { status?: number } | null)?.status === 429;
        children.replaceChildren(h('li', { class: 'rnone' }, limited ? 'Rate limited; collapse and expand to retry.' : 'Could not load keys.'));
      });
    };
    const toggle = () => children.hidden ? expand() : set(false);
    chevron.addEventListener('click', toggle);
    // Arrow keys open and close, as in a tree; Enter still inserts the path.
    b.addEventListener('keydown', e => {
      if (e.key === 'ArrowRight' && children.hidden) expand();
      else if (e.key === 'ArrowLeft' && !children.hidden) set(false);
      else return;
      e.preventDefault();
    });
    b.title += ' (click the arrow or press → for its keys)';
    li.append(children);
    if (this.open.has(id)) expand();
    else set(false);
    return li;
  }
}

/** Row counts in a narrow column: 1234, 12.3k, 4.5M. */
export function compact(n: number): string {
  if (n < 10000) return String(n);
  // The limits are where rounding would reach the next size.
  if (n < 999500) return `${(n / 1e3).toFixed(n < 99950 ? 1 : 0)}k`;
  return `${(n / 1e6).toFixed(n < 9.95e6 ? 1 : 0)}M`;
}
