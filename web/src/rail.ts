// The left rail, with two tabs: Schema (tables with row counts, then the
// current table's fields) and Queries (saved hunts and recent queries).

import type { Column, Schema, TableInfo } from './api';
import { h } from './dom';
import { count, kqlName } from './format';

const typeLetter: Record<string, string> = {
  string: 's', long: 'l', int: 'l', real: 'r', decimal: 'r', datetime: 'd', timespan: 't', bool: 'b', dynamic: '{', guid: 'g',
};

export type SavedQuery = { name: string; query: string };

export class Rail {
  readonly el: HTMLElement;
  private schemaView: HTMLElement;
  private queriesView: HTMLElement;
  private tabs: HTMLButtonElement[];
  private tables: HTMLElement;
  private fields: HTMLElement;
  private fieldHead: HTMLElement;
  private current = '';

  constructor(private schema: Schema, private actions: {
    openTable: (name: string) => void;
    insert: (text: string) => void;
    topValues: (table: TableInfo, column: Column) => void;
    queries: () => { saved: SavedQuery[]; recent: string[] };
    openQuery: (query: string) => void;
    deleteSaved: (query: string) => void;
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
    const item = (label: string, query: string, remove?: () => void) => {
      const b = h('button', { type: 'button', class: 'ritem query', title: query }, h('span', { class: 'rname' }, label));
      b.addEventListener('click', () => this.actions.openQuery(query));
      const li = h('li', { class: 'rfield' }, b);
      if (remove) {
        const x = h('button', { type: 'button', class: 'rtop', title: `Delete ${label}`, 'aria-label': `Delete ${label}` }, 'delete');
        x.addEventListener('click', () => {
          remove();
          this.renderQueries();
        });
        li.append(x);
      }
      return li;
    };
    const oneLine = (q: string) => q.replace(/\s*\n\s*/g, ' ');
    this.queriesView.replaceChildren(
      h('div', { class: 'rhead' }, 'Saved'),
      saved.length ? h('ul', { 'aria-label': 'Saved queries' }, ...saved.map(x => item(x.name, x.query, () => this.actions.deleteSaved(x.query))))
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
    this.fields.replaceChildren(...t.columns.map(c => {
      const b = h('button', { type: 'button', class: 'ritem field', title: `${c.name}: ${c.type}` },
        h('span', { class: 'rtype', 'aria-label': c.type }, typeLetter[c.type] ?? '?'), h('span', { class: 'rname' }, c.name));
      b.addEventListener('click', () => this.actions.insert(kqlName(c.name)));
      const top = h('button', { type: 'button', class: 'rtop', title: `Top values of ${c.name}`, 'aria-label': `Top values of ${c.name}` }, 'top');
      top.addEventListener('click', () => this.actions.topValues(t, c));
      return h('li', { class: 'rfield' }, b, top);
    }));
  }
}

/** Row counts in a narrow column: 1234, 12.3k, 4.5M. */
export function compact(n: number): string {
  if (n < 10000) return String(n);
  if (n < 1e6) return `${(n / 1e3).toFixed(n < 1e5 ? 1 : 0)}k`;
  return `${(n / 1e6).toFixed(n < 1e7 ? 1 : 0)}M`;
}
