// What only the desktop application shows: its workspaces, and the dialog
// that opens files. Loaded only there.

import './desktop.css';
import { APIError, request, type TimeRange } from './api';
import { h, store } from './dom';
import { count } from './format';
import { menuButton, type MenuItem } from './menu';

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
  /** It belongs to the workspace, idle if it is not imported. */
  saved: boolean;
  idle: boolean;
  /** It waits for the user to open it. */
  fresh: boolean;
  /** The space its imported copy takes. */
  stored: number;
  imported: { rows: number; leftOut: number; problems?: string[] };
  fields: string[];
  columns: string[];
  rows: string[][];
  times: string[];
  timeError?: string;
};

type Workspace = { id: string; name: string; opened: string; paths: string[]; stored: number };

type Workspaces = { workspaces: Workspace[]; stored: number };

type Progress = { dataset: string; index: number; count: number; importing: boolean; read: number; size: number };

/** Why an import failed: at which file, and what could be left out. */
type Refusal = { error: string; file?: number; skip?: 'records' | 'times' };

type Chosen = { preview: Preview; settings: Settings; idle: boolean; loading: boolean; turn: number };

const formats: [string, string][] = [
  ['json', 'JSON'], ['csv', 'CSV'], ['tsv', 'TSV'], ['evtx', 'Windows event log (EVTX)'],
  ['text', 'Text lines'], ['zeek', 'Zeek'], ['w3c', 'W3C (IIS, CloudFront)'],
];

const post = <T>(path: string, body: unknown = {}) =>
  request<T>(`/api/desktop/${path}`, { method: 'POST', body: JSON.stringify(body) });

/** An error as a sentence. One that starts with a file's name stays as it is. */
const messageOf = (e: unknown) => {
  const text = e instanceof Error ? e.message : 'Something went wrong.';
  return /^[a-z]+[ ,;]/.test(text) ? text[0].toUpperCase() + text.slice(1) : text;
};

let chosen: Chosen[] = [];
let current = 0;
let opening = false;
const removed = new Set<number>();
let dialog: HTMLDialogElement | null = null;
let workspace = { workspace: '', name: '', files: 0, leftOut: 0 };
let others: Workspace[] = [];
let newName = '';
// The page still shows a workspace that has been closed.
let left = false;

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
  void workspaces().then(w => (others = w.workspaces), () => {});
  await refresh();
  // The runtime passes dropped files on. It exists only in the window.
  const runtime = '/wails/runtime.js';
  await import(/* @vite-ignore */ runtime);
}

const workspaces = () => request<Workspaces>('/api/desktop/workspaces');

const logo = () => h('img', { src: '/icon.svg', alt: '', width: '36', height: '36' });

/** The screen without open files: the workspaces, or an empty one. */
export function welcome(root: HTMLElement): void {
  if (workspace.workspace) return emptyWorkspace(root);
  const list = h('div', { class: 'spaces' });
  const button = h('button', { type: 'button', class: 'btn primary', onclick: () => void pick() }, 'Open files…');
  root.replaceChildren(h('div', { class: 'screen home' },
    h('header', {}, logo(), h('div', {}, h('div', { class: 'brand' }, 'Striem'), h('p', {}, 'Query log files with KQL')),
      h('button', { type: 'button', class: 'btn', onclick: create }, 'New workspace…')),
    dropArea(h('h1', {}, 'Drop a log file'), 'The files are only read, and stay on this computer.', button),
    list));
  button.focus();
  void listWorkspaces(list);
}

/** Where files can be dropped, though the whole window takes them. */
function dropArea(title: HTMLElement, text: string, ...buttons: (HTMLElement | false)[]): HTMLElement {
  return h('section', { class: 'drop' }, title, h('p', {}, text),
    h('div', { class: 'actions' }, ...buttons),
    h('p', { class: 'formats' }, 'JSON, CSV, EVTX, Zeek, W3C or plain text, gzipped or not'));
}

