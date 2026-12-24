// The results grid: virtualized rows, header sorting and keyboard moves.

import type { Column, QueryResult } from './api';
import { h, selecting } from './dom';
import { isNumeric, plain, renderCell } from './format';

/** The heights of a row and of the header, and the space beside a cell's
 * text with room for the sort arrow, as in style.css. */
export const rowHeight = 36;
export const headHeight = 41;
const cellSpace = 40;
const overscan = 8;

export type Sort = { column: number; desc: boolean } | null;

export class Results {
  readonly el: HTMLElement;
  private scroller: HTMLElement;
  private head: HTMLElement;
  private body: HTMLElement;
  private empty: HTMLElement;
  private columns: Column[] = [];
  private rows: unknown[][] = [];
  private order: number[] = [];
  private widths: number[] = [];
  private sort: Sort = null;
  private active = { row: 0, col: 0 };
  private selected = -1;
  private frame = 0;
  private charWidth = 7;

  constructor(private onSelect: (row: unknown[] | null, columns: Column[]) => void, private onCopy: (text: string) => void) {
    this.head = h('div', { class: 'ghead', role: 'row' });
    this.body = h('div', { class: 'gbody', role: 'rowgroup' });
    this.empty = h('div', { class: 'gempty' });
    this.scroller = h('div', { class: 'grid', role: 'grid', tabindex: 0, 'aria-label': 'Results', 'aria-readonly': 'true' }, this.head, this.body);
    this.el = h('div', { class: 'results' }, this.scroller, this.empty);
    this.scroller.addEventListener('scroll', () => this.schedule());
    this.scroller.addEventListener('keydown', e => this.key(e));
    // On click rather than mousedown, so dragging can select text and the
    // right button only opens the browser's menu.
    this.body.addEventListener('click', e => {
      if (selecting(this.body)) return;
      const cell = (e.target as HTMLElement).closest('[data-c]') as HTMLElement | null;
      const row = (e.target as HTMLElement).closest('[data-r]') as HTMLElement | null;
      if (!row) return;
      this.active = { row: Number(row.dataset.r), col: cell ? Number(cell.dataset.c) : this.active.col };
      // Clicking the open row again closes it.
      this.select(this.selected === this.active.row ? -1 : this.active.row);
    });
    new ResizeObserver(() => this.schedule()).observe(this.scroller);
    this.empty.textContent = 'Run a query with Ctrl+Enter.';
  }

  message(text: string, error = false): void {
    this.columns = [];
    this.rows = [];
    this.order = [];
    this.head.replaceChildren();
    this.body.replaceChildren();
    this.body.style.height = '0';
    // A previous wide result must not leave its width and scroll behind.
    this.head.style.width = this.body.style.width = '';
    this.scroller.scrollLeft = 0;
    this.empty.textContent = text;
    this.empty.style.top = '';
    this.empty.className = error ? 'gempty err' : 'gempty';
    this.empty.hidden = false;
    this.select(-1);
  }

  set(result: QueryResult): void {
    this.columns = result.columns;
    this.rows = result.rows;
    this.sort = null;
    this.order = this.rows.map((_, i) => i);
    this.active = { row: 0, col: 0 };
    this.measure();
    this.widths = this.columns.map((c, k) => this.width(c, k));
    this.empty.hidden = this.rows.length > 0;
    this.empty.className = 'gempty';
    this.empty.textContent = this.columns.length ? 'No rows.' : 'The query returned no table.';
    this.empty.style.top = '';
    this.scroller.scrollTop = 0;
    this.scroller.scrollLeft = 0;
    this.renderHead();
    // Below the header, which would otherwise cover the message.
    if (this.columns.length) this.empty.style.top = `${this.head.offsetHeight}px`;
    this.select(-1);
    this.draw();
  }

  get result(): { columns: Column[]; rows: unknown[][] } {
    return { columns: this.columns, rows: this.order.map(i => this.rows[i]) };
  }

  focus(): void {
    this.scroller.focus();
  }

  private measure(): void {
    const probe = h('span', {}, '0000000000');
    probe.style.cssText = 'position:absolute;visibility:hidden;white-space:pre';
    this.scroller.append(probe);
    this.charWidth = probe.getBoundingClientRect().width / 10 || 7;
    probe.remove();
  }

  private width(column: Column, k: number): number {
    if (column.type === 'datetime') return Math.ceil(23 * this.charWidth + cellSpace);
    let longest = column.name.length + 2;
    const sample = Math.min(this.rows.length, 200);
    for (let i = 0; i < sample; i++) {
      const v = this.rows[i][k];
      const n = typeof v === 'string' ? v.length : v === null || v === undefined ? 0 : typeof v === 'object' ? 60 : String(v).length;
      if (n > longest) longest = n;
    }
    return Math.round(Math.min(Math.max(longest * this.charWidth + cellSpace, 80), 460));
  }

