// The query editor: CodeMirror with KQL highlighting, our own completion,
// server-side validation and block-wise running.

import { defaultKeymap, history, historyKeymap, toggleComment } from '@codemirror/commands';
import { bracketMatching, HighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { Compartment, EditorState, Prec, StateEffect, StateField, type Extension } from '@codemirror/state';
import {
  Decoration, drawSelection, EditorView, highlightActiveLine, keymap, lineNumbers, ViewPlugin,
  type DecorationSet, type ViewUpdate,
} from '@codemirror/view';
import { tags } from '@lezer/highlight';
import type { Schema } from './api';
import { h } from './dom';
import { blockAt, context, keywords, kqlLanguage, type Block } from './kql';

/** A query that was run, followed through later edits. */
export type Tracked = { block: Block; from: number; to: number; gone: boolean; selection: boolean };

export type Diagnostic = { from: number; to: number; message: string };

const setDiagnostic = StateEffect.define<Diagnostic | null>();

const diagnosticField = StateField.define<Diagnostic | null>({
  create: () => null,
  update(value, tr) {
    for (const e of tr.effects) if (e.is(setDiagnostic)) return e.value;
    if (value && tr.docChanged) {
      const from = tr.changes.mapPos(value.from, 1);
      const to = Math.max(from, tr.changes.mapPos(value.to, -1));
      return { ...value, from, to };
    }
    return value;
  },
  provide: f => EditorView.decorations.from(f, (d): DecorationSet => {
    if (!d) return Decoration.none;
    if (d.to > d.from) return Decoration.set([Decoration.mark({ class: 'cm-diag' }).range(d.from, d.to)]);
    return Decoration.none;
  }),
});

const highlight = HighlightStyle.define([
  { tag: tags.keyword, class: 'tk' },
  { tag: tags.string, class: 'ts' },
  { tag: [tags.number, tags.bool, tags.null], class: 'tn' },
  { tag: tags.comment, class: 'tc' },
]);

type Item = { label: string; kind: string; apply: string; caret: number; from?: number };

const kindLetter: Record<string, string> = { table: 'T', column: 'c', key: '.', function: 'ƒ', aggregate: 'Σ', operator: '|', keyword: 'k' };

export type EditorOptions = {
  doc: string;
  schema: () => Schema | null;
  onRun: (block: Block) => void;
  onChange: (doc: string) => void;
  onCursor: (line: number, column: number) => void;
  validate: (block: Block, signal: AbortSignal) => Promise<Diagnostic | null>;
  onDiagnostic: () => void;
  /** The keys found under path (a column, then .key or ['key'] steps) in table. */
  keys: (table: string, path: string) => Promise<string[]>;
};

export class Editor {
  readonly view: EditorView;
  private vimMode = new Compartment();
  private completer: Completer;
  private validation: AbortController | null = null;
  private timer = 0;
  private tracked = new Set<Tracked>();

  constructor(parent: HTMLElement, private options: EditorOptions) {
    this.completer = new Completer(options.schema, options.keys);
    const completer = this.completer;
    const self = this;
    const extensions: Extension[] = [
      this.vimMode.of([]),
      lineNumbers(),
      history(),
      drawSelection(),
      highlightActiveLine(),
      bracketMatching(),
      kqlLanguage,
      syntaxHighlighting(highlight),
      diagnosticField,
      EditorView.lineWrapping,
      EditorView.contentAttributes.of({ 'aria-label': 'Query', spellcheck: 'false', autocapitalize: 'off', autocorrect: 'off' }),
      Prec.highest(keymap.of([
        { key: 'ArrowDown', run: () => completer.move(1) },
        { key: 'ArrowUp', run: () => completer.move(-1) },
        { key: 'PageDown', run: () => completer.move(8) },
        { key: 'PageUp', run: () => completer.move(-8) },
        { key: 'Enter', run: v => completer.accept(v, true) },
        { key: 'Tab', run: v => completer.accept(v) },
        // Stopped here, or the same key would also stop the running query.
        { key: 'Escape', run: () => completer.close(), stopPropagation: true },
        { key: 'Mod-Enter', run: v => (self.run(v), true) },
        { key: 'Shift-Enter', run: v => (self.run(v), true) },
        { key: 'Ctrl-Space', run: v => (completer.open(v, true), true) },
        { key: 'Mod-/', run: toggleComment },
      ])),
      keymap.of([...defaultKeymap, ...historyKeymap]),
      ViewPlugin.define(view => {
        completer.attach(view);
        return {
          update(u: ViewUpdate) {
            completer.update(u);
            if (u.docChanged) {
              for (const t of self.tracked) {
                t.from = u.changes.mapPos(t.from, 1);
                t.to = u.changes.mapPos(t.to, -1);
                if (t.from >= t.to) t.gone = true;
              }
              self.options.onChange(u.state.doc.toString());
              self.scheduleValidate();
            }
            if (u.selectionSet || u.docChanged) self.reportCursor();
          },
          destroy: () => completer.close(),
        };
      }),
      EditorView.domEventHandlers({ blur: () => { completer.close(); } }),
    ];
    this.view = new EditorView({ parent, state: EditorState.create({ doc: options.doc, extensions }) });
    this.reportCursor();
    this.scheduleValidate();
  }

  private reportCursor(): void {
    const pos = this.view.state.selection.main.head;
    const line = this.view.state.doc.lineAt(pos);
    this.options.onCursor(line.number, pos - line.from + 1);
  }

  /** The selection, or else the query block under the cursor. */
  current(): Block {
    const state = this.view.state;
    const sel = state.selection.main;
    if (!sel.empty) return { text: state.sliceDoc(sel.from, sel.to), from: sel.from, to: sel.to };
    return blockAt(state.doc.toString(), sel.head);
  }

  /** Follows block through edits until untrack. */
  track(block: Block): Tracked {
    const whole = blockAt(this.text, block.from);
    const t = { block, from: block.from, to: block.to, gone: false, selection: whole.from !== block.from || whole.to !== block.to };
    this.tracked.add(t);
    return t;
  }

  untrack(t: Tracked | null): void {
    if (t) this.tracked.delete(t);
  }

  /** The tracked query where it is now, or null once its text was edited. */
  unedited(t: Tracked): Block | null {
    if (t.gone || this.view.state.sliceDoc(t.from, t.to) !== t.block.text) return null;
    return { text: t.block.text, from: t.from, to: t.to };
  }

  /** The tracked query as it reads now, with any edits, or null once deleted. */
  latest(t: Tracked): Block | null {
    if (t.gone) return null;
    // A selection that was run stays that selection while it is unedited.
    if (t.selection) {
      const same = this.unedited(t);
      if (same) return same;
    }
    return blockAt(this.text, t.from);
  }

  private run(_view: EditorView): void {
    this.completer.close();
    const block = this.current();
    if (hasCode(block.text)) {
      this.showDiagnostic(null);
      this.options.onRun(block);
    }
  }

  private scheduleValidate(): void {
    // A reply about the text before this edit would mark the wrong place.
    this.validation?.abort();
    clearTimeout(this.timer);
    this.timer = window.setTimeout(() => void this.validateNow(), 450);
  }

  private async validateNow(): Promise<void> {
    this.validation?.abort();
    const block = this.current();
    if (!hasCode(block.text)) {
      this.showDiagnostic(null);
      return;
    }
    const controller = new AbortController();
    this.validation = controller;
    try {
      const d = await this.options.validate(block, controller.signal);
      if (!controller.signal.aborted) this.showDiagnostic(d);
    } catch {
      // Validation is advisory; a failed request leaves things as they are.
    }
  }

  /** Shows a diagnostic; null clears it. */
  showDiagnostic(d: Diagnostic | null): void {
    if (d) {
      const len = this.view.state.doc.length;
      d = { ...d, from: Math.min(d.from, len), to: Math.min(d.to, len) };
    }
    this.view.dispatch({ effects: setDiagnostic.of(d) });
    this.options.onDiagnostic();
  }

  diagnostic(): Diagnostic | null {
    return this.view.state.field(diagnosticField);
  }

  /** Maps a 1-based line and column in block to a document range around one word. */
  rangeIn(block: Block, line: number, column: number): { from: number; to: number } {
    const lines = block.text.split('\n');
    let offset = 0;
    for (let i = 0; i < Math.min(line - 1, lines.length - 1); i++) offset += lines[i].length + 1;
    const lineText = lines[Math.min(line, lines.length) - 1] ?? '';
    // The server counts columns in characters; an emoji is two UTF-16
    // units here.
    const chars = [...lineText];
    const col = Math.min(chars.slice(0, Math.max(column - 1, 0)).join('').length, lineText.length);
    let end = col;
    while (end < lineText.length && /[\w.-]/.test(lineText[end])) end++;
    if (end === col) end = Math.min(col + 1, lineText.length);
    let from = block.from + offset + col;
    let to = block.from + offset + end;
    if (to === from && from > block.from) from--;
    to = Math.max(to, from);
    return { from, to };
  }

  get text(): string {
    return this.view.state.doc.toString();
  }

  /** Replaces the block (or the document when it is empty) with text. */
  replaceBlock(text: string): void {
    const block = this.current();
    const from = block.text.trim() ? block.from : this.view.state.selection.main.head;
    const to = block.text.trim() ? block.to : from;
    this.view.dispatch({ changes: { from, to, insert: text }, selection: { anchor: from + text.length } });
  }

  /** Adds line to target, the block whose results are on screen, or to the
   * block under the cursor when target has since been deleted. The line
   * goes before a final take or limit, which only trims the preview, so a
   * filter searches every row rather than the sample. */
  appendToBlock(line: string, target: Block | null = null): Block {
    const doc = this.text;
    const block = target ?? blockAt(doc, this.view.state.selection.main.head);
    if (!block.text.trim()) {
      this.replaceBlock(line);
      return this.current();
    }
    const take = /\n?[ \t]*\|[ \t]*(take|limit)[ \t]+\d+\s*$/i.exec(block.text);
    const at = take ? block.from + take.index : block.to - (block.text.length - block.text.trimEnd().length);
    const insert = '\n' + line;
    this.view.dispatch({ changes: { from: at, insert }, selection: { anchor: block.to + insert.length } });
    const text = this.text.slice(block.from, block.to + insert.length);
    return { text, from: block.from, to: block.to + insert.length };
  }

  insert(text: string): void {
    const sel = this.view.state.selection.main;
    // Keep a name apart from a word or number it would join.
    const before = this.view.state.sliceDoc(Math.max(sel.from - 1, 0), sel.from);
    if (/[\w)\]'"]/.test(before) && /^[\w\[]/.test(text)) text = ' ' + text;
    this.view.dispatch({ changes: { from: sel.from, to: sel.to, insert: text }, selection: { anchor: sel.from + text.length } });
    this.view.focus();
  }

  setDoc(text: string): void {
    this.view.dispatch({ changes: { from: 0, to: this.view.state.doc.length, insert: text }, selection: { anchor: text.length } });
  }

  focus(): void {
    this.view.focus();
  }

  runCurrent(): void {
    this.run(this.view);
  }

  async setVim(on: boolean): Promise<void> {
    let ext: Extension = [];
    if (on) {
      const { vim } = await import('@replit/codemirror-vim');
      ext = vim();
    }
    this.view.dispatch({ effects: this.vimMode.reconfigure(ext) });
  }
}

class Completer {
  private view: EditorView | null = null;
  private dom: HTMLElement | null = null;
  private items: Item[] = [];
  private selected = 0;
  // The first option in view.
  private top = 0;
  private from = 0;
  private explicit = false;
  private keyCache = new Map<string, string[] | Promise<string[]>>();
  // The key path whose keys the popup waits for, while the cursor stays in it.
  private waiting: string | null = null;

  constructor(private schema: () => Schema | null, private fetchKeys: EditorOptions['keys']) {}

  attach(view: EditorView): void {
    this.view = view;
    view.scrollDOM.addEventListener('scroll', () => this.position(true));
  }

  update(u: ViewUpdate): void {
    // Any edit or move drops the wait; typing in the same path renews it.
    if (u.docChanged || u.selectionSet) this.waiting = null;
    const typed = u.transactions.some(tr => tr.isUserEvent('input.type'));
    if (typed) {
      const pos = u.state.selection.main.head;
      const ch = u.state.sliceDoc(pos - 1, pos);
      if (/[\w|.-]/.test(ch) || (ch === ' ' && this.dom)) this.open(u.view, false);
      else this.close();
    } else if (this.dom && (u.docChanged || u.selectionSet)) {
      this.open(u.view, this.explicit);
    } else if (this.dom && u.geometryChanged) {
      this.position();
    }
  }

  open(view: EditorView, explicit: boolean): void {
    const schema = this.schema();
    if (!schema) return;
    const state = view.state;
    const pos = state.selection.main.head;
    if (!state.selection.main.empty) return void this.close();
    const block = blockAt(state.doc.toString(), pos);
    const tableNames = new Set(schema.tables.map(t => t.name));
    const start = Math.min(block.from, pos);
    const ctx = context(state.sliceDoc(start, pos), start, tableNames);
    if (ctx.quiet) return void this.close();
    const nested = this.nested(view, schema, ctx.tables, state.sliceDoc(start, pos), pos);
    if (nested === 'pending') return void this.close();
    if (nested) {
      ctx.word = nested.word;
      ctx.from = nested.from;
    } else if (!ctx.word && !explicit && !ctx.operator) return void this.close();
    const items = nested ? nested.items : this.candidates(schema, ctx, block.text);
    const word = ctx.word.toLowerCase();
    const ranked = items
      .map((item, i) => ({ item, i, score: rank(item.label.toLowerCase(), word) }))
      .filter(x => x.score >= 0)
      // Keys arrive most common first; other names rank shorter first.
      .sort((a, b) => a.score - b.score || (nested ? a.i - b.i : a.item.label.length - b.item.label.length || a.item.label.localeCompare(b.item.label)))
      .slice(0, 60)
      .map(x => x.item);
    if (!ranked.length || (ranked.length === 1 && ranked[0].label === ctx.word)) return void this.close();
    this.items = ranked;
    this.from = ctx.from;
    this.explicit = explicit;
    this.selected = 0;
    this.render();
  }

  /** Keys for a path being typed after a dynamic column, as in
   * Event.EventData.Ima: null when the cursor is not in such a path,
   * 'pending' while the keys load (the popup reopens when they arrive). */
  private nested(view: EditorView, schema: Schema, inScope: string[], before: string, pos: number):
    { items: Item[]; word: string; from: number } | 'pending' | null {
    const m = /([A-Za-z_]\w*)((?:\.[A-Za-z_]\w*|\['(?:[^'\\]|\\.)*'\]|\["(?:[^"\\]|\\.)*"\])*)\.([A-Za-z_]\w*)?$/.exec(before);
    if (!m || /[\w.\]]$/.test(before.slice(0, m.index))) return null;
    const [, root, steps, partial = ''] = m;
    const candidates = schema.tables.filter(t => t.columns.some(c => c.name === root && c.type === 'dynamic'));
    const table = candidates.find(t => inScope.includes(t.name)) ?? (inScope.length ? undefined : candidates[0]);
    if (!table) return null;
    const path = root + steps;
    const id = `${table.name}\u0000${path}`;
    let keys = this.keyCache.get(id);
    if (!keys) {
      const fetching = this.fetchKeys(table.name, path).then(k => k, () => null);
      keys = fetching.then(k => k ?? []);
      this.keyCache.set(id, keys);
      void fetching.then(k => {
        // A failed fetch is forgotten, so the next attempt asks again.
        if (k === null) this.keyCache.delete(id);
        else this.keyCache.set(id, k);
        if (this.view === view && this.waiting === id && view.hasFocus && k?.length) this.open(view, true);
      });
    }
    if (keys instanceof Promise) {
      this.waiting = id;
      return 'pending';
    }
    const dot = pos - partial.length - 1;
    // Keys that are not plain names replace the dot with ['key'].
    if (!keys.length) return null;
    const items = keys.map(k => {
      if (/^[A-Za-z_]\w*$/.test(k)) return { label: k, kind: 'key', apply: k, caret: k.length };
      const apply = `['${k.replace(/\\/g, '\\\\').replace(/'/g, "\\'")}']`;
      return { label: k, kind: 'key', apply, caret: apply.length, from: dot };
    });
    return { items, word: partial, from: pos - partial.length };
  }

  private candidates(schema: Schema, ctx: ReturnType<typeof context>, blockText: string): Item[] {
    const fn = (label: string, kind: string): Item => ({ label, kind, apply: label + '()', caret: label.length + 1 });
    const plain = (label: string, kind: string, suffix = ''): Item => ({ label, kind, apply: label + suffix, caret: label.length + suffix.length });
    if (ctx.operator) return schema.operators.map(op => plain(op, 'operator', ' '));
    const out: Item[] = [];
    const seen = new Set<string>();
    const add = (item: Item) => {
      if (seen.has(item.label)) return;
      seen.add(item.label);
      out.push(item);
    };
    const tables = ctx.tables.length ? schema.tables.filter(t => ctx.tables.includes(t.name)) : [];
    for (const t of tables) for (const c of t.columns) add(plain(identifier(c.name), 'column'));
    for (const m of blockText.matchAll(/\b([A-Za-z_]\w*)\s*=(?![=~])/g)) add(plain(m[1], 'column'));
    if (ctx.aggregate) for (const a of schema.aggregates) add(fn(a, 'aggregate'));
    for (const t of schema.tables) add(plain(t.name, 'table'));
    for (const f of schema.functions) add(fn(f, 'function'));
    if (!ctx.aggregate) for (const a of schema.aggregates) add(fn(a, 'aggregate'));
    if (!tables.length) for (const t of schema.tables) for (const c of t.columns) add(plain(identifier(c.name), 'column'));
    for (const k of keywords) if (!k.includes('-')) add(plain(k, 'keyword', ' '));
    return out;
  }

  private render(): void {
    if (!this.dom) {
      this.dom = h('div', { class: 'complete', id: 'cm-complete', role: 'listbox', 'aria-label': 'Completions', tabindex: -1 });
      this.dom.addEventListener('mousedown', e => {
        const li = (e.target as HTMLElement).closest('[data-i]') as HTMLElement | null;
        e.preventDefault();
        if (li && this.view) {
          this.selected = Number(li.dataset.i);
          this.accept(this.view);
        }
      });
      this.dom.addEventListener('mousemove', e => {
        const li = (e.target as HTMLElement).closest('[data-i]') as HTMLElement | null;
        if (!li || Number(li.dataset.i) === this.selected) return;
        this.selected = Number(li.dataset.i);
        for (const x of this.dom!.children) {
          x.classList.toggle('sel', x === li);
          x.setAttribute('aria-selected', String(x === li));
        }
        this.view?.contentDOM.setAttribute('aria-activedescendant', li.id);
      });
      document.body.append(this.dom);
    }
    // A window of options rather than a scrolling list: the editor keeps
    // focus and points at the selected option.
    const shown = 10;
    const top = Math.max(0, Math.min(Math.max(this.top, this.selected - shown + 1), this.selected, this.items.length - shown));
    this.top = top;
    this.dom.replaceChildren(...this.items.slice(top, top + shown).map((item, j) => ({ item, i: top + j })).map(({ item, i }) =>
      h('div', { class: i === this.selected ? 'opt sel' : 'opt', role: 'option', 'aria-selected': String(i === this.selected), 'data-i': i, id: `cm-complete-${i}` },
        h('span', { class: 'kind' }, kindLetter[item.kind] ?? ''), item.label)));
    this.position();
    const content = this.view?.contentDOM;
    content?.setAttribute('aria-controls', 'cm-complete');
    content?.setAttribute('aria-activedescendant', `cm-complete-${this.selected}`);
  }

  /** Places the popup at its word; after a scroll, closes it if the word
   * went out of view. */
  private position(scrolled = false): void {
    if (!this.dom || !this.view) return;
    const from = this.from;
    // Layout may only be read in CodeMirror's measure phase.
    this.view.requestMeasure({
      key: this,
      read: view => {
        const coords = view.coordsAtPos(from);
        const box = view.scrollDOM.getBoundingClientRect();
        return coords && scrolled && (coords.bottom <= box.top || coords.top >= box.bottom) ? null : coords;
      },
      write: coords => {
        const dom = this.dom;
        if (!dom) return;
        if (!coords) return void this.close();
        const height = dom.offsetHeight;
        const below = coords.bottom + 2;
        const top = below + height > window.innerHeight && coords.top - height - 2 > 0 ? coords.top - height - 2 : below;
        dom.style.left = `${Math.max(0, Math.min(coords.left - 18, window.innerWidth - dom.offsetWidth))}px`;
        dom.style.top = `${top}px`;
      },
    });
  }


  move(by: number): boolean {
    if (!this.dom) return false;
    const n = this.items.length;
    this.selected = Math.abs(by) === 1 ? (this.selected + by + n) % n : Math.max(0, Math.min(n - 1, this.selected + by));
    this.render();
    return true;
  }

  accept(view: EditorView, enter = false): boolean {
    if (!this.dom) return false;
    const item = this.items[this.selected];
    const pos = view.state.selection.main.head;
    // Enter after a word that is already complete starts a new line.
    if (enter && view.state.sliceDoc(this.from, pos) === item.label) {
      this.close();
      return false;
    }
    // Replace the whole word, including any part after the cursor.
    let end = pos;
    const line = view.state.doc.lineAt(pos);
    while (end < line.to && /[\w-]/.test(view.state.sliceDoc(end, end + 1))) end++;
    let apply = item.apply;
    let caret = item.caret;
    if (apply.endsWith('()') && view.state.sliceDoc(end, end + 1) === '(') {
      apply = apply.slice(0, -2);
      caret = apply.length + 1;
    }
    this.close();
    const from = item.from ?? this.from;
    view.dispatch({
      changes: { from, to: end, insert: apply },
      selection: { anchor: from + caret },
      userEvent: 'input.complete',
    });
    return true;
  }

  close(): boolean {
    if (!this.dom) return false;
    this.dom.remove();
    this.dom = null;
    this.view?.contentDOM.removeAttribute('aria-controls');
    this.view?.contentDOM.removeAttribute('aria-activedescendant');
    this.items = [];
    return true;
  }
}

/** Lower is better; -1 does not match. */
function rank(label: string, word: string): number {
  if (!word) return 0;
  if (label.startsWith(word)) return 0;
  const parts = label.split(/[_-]/);
  if (parts.some(p => p.startsWith(word))) return 1;
  const at = label.indexOf(word);
  if (at >= 0) return 2;
  // Subsequence match, such as "dc" for "dcount".
  let j = 0;
  for (let i = 0; i < label.length && j < word.length; i++) if (label[i] === word[j]) j++;
  return j === word.length ? 3 : -1;
}

function identifier(name: string): string {
  return /^[A-Za-z_][A-Za-z0-9_]*$/.test(name) ? name : `['${name.replace(/\\/g, '\\\\').replace(/'/g, "\\'")}']`;
}

/** Whether text holds anything but blank lines and // comments. */
export function hasCode(text: string): boolean {
  return text.split('\n').some(l => l.trim() && !l.trim().startsWith('//'));
}
