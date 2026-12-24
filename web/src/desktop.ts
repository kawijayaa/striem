// What only the desktop application shows: a first screen, and the dialog
// that opens files. Loaded only there.

import './desktop.css';
import { APIError, request } from './api';
import { h } from './dom';

type Settings = {
  table: string;
  format: string;
  timestampPath: string;
  timestampFormat: string;
  timezone: string;
  timestampYear: number;
  pattern: string;
  delimiter: string;
  recordsPath: string;
  skipInvalidTimes: boolean;
  skipInvalidRecords: boolean;
};

type Preview = {
  id: number;
  name: string;
  path: string;
  size: number;
  settings: Settings;
  note?: string;
  error?: string;
  fields: string[];
  columns: string[];
  rows: string[][];
  times: string[];
  timeError?: string;
};

type Chosen = { preview: Preview; settings: Settings; loading: boolean; turn: number };

const formats: [string, string][] = [
  ['json', 'JSON'], ['csv', 'CSV'], ['tsv', 'TSV'], ['evtx', 'Windows event log (EVTX)'],
  ['text', 'Text lines'], ['zeek', 'Zeek'], ['w3c', 'W3C (IIS, CloudFront)'],
];

const post = <T>(path: string, body: unknown = {}) =>
  request<T>(`/api/desktop/${path}`, { method: 'POST', body: JSON.stringify(body) });

const messageOf = (e: unknown) => (e instanceof Error ? e.message : 'Something went wrong.');

let chosen: Chosen[] = [];
let current = 0;
let opening = false;
let dialog: HTMLDialogElement | null = null;

/** Connects the window: files dropped on it, or named when it started. */
export async function connect(): Promise<void> {
  window.addEventListener('striem:files', () => void refresh());
  document.body.setAttribute('data-file-drop-target', '');
  await refresh();
  // The runtime passes dropped files on. It exists only in the window.
  const runtime = '/wails/runtime.js';
  await import(/* @vite-ignore */ runtime);
}

/** The first screen, before any file is open. */
export function welcome(root: HTMLElement): void {
  const button = h('button', { type: 'button', class: 'btn primary', onclick: () => void pick() }, 'Open files…');
  root.replaceChildren(h('div', { class: 'screen' },
    h('h1', {}, 'Drop a log file'),
    h('p', {}, 'Drop one or more files on this window to query them with KQL. JSON, CSV, EVTX, Zeek, W3C and plain text logs work, gzipped or not. The files are only read.'),
    button));
  button.focus();
}

/** Asks for files, then shows how they would be imported. */
export async function pick(): Promise<void> {
  try {
    show(await post<Preview[]>('pick'));
  } catch (e) {
    fail(messageOf(e));
  }
}

async function refresh(): Promise<void> {
  try {
    show(await request<Preview[]>('/api/desktop/files'));
  } catch (e) {
    fail(messageOf(e));
  }
}

/** Adds previews to the dialog, keeping what was set for those in it. */
function show(previews: Preview[]): void {
  if (!previews.length || opening) return;
  const known = new Map(chosen.map(c => [c.preview.id, c]));
  const before = chosen.length;
  chosen = previews.map(preview => known.get(preview.id) ?? { preview, settings: { ...preview.settings }, loading: false, turn: 0 });
  if (chosen.length > before) current = before;
  current = Math.min(current, chosen.length - 1);
  if (!dialog) {
    dialog = h('dialog', { class: 'import', 'aria-labelledby': 'import-title' });
    dialog.addEventListener('cancel', e => {
      e.preventDefault();
      close();
    });
    document.body.append(dialog);
    dialog.showModal();
  }
  render();
  dialog.querySelector<HTMLElement>('[name=table]')?.focus();
}

function close(): void {
  if (opening) return;
  dialog?.remove();
  dialog = null;
  chosen = [];
  current = 0;
  void post('dismiss').catch(() => {});
}

