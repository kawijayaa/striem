// What only the desktop application shows: a first screen, and the dialog
// that opens files. Loaded only there.

import './desktop.css';
import { APIError, request, type TimeRange } from './api';
import { h, store } from './dom';
import { count } from './format';
import { menuButton } from './menu';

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
  open: boolean;
  imported: { rows: number; leftOut: number; problems?: string[] };
  fields: string[];
  columns: string[];
  rows: string[][];
  times: string[];
  timeError?: string;
};

type Recent = { id: string; name: string; opened: string; paths: string[] };

type Progress = { dataset: string; index: number; count: number; importing: boolean; read: number; size: number };

/** Why an import failed: at which file, and what could be left out. */
type Refusal = { error: string; file?: number; skip?: 'records' | 'times' };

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
const removed = new Set<number>();
let dialog: HTMLDialogElement | null = null;
let workspace = { workspace: '', leftOut: 0 };

/** Tells which workspace is open, if any. */
export function opened(w: typeof workspace): void {
  workspace = w;
}

/** What saved queries and the editor's text are kept under. */
export const scope = () => `files.${workspace.workspace}`;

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
  const recent = h('div', { class: 'recent' });
  root.replaceChildren(h('div', { class: 'screen' },
    h('h1', {}, 'Drop a log file'),
    h('p', {}, 'Drop one or more files on this window to query them with KQL. JSON, CSV, EVTX, Zeek, W3C and plain text logs work, gzipped or not. The files are only read.'),
    button, recent));
  button.focus();
  void listRecent(recent);
}