function emptyWorkspace(root: HTMLElement): void {
  const n = workspace.files;
  const button = h('button', { type: 'button', class: 'btn primary', onclick: () => void (n ? manage(true) : pick()) }, n ? 'Open its files…' : 'Add files…');
  root.replaceChildren(h('div', { class: 'screen home' },
    h('header', {}, logo(), h('div', {}, h('h1', { class: 'brand', title: workspace.name }, workspace.name),
      h('p', {}, n ? `${count(n)} ${n === 1 ? 'file' : 'files'}, not open` : 'No files yet')),
    h('button', { type: 'button', class: 'btn', onclick: rename }, 'Rename…'),
    h('button', { type: 'button', class: 'btn', onclick: () => void shut() }, 'All workspaces')),
    dropArea(h('h2', {}, n ? 'Open its files, or drop more' : 'Drop log files to add them'),
      n ? 'Any without an imported copy will be imported again.' : 'The files are only read, and stay on this computer.',
      button, n > 0 && h('button', { type: 'button', class: 'btn', onclick: () => void pick() }, 'Add files…'))));
  button.focus();
}

const fileName = (path: string) => path.split(/[\\/]/).pop()!;

/** The time for today, and the day before that. */
function when(iso: string): string {
  const d = new Date(iso);
  return d.toDateString() === new Date().toDateString()
    ? `Today, ${d.toLocaleTimeString([], { timeStyle: 'short' })}`
    : d.toLocaleDateString([], { dateStyle: 'medium' });
}

async function listWorkspaces(el: HTMLElement, note = ''): Promise<void> {
  const all = await workspaces().catch((): Workspaces => ({ workspaces: [], stored: 0 }));
  if (!all.workspaces.length) return el.remove();
  el.replaceChildren(
    h('h2', {}, 'Workspaces'),
    h('div', { class: 'shead', 'aria-hidden': 'true' }, ...['Name', 'Files', 'Imported', 'Last opened'].map(t => h('span', {}, t))),
    h('ul', {}, ...all.workspaces.map(w => h('li', {},
      h('button', { type: 'button', class: 'sopen', title: w.paths.join('\n') || 'No files', onclick: () => void enter(w.id) },
        h('span', { class: 'sname' }, w.name),
        h('span', { class: 'sfiles' }, w.paths.length ? w.paths.map(fileName).join(', ') : 'No files'),
        h('span', { class: 'ssize' }, w.stored ? size(w.stored) : w.paths.length ? 'Not imported' : '–'),
        h('span', { title: new Date(w.opened).toLocaleString() }, when(w.opened))),
      menuButton(null, { class: 'smore', title: `Actions for ${w.name}`, 'aria-label': `Actions for ${w.name}` }, () => [
        { label: 'Rename…', run: () => ask(`Rename ${w.name}`, '', 'Rename', w.name, async name => {
          await post('workspaces/rename', { id: w.id, name });
          await listWorkspaces(el);
        }) },
        ...(w.stored ? [{ label: 'Free up space', detail: size(w.stored), run: () => void free(w, el) }] : []),
        'separator',
        { label: 'Delete…', run: () => ask(`Delete ${w.name}?`, 'This deletes the workspace, its saved hunts and its imported copies. The log files stay where they are.', 'Delete', null, async () => {
          await post('workspaces/delete', { id: w.id });
          store.drop(`files.${w.id}.`);
          await listWorkspaces(el);
        }) },
      ])))),
    h('p', { class: 'dim', role: 'status' }, note || (all.stored ? `Imported copies take ${size(all.stored)}.` : 'Nothing is imported, so no space is used.')));
}

/** Deletes the imported copies of a workspace. */
async function free(w: Workspace, el: HTMLElement): Promise<void> {
  try {
    const { freed } = await post<{ freed: number }>('workspaces/free', { id: w.id });
    const rest = w.stored - freed;
    await listWorkspaces(el, `${freed ? `Freed ${size(freed)}.` : 'Nothing was freed yet.'}${rest > 0 ? ` ${freed ? size(rest) : 'The copy'} stays while another workspace uses it.` : ''} ${w.name} keeps its files and hunts, and can import them again.`);
  } catch (e) {
    fail(messageOf(e));
  }
}