function fail(text: string): void {
  if (!dialog) {
    dialog = h('dialog', { class: 'import small', 'aria-labelledby': 'import-title' });
    dialog.addEventListener('cancel', e => {
      e.preventDefault();
      close();
    });
    document.body.append(dialog);
    dialog.showModal();
    dialog.replaceChildren(h('h2', { id: 'import-title' }, 'Could not open the files'), h('p', { class: 'err', role: 'alert' }, text),
      h('footer', {}, h('button', { type: 'button', class: 'btn', onclick: close }, 'Close')));
    return;
  }
  const alert = dialog.querySelector('.ifail');
  if (alert) alert.textContent = text;
}

function render(): void {
  if (!dialog) return;
  const c = chosen[current];
  const files = chosen.length > 1 && h('ul', { class: 'ifiles', 'aria-label': 'Files' }, ...chosen.map((x, i) =>
    h('li', {}, h('button', {
      type: 'button', class: 'ifile' + (i === current ? ' active' : ''), 'aria-current': i === current ? 'true' : undefined, title: x.preview.path,
      onclick: () => {
        current = i;
        render();
      },
    }, h('span', {}, x.preview.name), x.preview.error ? h('span', { class: 'err' }, 'Problem') : h('span', { class: 'dim' }, x.settings.table)))));
  dialog.replaceChildren(
    h('h2', { id: 'import-title' }, chosen.length > 1 ? `Open ${chosen.length} files` : 'Open file'),
    h('div', { class: 'ibody' }, files, h('div', { class: 'idetail' },
      h('p', { class: 'ipath', title: c.preview.path }, h('b', {}, c.preview.name), ` · ${size(c.preview.size)}`), form(c), h('div', { class: 'ipreview', 'aria-live': 'polite' }))),
    h('footer', {},
      h('p', { class: 'ifail err', role: 'alert' }),
      chosen.length > 1 && h('button', { type: 'button', class: 'btn', onclick: remove }, 'Leave out this file'),
      h('button', { type: 'button', class: 'btn', onclick: close }, 'Cancel'),
      h('button', { type: 'button', class: 'btn primary iopen', onclick: () => void open() }, 'Open')));
  renderPreview(c);
}

function remove(): void {
  chosen.splice(current, 1);
  current = Math.min(current, chosen.length - 1);
  render();
}

/** The settings of a file. Each change previews it again. */
function form(c: Chosen): HTMLElement {
  const s = c.settings;
  let timer = 0;
  const changed = (delay: number) => {
    clearTimeout(timer);
    timer = window.setTimeout(() => void update(c), delay);
  };
  type Text = 'table' | 'timestampPath' | 'timestampFormat' | 'timezone' | 'pattern' | 'delimiter' | 'recordsPath';
  const text = (label: string, name: Text, placeholder: string, extra: Record<string, string> = {}) => {
    const input = h('input', { name, placeholder, spellcheck: 'false', autocomplete: 'off', ...extra });
    input.value = s[name];
    input.addEventListener('input', () => {
      s[name] = input.value;
      changed(300);
    });
    return h('label', { class: extra.class }, h('span', {}, label), input);
  };
  const check = (label: string, name: 'skipInvalidTimes' | 'skipInvalidRecords') => {
    const input = h('input', { type: 'checkbox', name });
    input.checked = s[name];
    input.addEventListener('change', () => {
      s[name] = input.checked;
      changed(0);
    });
    return h('label', { class: 'icheck' }, input, h('span', {}, label));
  };
  const format = h('select', { name: 'format' }, ...formats.map(([value, label]) => h('option', { value }, label)));
  if (!formats.some(([value]) => value === s.format)) format.prepend(h('option', { value: s.format }, 'Choose a format'));
  format.value = s.format;
  format.addEventListener('change', () => {
    s.format = format.value;
    render();
    dialog?.querySelector<HTMLElement>('[name=format]')?.focus();
    void update(c);
  });
  const year = h('input', { name: 'timestampYear', inputmode: 'numeric', placeholder: 'If the times lack one' });
  year.value = s.timestampYear ? String(s.timestampYear) : '';
  year.addEventListener('input', () => {
    s.timestampYear = /^\d{1,4}$/.test(year.value.trim()) ? Number(year.value) : 0;
    changed(300);
  });
  return h('form', { class: 'iform', onsubmit: e => {
    e.preventDefault();
    void open();
  } },
  text('Table', 'table', 'Name used in queries'),
  h('label', {}, h('span', {}, 'Format'), format),
  s.format === 'csv' && text('Delimiter', 'delimiter', 'Comma'),
  s.format === 'json' && text('Records path', 'recordsPath', 'If inside an object'),
  text('Time field', 'timestampPath', 'None', { list: 'import-fields' }),
  text('Time format', 'timestampFormat', 'Detected', { title: 'unix, unix_ms, or this moment written the file’s way: 2006-01-02 15:04:05' }),
  text('Time zone', 'timezone', 'UTC, if the times lack one', { title: 'An IANA name, such as Europe/Berlin. Needs a time format.' }),
  h('label', {}, h('span', {}, 'Year of the first record'), year),
  s.format === 'text' && text('Pattern', 'pattern', 'A regular expression whose named groups become columns', { class: 'wide' }),
  h('div', { class: 'wide ichecks' }, check('Leave out records without a readable time', 'skipInvalidTimes'), check('Leave out unreadable records', 'skipInvalidRecords')),
  h('datalist', { id: 'import-fields' }, ...c.preview.fields.map(value => h('option', { value }))),
  // Enter in a field opens the file.
  h('button', { hidden: true }));
}