  private renderHead(): void {
    this.head.replaceChildren(...this.columns.map((c, k) => {
      const sorted = this.sort?.column === k;
      const cell = h('div', {
        class: 'hcell' + (isNumeric(c.type) ? ' num' : ''), role: 'columnheader', title: `${c.name} (${c.type})`,
        'aria-sort': sorted ? (this.sort!.desc ? 'descending' : 'ascending') : 'none',
      }, h('span', { class: 'hname' }, c.name), sorted ? h('span', { class: 'arrow' }, this.sort!.desc ? '↓' : '↑') : null,
      h('span', { class: 'resize', 'aria-hidden': 'true' }));
      cell.style.width = `${this.widths[k]}px`;
      cell.addEventListener('click', e => {
        if ((e.target as HTMLElement).classList.contains('resize')) return;
        this.toggleSort(k);
      });
      cell.querySelector('.resize')!.addEventListener('mousedown', e => this.resize(e as MouseEvent, k));
      return cell;
    }));
    const total = this.widths.reduce((a, b) => a + b, 0);
    this.head.style.width = this.body.style.width = `${total}px`;
  }

  private resize(e: MouseEvent, k: number): void {
    e.preventDefault();
    e.stopPropagation();
    const startX = e.clientX;
    const start = this.widths[k];
    const move = (m: MouseEvent) => {
      this.widths[k] = Math.max(40, start + m.clientX - startX);
      this.renderHead();
      this.draw();
    };
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  }

  private toggleSort(k: number): void {
    const selectedRow = this.selected >= 0 ? this.order[this.selected] : -1;
    const activeRow = this.order[this.active.row] ?? -1;
    if (this.sort?.column !== k) this.sort = { column: k, desc: false };
    else if (!this.sort.desc) this.sort = { column: k, desc: true };
    else this.sort = null;
    this.order = this.rows.map((_, i) => i);
    if (this.sort) {
      const { column, desc } = this.sort;
      const type = this.columns[column].type;
      this.order.sort((a, b) => {
        const x = this.rows[a][column];
        const y = this.rows[b][column];
        // Nulls sort last either way.
        if (x === null || x === undefined) return y === null || y === undefined ? a - b : 1;
        if (y === null || y === undefined) return -1;
        const c = compare(x, y, type);
        return (desc ? -c : c) || a - b;
      });
    }
    if (selectedRow >= 0) this.selected = this.order.indexOf(selectedRow);
    // Keyboard movement continues from the same row in its new place.
    if (activeRow >= 0) this.active = { ...this.active, row: this.order.indexOf(activeRow) };
    this.renderHead();
    this.draw();
  }