async function listRecent(el: HTMLElement): Promise<void> {
  const list = await request<Recent[]>('/api/desktop/recent').catch(() => []);
  if (!list.length) return el.replaceChildren();
  el.replaceChildren(h('h2', {}, 'Recent'), h('ul', {}, ...list.map(w => h('li', {},
    h('button', { type: 'button', class: 'ropen', title: w.paths.join('\n'), onclick: () => void restore(w) },
      h('span', {}, w.name), h('span', { class: 'dim' }, new Date(w.opened).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' }))),
    h('button', { type: 'button', class: 'rforget', title: 'Forget these files and their saved queries. The files stay.', 'aria-label': `Forget ${w.name}`, onclick: () => void forget(w, el) }, '✕')))));
}

/** Opens a recent workspace as it was. The dialog stays if that fails. */
async function restore(w: Recent): Promise<void> {
  try {
    show(await post<Preview[]>('restore', { id: w.id }));
  } catch (e) {
    return fail(messageOf(e));
  }
  await open();
}

async function forget(w: Recent, el: HTMLElement): Promise<void> {
  try {
    await post('forget', { id: w.id });
    store.drop(`files.${w.id}.`);
  } catch (e) {
    return fail(messageOf(e));
  }
  await listRecent(el);
  (el.querySelector<HTMLElement>('.ropen') ?? el.parentElement?.querySelector<HTMLElement>('.btn'))?.focus();
}

/** The button that shows the open files, and whether records are missing. */
export function filesButton(): HTMLElement {
  return h('button', { type: 'button', class: 'btn', title: 'Add, change or remove files', onclick: () => void manage() },
    'Files', workspace.leftOut > 0 && h('span', { class: 'warn' }, `${count(workspace.leftOut)} left out`));
}

/** The result on screen: its query, and when and over what range it ran. */
export type Shown = { query: string; timeRange: TimeRange | null; at: string };

/** A button that saves the whole result on screen, not only the rows shown.
 * While that runs, it stops it. */
export function exportButton(shown: () => Shown | null, tell: (m: Node | string) => void): HTMLElement {
  let running = false;
  const save = async (format: string) => {
    const result = shown();
    if (!result) return tell('Run a query first, then export its result.');
    running = true;
    menu.hidden = true;
    stop.hidden = false;
    tell('Exporting…');
    try {
      const done = await post<{ name: string; rows: number } | null>('export', { ...result, format });
      tell(done ? `Exported ${count(done.rows)} ${done.rows === 1 ? 'row' : 'rows'} to ${done.name}` : 'Nothing was exported.');
    } catch (e) {
      tell(h('span', { class: 'err' }, messageOf(e)));
    } finally {
      running = false;
      menu.hidden = false;
      stop.hidden = true;
    }
  };
  const menu = menuButton('Export', { class: 'btn', title: 'Save every row of the result on screen to a file' }, () => [
    { label: 'CSV…', run: () => void save('csv') },
    { label: 'JSON…', run: () => void save('json') },
  ]);
  const stop = h('button', { type: 'button', class: 'btn', hidden: true, onclick: () => running && void post('export/cancel').catch(() => {}) }, 'Stop export');
  return h('span', {}, menu, stop);
}

/** Asks for files, then shows how they would be imported. */
export async function pick(): Promise<void> {
  try {
    show(await post<Preview[]>('pick'));
  } catch (e) {
    fail(messageOf(e));
  }
}

/** Shows the open files. */
export async function manage(): Promise<void> {
  try {
    show(await request<Preview[]>('/api/desktop/files'), true);
  } catch (e) {
    fail(messageOf(e));
  }
}

/** Closes the open files and returns to the first screen. */
export async function shut(): Promise<void> {
  try {
    await post('close');
    location.reload();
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

/** Adds previews to the dialog, keeping what was set for those in it.
 * Unless always is set it opens only for files that are not open yet. */
function show(previews: Preview[], always = false): void {
  if (opening || !previews.length || !(always || previews.some(p => !p.open))) return;
  const known = new Map(chosen.map(c => [c.preview.id, c]));
  // Those taken off the list in this dialog stay off it.
  const listed = previews.filter(p => !removed.has(p.id));
  if (!listed.length) return;
  chosen = listed.map(preview => known.get(preview.id) ?? { preview, settings: { ...preview.settings }, loading: false, turn: 0 });
  const added = chosen.findIndex(c => !c.preview.open && !known.has(c.preview.id));
  if (added >= 0) current = added;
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
  removed.clear();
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
  dialog.querySelector('.ifail')?.replaceChildren(text);
}

function render(): void {
  if (!dialog) return;
  const c = chosen[current];
  const isOpen = !!workspace.workspace;
  const files = chosen.length > 1 && h('ul', { class: 'ifiles', 'aria-label': 'Files' }, ...chosen.map((x, i) =>
    h('li', {}, h('button', {
      type: 'button', class: 'ifile' + (i === current ? ' active' : ''), 'aria-current': i === current ? 'true' : undefined, title: x.preview.path,
      onclick: () => {
        current = i;
        render();
      },
    }, h('span', {}, x.preview.name), x.preview.error ? h('span', { class: 'err' }, 'Problem') : h('span', { class: 'dim' }, x.settings.table
      + (isOpen && !x.preview.open ? ' · new' : x.preview.open && x.preview.imported.leftOut ? ` · ${count(x.preview.imported.leftOut)} left out` : ''))))));
  dialog.replaceChildren(
    h('h2', { id: 'import-title' }, isOpen ? 'Files' : chosen.length > 1 ? `Open ${chosen.length} files` : 'Open file'),
    h('div', { class: 'ibody' }, files, h('div', { class: 'idetail' },
      h('p', { class: 'ipath', title: c.preview.path }, h('b', {}, c.preview.name), ` · ${size(c.preview.size)}`), form(c), leftOut(c), h('div', { class: 'ipreview', 'aria-live': 'polite' }))),
    h('footer', {},
      isOpen && h('button', { type: 'button', class: 'btn', title: 'Close every file and return to the first screen', onclick: () => void shut() }, 'Close files'),
      h('div', { class: 'ifail err', role: 'alert' }),
      chosen.length > 1 && h('button', { type: 'button', class: 'btn', onclick: remove }, 'Remove file'),
      h('button', { type: 'button', class: 'btn', onclick: () => void pick() }, 'Add files…'),
      h('button', { type: 'button', class: 'btn', onclick: close }, 'Cancel'),
      h('button', { type: 'button', class: 'btn primary iopen', onclick: () => void open() }, isOpen ? 'Apply' : 'Open')));
  renderPreview(c);
}

/** What was left out of a file that is open. */
function leftOut(c: Chosen): HTMLElement | false {
  const { rows, leftOut: n, problems = [] } = c.preview.imported;
  if (!c.preview.open || !n) return false;
  return h('details', { class: 'ileft' },
    h('summary', {}, `${count(rows)} ${rows === 1 ? 'record' : 'records'} imported, ${count(n)} left out`),
    h('ul', {}, ...problems.map(text => h('li', {}, text)), problems.length < n && problems.length >= 100 && h('li', { class: 'dim' }, 'Only the first are listed.')));
}

function remove(): void {
  for (const c of chosen.splice(current, 1)) removed.add(c.preview.id);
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

/** Imports the files, showing how far it is, and starts the workspace. */
async function open(): Promise<void> {
  if (opening || !dialog) return;
  opening = true;
  const footer = dialog.querySelector('footer')!;
  const buttons = [...footer.childNodes];
  const controls = [...dialog.querySelectorAll<HTMLButtonElement | HTMLInputElement | HTMLSelectElement>('.ibody :is(button,input,select)')];
  controls.forEach(x => (x.disabled = true));
  const bar = h('progress', { max: 1, 'aria-label': 'Import progress' });
  const text = h('span', { class: 'istate' }, 'Starting…');
  const cancel = h('button', { type: 'button', class: 'btn', onclick: () => {
    cancel.disabled = true;
    void post('cancel').catch(() => {});
  } }, 'Cancel import');
  footer.replaceChildren(bar, text, cancel);
  cancel.focus();
  const timer = setInterval(() => void request<Progress>('/api/desktop/progress').then(p => {
    if (!p.count) return;
    const which = p.count > 1 ? ` (${p.index + 1} of ${p.count})` : '';
    const done = p.size ? Math.min(p.read / p.size, 1) : 0;
    // The rest of the work on a file has no measure.
    if (done < 1) bar.value = done;
    else bar.removeAttribute('value');
    text.textContent = `${p.importing ? 'Importing' : 'Checking'} ${p.dataset}${which}${done < 1 ? ` · ${Math.floor(done * 100)}%` : ''}`;
  }, () => {}), 200);
  try {
    await post('open', { files: chosen.map(c => ({ id: c.preview.id, settings: c.settings })) });
    // The workspace starts afresh with the new tables.
    location.reload();
  } catch (e) {
    opening = false;
    controls.forEach(x => (x.disabled = false));
    footer.replaceChildren(...buttons);
    refused((e instanceof APIError && (e.body as Refusal | undefined)) || { error: messageOf(e) });
  } finally {
    clearInterval(timer);
  }
}

/** Shows why the import failed at the file it failed at, and offers to
 * leave out the records in its way. */
function refused(r: Refusal): void {
  const at = chosen.findIndex(c => c.preview.id === r.file);
  if (at >= 0 && at !== current) {
    current = at;
    render();
  }
  fail(r.error);
  const c = chosen[current];
  if (!r.skip || at < 0) {
    dialog?.querySelector<HTMLElement>('.iopen')?.focus();
    return;
  }
  const name = r.skip === 'times' ? 'skipInvalidTimes' : 'skipInvalidRecords';
  const button = h('button', { type: 'button', class: 'btn', onclick: () => {
    c.settings[name] = true;
    render();
    void open();
  } }, r.skip === 'times' ? 'Leave out records without a time' : 'Leave out unreadable records');
  dialog?.querySelector('.ifail')?.append(button);
  button.focus();
}

function size(bytes: number): string {
  for (const [unit, n] of [['GB', 1e9], ['MB', 1e6], ['kB', 1e3]] as const) {
    if (bytes >= n) return `${(bytes / n).toFixed(1)} ${unit}`;
  }
  return `${bytes} bytes`;
}