/** Goes to another workspace and opens its files as they were. */
async function enter(id: string): Promise<void> {
  try {
    const files = await post<Preview[]>('workspaces/enter', { id });
    left = true;
    workspace = { ...workspace, workspace: id };
    if (!files.some(f => !f.idle)) return location.reload();
    show(files, true);
  } catch (e) {
    return fail(messageOf(e));
  }
  await open();
}

export function create(): void {
  ask('New workspace', 'It has its own files and saved hunts.', 'Create', '', async name => {
    await post('workspaces/create', { name });
    location.reload();
  });
}

export function rename(): void {
  ask(`Rename ${workspace.name}`, '', 'Rename', workspace.name, async name => {
    await post('workspaces/rename', { id: workspace.workspace, name });
    location.reload();
  });
}

/** The workspace's name, as a menu that leads to the others. */
export function title(): HTMLElement {
  return menuButton(workspace.name, { class: 'name', title: 'Switch or rename the workspace' }, (): MenuItem[] => [
    { label: workspace.name, checked: true, run: () => {} },
    ...others.filter(w => w.id !== workspace.workspace).slice(0, 9).map(w => ({ label: w.name, checked: false, run: () => void enter(w.id) })),
    'separator',
    { label: 'New workspace…', run: create },
    { label: 'Rename…', run: rename },
    { label: 'All workspaces', detail: 'Delete, free up space', run: () => void shut() },
  ]);
}

/** Asks for a name, or only to go ahead if value is null. The dialog stays
 * open with the reason if act fails. */
