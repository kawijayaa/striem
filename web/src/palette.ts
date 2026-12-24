// The Ctrl+K palette: tables, fields, queries, tasks and actions.

import { h } from './dom';

export type Command = { group: string; label: string; detail?: string; run: () => void };

export class Palette {
  readonly el: HTMLElement;
  private input: HTMLInputElement;
  private list: HTMLElement;
  private items: Command[] = [];
  private shown: Command[] = [];
  private active = 0;
  private restore: HTMLElement | null = null;

  constructor(private source: () => Command[], placeholder: string) {
    this.input = h('input', {
      class: 'pinput', type: 'text', role: 'combobox', 'aria-expanded': 'true', 'aria-controls': 'plist',
      'aria-autocomplete': 'list', 'aria-label': 'Command', placeholder,
      spellcheck: 'false', autocomplete: 'off',
    });
    this.list = h('div', { class: 'plist', id: 'plist', role: 'listbox' });
    this.el = h('div', { class: 'palette', role: 'dialog', 'aria-label': 'Command palette' }, this.input, this.list);
    this.el.hidden = true;
    this.input.addEventListener('input', () => this.filter());
    this.input.addEventListener('keydown', e => this.key(e));
    this.input.addEventListener('blur', () => setTimeout(() => {
      if (!this.el.contains(document.activeElement)) this.close(false);
    }, 0));
    this.list.addEventListener('mousedown', e => {
      e.preventDefault();
      const item = (e.target as HTMLElement).closest('[data-i]') as HTMLElement | null;
      if (item) this.choose(Number(item.dataset.i));
    });
    // Only when the mouse moves, not when the list scrolls under it.
    this.list.addEventListener('mousemove', e => {
      const item = (e.target as HTMLElement).closest('[data-i]') as HTMLElement | null;
      if (!item || Number(item.dataset.i) === this.active) return;
      const old = this.list.querySelector('.active');
      old?.classList.remove('active');
      old?.setAttribute('aria-selected', 'false');
      old?.removeAttribute('id');
      item.classList.add('active');
      item.setAttribute('aria-selected', 'true');
      item.id = 'popt-active';
      this.active = Number(item.dataset.i);
    });
  }

  get isOpen(): boolean {
    return !this.el.hidden;
  }

  open(query = ''): void {
    if (!this.isOpen) this.restore = document.activeElement as HTMLElement | null;
    this.items = this.source();
    this.el.hidden = false;
    this.input.value = query;
    this.filter();
    this.input.focus();
    this.input.select();
  }

  close(refocus = true): void {
    if (!this.isOpen) return;
    this.el.hidden = true;
    if (refocus) this.restore?.focus();
    this.restore = null;
  }

  private filter(): void {
    const q = this.input.value.trim().toLowerCase();
    const scored: { c: Command; s: number }[] = [];
    for (const c of this.items) {
      const s = score(`${c.group} ${c.label}`.toLowerCase(), c.label.toLowerCase(), q);
      if (s >= 0) scored.push({ c, s });
    }
    scored.sort((a, b) => a.s - b.s);
    this.shown = scored.slice(0, 200).map(x => x.c);
    this.active = 0;
    this.render();
  }

  private render(): void {
    let group = '';
    const nodes: HTMLElement[] = [];
    this.shown.forEach((c, i) => {
      if (c.group !== group && !this.input.value.trim()) {
        group = c.group;
        nodes.push(h('div', { class: 'pgroup', role: 'presentation' }, group));
      }
      nodes.push(h('div', {
        class: 'popt' + (i === this.active ? ' active' : ''), role: 'option', 'data-i': i,
        id: i === this.active ? 'popt-active' : false, 'aria-selected': String(i === this.active),
      }, h('span', { class: 'plabel' }, c.label), h('span', { class: 'pdetail' }, c.detail ?? (this.input.value.trim() ? c.group : ''))));
    });
    if (!nodes.length) nodes.push(h('div', { class: 'pnone' }, 'No matches'));
    this.list.replaceChildren(...nodes);
    this.input.setAttribute('aria-activedescendant', this.shown.length ? 'popt-active' : '');
    this.list.querySelector('.active')?.scrollIntoView({ block: 'nearest' });
  }

  private key(e: KeyboardEvent): void {
    const n = this.shown.length;
    switch (e.key) {
      case 'ArrowDown': this.active = n ? (this.active + 1) % n : 0; break;
      case 'ArrowUp': this.active = n ? (this.active - 1 + n) % n : 0; break;
      case 'PageDown': this.active = Math.min(n - 1, this.active + 10); break;
      case 'PageUp': this.active = Math.max(0, this.active - 10); break;
      case 'Enter': this.choose(this.active); e.preventDefault(); return;
      case 'Escape': this.close(); e.preventDefault(); return;
      default: return;
    }
    e.preventDefault();
    this.render();
  }

  private choose(i: number): void {
    const c = this.shown[i];
    if (!c) return;
    this.close();
    c.run();
  }
}

/** Lower is better; -1 does not match. Labels outrank groups. */
function score(text: string, label: string, q: string): number {
  if (!q) return 0;
  if (label.startsWith(q)) return 0;
  const at = label.indexOf(q);
  if (at >= 0) return 1 + at / 100;
  const words = q.split(/\s+/);
  if (words.every(w => text.includes(w))) return 3;
  let j = 0;
  for (let i = 0; i < label.length && j < q.length; i++) if (label[i] === q[j]) j++;
  return j === q.length ? 4 : -1;
}