  private schedule(): void {
    if (this.frame) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = 0;
      this.draw();
    });
  }

  private draw(): void {
    const n = this.order.length;
    this.body.style.height = `${n * rowHeight}px`;
    this.scroller.setAttribute('aria-rowcount', String(n + 1));
    const view = this.scroller.clientHeight;
    const top = Math.max(0, this.scroller.scrollTop - rowHeight);
    const first = Math.max(0, Math.floor(top / rowHeight) - overscan);
    const last = Math.min(n, Math.ceil((top + view) / rowHeight) + overscan);
    const frag = document.createDocumentFragment();
    for (let r = first; r < last; r++) {
      const data = this.rows[this.order[r]];
      const row = h('div', {
        class: 'grow' + (r === this.selected ? ' sel' : '') + (r % 2 ? ' odd' : ''), role: 'row',
        'data-r': r, 'aria-rowindex': r + 2, 'aria-selected': String(r === this.selected),
      });
      row.style.transform = `translateY(${r * rowHeight}px)`;
      for (let k = 0; k < this.columns.length; k++) {
        const type = this.columns[k].type;
        const cell = h('div', { class: 'gcell' + (isNumeric(type) ? ' num' : ''), role: 'gridcell', 'data-c': k });
        if (r === this.active.row && k === this.active.col) cell.classList.add('active');
        cell.style.width = `${this.widths[k]}px`;
        renderCell(cell, data[k], type);
        row.append(cell);
      }
      frag.append(row);
    }
    this.body.replaceChildren(frag);
  }

  /** Closes the open row, returning focus to the grid. */
  deselect(): void {
    if (this.selected >= 0) this.select(-1);
    this.scroller.focus();
  }

  private select(r: number): void {
    this.selected = r;
    this.draw();
    this.onSelect(r >= 0 ? this.rows[this.order[r]] : null, this.columns);
  }

  private key(e: KeyboardEvent): void {
    const n = this.order.length;
    if (!n || e.ctrlKey || e.metaKey || e.altKey) return;
    const page = Math.max(1, Math.floor(this.scroller.clientHeight / rowHeight) - 1);
    let { row, col } = this.active;
    switch (e.key) {
      case 'ArrowDown': case 'j': row++; break;
      case 'ArrowUp': case 'k': row--; break;
      case 'ArrowRight': case 'l': col++; break;
      case 'ArrowLeft': case 'h': col--; break;
      case 'PageDown': row += page; break;
      case 'PageUp': row -= page; break;
      case 'Home': if (e.shiftKey) row = 0; else col = 0; break;
      case 'End': if (e.shiftKey) row = n - 1; else col = this.columns.length - 1; break;
      case 'g': row = 0; break;
      case 'G': row = n - 1; break;
      case 'Enter': case ' ': this.select(this.selected === row ? -1 : row); e.preventDefault(); return;
      case 'Escape': if (this.selected < 0) return; this.select(-1); e.preventDefault(); return;
      case 'c': this.onCopy(plain(this.rows[this.order[row]][col])); e.preventDefault(); return;
      case 's': this.toggleSort(col); e.preventDefault(); return;
      default: return;
    }
    e.preventDefault();
    this.active = { row: clamp(row, 0, n - 1), col: clamp(col, 0, this.columns.length - 1) };
    this.reveal();
    if (this.selected >= 0 && this.selected !== this.active.row) this.select(this.active.row);
    else this.draw();
  }

  private reveal(): void {
    const s = this.scroller;
    const headH = this.head.offsetHeight;
    const y = this.active.row * rowHeight;
    if (y < s.scrollTop) s.scrollTop = y;
    else if (y + rowHeight > s.scrollTop + s.clientHeight - headH) s.scrollTop = y + rowHeight - s.clientHeight + headH;
    let x = 0;
    for (let k = 0; k < this.active.col; k++) x += this.widths[k];
    const w = this.widths[this.active.col] ?? 0;
    if (x < s.scrollLeft) s.scrollLeft = x;
    else if (x + w > s.scrollLeft + s.clientWidth) s.scrollLeft = x + w - s.clientWidth;
  }
}

function clamp(v: number, lo: number, hi: number): number {
  return Math.max(lo, Math.min(hi, v));
}

function compare(x: unknown, y: unknown, type: string): number {
  if (isNumeric(type)) {
    const a = Number(typeof x === 'object' ? String(x) : x);
    const b = Number(typeof y === 'object' ? String(y) : y);
    if (Number.isNaN(a) || Number.isNaN(b)) return Number.isNaN(a) ? (Number.isNaN(b) ? 0 : 1) : -1;
    return a - b;
  }
  if (typeof x === 'boolean' && typeof y === 'boolean') return Number(x) - Number(y);
  if (typeof x === 'number' && typeof y === 'number') return x - y;
  if (type === 'datetime' && typeof x === 'string' && typeof y === 'string') {
    const a = sortableDatetime(x);
    const b = sortableDatetime(y);
    return a < b ? -1 : a > b ? 1 : 0;
  }
  if (type === 'timespan' && typeof x === 'string' && typeof y === 'string') {
    const a = timespanTicks(x);
    const b = timespanTicks(y);
    if (!Number.isNaN(a) && !Number.isNaN(b)) return a - b;
  }
  const a = typeof x === 'string' ? x : JSON.stringify(x);
  const b = typeof y === 'string' ? y : JSON.stringify(y);
  return a < b ? -1 : a > b ? 1 : 0;
}

/** A datetime as text whose order is its time order: the server drops a
 * zero fraction, and "." sorts before "Z", so fractions are padded. */
function sortableDatetime(s: string): string {
  const m = /^(.*?\d\d:\d\d:\d\d)(?:\.(\d+))?Z?$/.exec(s);
  return m ? `${m[1]}.${(m[2] ?? '').padEnd(7, '0')}` : s;
}

/** A timespan such as -1.02:03:04.5 in ticks, or NaN. */
function timespanTicks(s: string): number {
  const m = /^(-)?(?:(\d+)\.)?(\d+):(\d+):(\d+)(?:\.(\d+))?$/.exec(s);
  if (!m) return NaN;
  const [, sign, d = '0', h, mi, se, f = ''] = m;
  const ticks = ((Number(d) * 24 + Number(h)) * 60 + Number(mi)) * 60 * 1e7 + Number(se) * 1e7 + Number(f.padEnd(7, '0').slice(0, 7));
  return sign ? -ticks : ticks;
}