function ask(heading: string, text: string, action: string, value: string | null, act: (value: string) => Promise<void>): void {
  const input = h('input', { name: 'name', maxlength: 80, 'aria-label': 'Workspace name', placeholder: 'Workspace name', autocomplete: 'off', spellcheck: 'false' });
  input.value = value ?? '';
  const error = h('p', { class: 'err', role: 'alert' });
  const go = h('button', { class: 'btn primary' }, action);
  const cancel = h('button', { type: 'button', class: 'btn', onclick: () => box.remove() }, 'Cancel');
  const box = h('dialog', { class: 'import small', 'aria-labelledby': 'ask-title' }, h('form', { onsubmit: async e => {
    e.preventDefault();
    go.disabled = true;
    try {
      await act(input.value);
      box.remove();
    } catch (e) {
      error.textContent = messageOf(e);
      go.disabled = false;
      if (value !== null) input.focus();
    }
  } } as Record<string, EventListener>, h('h2', { id: 'ask-title' }, heading), text && h('p', {}, text),
  value !== null && h('div', { class: 'iname' }, input), error, h('footer', {}, cancel, go)));
  box.addEventListener('cancel', () => box.remove());
  document.body.append(box);
  box.showModal();
  if (value === null) cancel.focus();
  else input.select();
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

/** Shows the workspace's files, set to be imported again if wake is set. */
export async function manage(wake = false): Promise<void> {
  try {
    show(await request<Preview[]>('/api/desktop/files'), true);
    if (!wake) return;
    chosen.forEach(c => (c.idle = false));
    render();
    dialog?.querySelector<HTMLElement>('[name=table]')?.focus();
  } catch (e) {
    fail(messageOf(e));
  }
}

/** Closes the workspace and returns to the first screen. */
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
 * Unless always is set it opens only for files that wait for the user. */
function show(previews: Preview[], always = false): void {
  if (opening || !previews.length || !(always || previews.some(p => p.fresh))) return;
  const known = new Map(chosen.map(c => [c.preview.id, c]));
  // Those taken off the list in this dialog stay off it.
  const listed = previews.filter(p => !removed.has(p.id));
  if (!listed.length) return;
  chosen = listed.map(preview => known.get(preview.id) ?? { preview, settings: { ...preview.settings }, idle: preview.idle, loading: false, turn: 0 });
  const added = chosen.findIndex(c => c.preview.fresh && !known.has(c.preview.id));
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
  newName = '';
  void post('dismiss').catch(() => {}).then(() => left && location.reload());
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
  const name = h('input', { name: 'workspace', maxlength: 80, placeholder: chosen[0].preview.name, autocomplete: 'off', spellcheck: 'false' });
  name.value = newName;
  name.addEventListener('input', () => (newName = name.value));
  const files = chosen.length > 1 && h('ul', { class: 'ifiles', 'aria-label': 'Files' }, ...chosen.map((x, i) =>
    h('li', {}, h('button', {
      type: 'button', class: 'ifile' + (i === current ? ' active' : ''), 'aria-current': i === current ? 'true' : undefined, title: x.preview.path,
      onclick: () => {
        current = i;
        render();
      },
    }, h('span', {}, x.preview.name), fileState(x)))));
  dialog.replaceChildren(
    h('h2', { id: 'import-title' }, isOpen ? 'Files' : chosen.length > 1 ? `Open ${chosen.length} files` : 'Open file'),
    isOpen ? '' : h('label', { class: 'iname' }, h('span', {}, 'Workspace name'), name),
    h('div', { class: 'ibody' }, files, h('div', { class: 'idetail' },
      h('p', { class: 'ipath', title: c.preview.path }, h('b', {}, c.preview.name), [c.preview.size ? ` · ${size(c.preview.size)}` : '', c.preview.stored ? ` · imported copy ${size(c.preview.stored)}` : ''].join('')),
      ...(c.idle ? [h('p', {}, c.preview.idle ? 'This file is not imported, so it takes no space and cannot be queried.' : 'Its imported copy will be deleted, and its table with it. The log file, and these settings, stay.')]
        : [form(c), leftOut(c), h('div', { class: 'ipreview', 'aria-live': 'polite' })]))),
    h('footer', {},
      isOpen && h('button', { type: 'button', class: 'btn', title: 'Return to all workspaces', onclick: () => void shut() }, 'Close workspace'),
      h('div', { class: 'ifail err', role: 'alert' }),
      c.preview.saved && h('button', { type: 'button', class: 'btn ifree', title: c.idle ? 'Import the file so that it can be queried' : 'Delete the imported copy but keep the file in the workspace', onclick: () => {
        c.idle = !c.idle;
        render();
        dialog?.querySelector<HTMLElement>('.ifree')?.focus();
      } }, c.idle ? 'Import again' : 'Free up space'),
      chosen.length > 1 && h('button', { type: 'button', class: 'btn', title: 'Take the file out of the workspace. The log file stays.', onclick: remove }, 'Remove file'),
      h('button', { type: 'button', class: 'btn', onclick: () => void pick() }, 'Add files…'),
      h('button', { type: 'button', class: 'btn', onclick: close }, 'Cancel'),
      h('button', { type: 'button', class: 'btn primary iopen', onclick: () => void open() }, isOpen ? 'Apply' : 'Open')));
  renderPreview(c);
}

/** What the list says about a file. */
function fileState(c: Chosen): HTMLElement {
  const p = c.preview;
  if (c.idle) return h('span', { class: 'dim' }, p.idle ? 'Not imported' : `Frees ${size(p.stored)}`);
  if (p.error) return h('span', { class: 'err' }, 'Problem');
  const more = p.open ? p.imported.leftOut && ` · ${count(p.imported.leftOut)} left out` : p.idle ? ' · to import' : !p.saved && workspace.workspace && ' · new';
  return h('span', { class: 'dim' }, c.settings.table + (more || ''));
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
  const controls = [...dialog.querySelectorAll<HTMLButtonElement | HTMLInputElement | HTMLSelectElement>(':is(.ibody,.iname) :is(button,input,select)')];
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
    await post('open', { name: newName, files: chosen.map(c => ({ id: c.preview.id, settings: c.settings, idle: c.idle })) });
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