async function update(c: Chosen): Promise<void> {
  const turn = ++c.turn;
  c.loading = true;
  renderPreview(c);
  try {
    const preview = await post<Preview>('preview', { id: c.preview.id, settings: c.settings });
    if (turn !== c.turn) return;
    c.preview = preview;
    dialog?.querySelector('#import-fields')?.replaceChildren(...(chosen[current] === c ? preview.fields.map(value => h('option', { value })) : []));
  } catch (e) {
    if (turn !== c.turn) return;
    c.preview = { ...c.preview, error: messageOf(e), note: undefined };
  }
  c.loading = false;
  renderPreview(c);
}

function renderPreview(c: Chosen): void {
  const el = dialog?.querySelector('.ipreview');
  if (!el || chosen[current] !== c) return;
  el.classList.toggle('stale', c.loading);
  if (c.loading) return;
  const p = c.preview;
  const timed = p.times.length > 0;
  el.replaceChildren(
    ...[p.error && h('p', { class: 'err' }, p.error), p.timeError && h('p', { class: 'err' }, p.timeError), p.note && h('p', { class: 'dim' }, p.note)].filter(x => !!x),
    p.rows.length ? h('div', { class: 'itable', tabindex: 0, role: 'region', 'aria-label': 'First records' }, h('table', {},
      h('thead', {}, h('tr', {}, timed && h('th', {}, 'TimeGenerated'), ...p.columns.map(name => h('th', {}, name)))),
      h('tbody', {}, ...p.rows.map((row, i) => h('tr', {},
        timed && h('td', { class: p.times[i] ? '' : 'err' }, p.times[i] ? p.times[i].replace('T', ' ').replace(/Z$/, '') : 'Unreadable'),
        ...row.map(value => h('td', { title: value }, value))))))) : '');
}

async function open(): Promise<void> {
  if (opening || !dialog) return;
  opening = true;
  const button = dialog.querySelector<HTMLButtonElement>('.iopen')!;
  const controls = [...dialog.querySelectorAll<HTMLButtonElement | HTMLInputElement | HTMLSelectElement>('button,input,select')];
  controls.forEach(x => (x.disabled = true));
  button.textContent = 'Importing…';
  fail('');
  try {
    await post('open', { files: chosen.map(c => ({ id: c.preview.id, settings: c.settings })) });
    // The workspace starts afresh with the new tables.
    location.reload();
  } catch (e) {
    opening = false;
    controls.forEach(x => (x.disabled = false));
    button.textContent = 'Open';
    button.focus();
    fail(e instanceof APIError ? e.message : messageOf(e));
  }
}

function size(bytes: number): string {
  for (const [unit, n] of [['GB', 1e9], ['MB', 1e6], ['kB', 1e3]] as const) {
    if (bytes >= n) return `${(bytes / n).toFixed(1)} ${unit}`;
  }
  return `${bytes} bytes`;
}
