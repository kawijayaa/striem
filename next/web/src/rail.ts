// The left rail: tables with row counts, then the current table's fields.

import type { Schema, TableInfo } from './api';
import { h } from './dom';
import { count, kqlName } from './format';

const typeLetter: Record<string, string> = {
  string: 's', long: 'l', int: 'l', real: 'r', decimal: 'r', datetime: 'd', timespan: 't', bool: 'b', dynamic: '{', guid: 'g',
};

export class Rail {
  readonly el: HTMLElement;
  private tables: HTMLElement;
  private fields: HTMLElement;
  private fieldHead: HTMLElement;
  private current = '';

  constructor(private schema: Schema, private actions: { openTable: (name: string) => void; insert: (text: string) => void }) {
    this.tables = h('ul', { class: 'rtables', 'aria-label': 'Tables' });
    this.fieldHead = h('div', { class: 'rhead' });
    this.fields = h('ul', { class: 'rfields', 'aria-label': 'Fields' });
    this.el = h('nav', { class: 'rail', 'aria-label': 'Schema' }, h('div', { class: 'rhead' }, 'Tables'), this.tables, this.fieldHead, this.fields);
    this.renderTables();
    this.setTable(schema.tables[0]?.name ?? '');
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
      return h('li', {}, b);
    }));
  }
}

/** Row counts in a narrow column: 1234, 12.3k, 4.5M. */
export function compact(n: number): string {
  if (n < 10000) return String(n);
  if (n < 1e6) return `${(n / 1e3).toFixed(n < 1e5 ? 1 : 0)}k`;
  return `${(n / 1e6).toFixed(n < 1e7 ? 1 : 0)}M`;
}
