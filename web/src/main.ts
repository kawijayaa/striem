import { isolateHistory } from '@codemirror/commands';
import './style.css';
import { accessRequired, api, APIError, readiness, type ChallengeState, type QueryResult, type Schema, type TimeRange } from './api';
import { copyText, h, icon, store, typing } from './dom';
import { Editor, hasCode, type Diagnostic, type Tracked } from './editor';
import { count, kqlName } from './format';
import { binTimes, Histogram, stepFor, stepLiteral } from './histogram';
import { Inspector } from './inspector';
import { menuButton, type MenuItem } from './menu';
import { blockAt, blocks, type Block } from './kql';
import { ask, InUse } from './ask';
import { Palette, type Command } from './palette';
import { Rail, type NestedKey, type SavedQuery } from './rail';
import { Results, headHeight, rowHeight } from './results';
import { shareLink, takeShared, type Shared } from './share';
import { Tasks } from './tasks';

/** The desktop application's own interface, when running in its window. */
type Desktop = typeof import('./desktop');

const oneLine = (q: string) => q.replace(/\s*\n\s*/g, ' ');

function queryName(text: string): string {
  const name = text.trim();
  if (!name) throw new Error('Give the query a name.');
  return name;
}

/** An editor line, and the histogram with its margins, as in style.css. */
const lineHeight = 26;
const histogramSpace = 68;

const root = document.getElementById('app')!;
// Read before anything else, so an access key leaves the address bar at once.
let shared = takeShared();
let accessDenied = false;

window.addEventListener(accessRequired, () => {
  if (accessDenied) return;
  accessDenied = true;
  screen('Access key required', 'Your session has ended.');
  // Without a session the server answers a reload with its sign-in page.
  const button = h('button', { type: 'button', class: 'btn', onclick: () => location.reload() }, 'Sign in');
  root.firstElementChild!.append(button);
  button.focus();
});

const systemDark = matchMedia('(prefers-color-scheme: dark)');
applyTheme(store.get<string>('theme', 'auto'));
systemDark.addEventListener('change', () => applyTheme(store.get<string>('theme', 'auto')));

/** Sets data-theme to dark or light; "auto" follows the system. */
function applyTheme(theme: string): void {
  const dark = theme === 'dark' || (theme !== 'light' && systemDark.matches);
  document.documentElement.dataset.theme = dark ? 'dark' : 'light';
}

function screen(title: string, text: string, error = false): void {
  root.replaceChildren(h('div', { class: 'screen' + (error ? ' err' : ''), role: error ? 'alert' : 'status' },
    h('img', { src: '/icon.svg', alt: '', width: '44', height: '44' }), h('h1', {}, title), h('p', {}, text)));
}

async function boot(): Promise<void> {
  screen('Striem', 'Loading…');
  let desktop: Desktop | null = null;
  for (let delay = 400; ; delay = Math.min(delay * 1.5, 3000)) {
    let ready: Awaited<ReturnType<typeof readiness>>;
    try {
      ready = await readiness();
    } catch {
      ready = { status: 'loading' };
    }
    if (accessDenied) return;
    if (ready.challengeName) document.title = `${ready.challengeName} · Striem`;
    if (ready.desktop) {
      desktop ??= await import('./desktop');
      desktop.opened(ready.desktop);
    }
    if (ready.status === 'ok') break;
    if (desktop && ready.status === 'empty') {
      await desktop.droppable;
      desktop.welcome(root);
      return void desktop.connect();
    }
    if (ready.status === 'error') {
      screen(ready.challengeName || 'Striem', `The deployment could not load: ${ready.error ?? 'unknown error'}`, true);
      return;
    }
    screen(ready.challengeName || 'Striem', 'Loading the datasets…');
    await new Promise(r => setTimeout(r, delay));
  }
  try {
    const [schema, state] = await Promise.all([api.schema(), api.questions()]);
    start(schema, state, desktop);
    void desktop?.connect();
  } catch (e) {
    if (!accessDenied) screen('Striem', e instanceof Error ? e.message : 'Could not load.', true);
  }
}

function start(schema: Schema, initial: ChallengeState, desktop: Desktop | null): void {
  // A desktop workspace can be renamed.
  const key = (k: string) => `${desktop?.scope() ?? schema.challengeName}.${k}`;
  let timeRange: TimeRange | null = store.get<TimeRange | null>(key('range'), null);
  let running: AbortController | null = null;
  // The query whose results are on screen, and the one now running.
  let shown: Tracked | null = null;
  let pending: Tracked | null = null;
  // What the desktop application would export.
  let exportable: import('./desktop').Shown | null = null;
  let generation = 0;
  let cursor = '';
  let message: Node | string = '';
  let flash = 0;

  // Top line.
  const taskButton = h('button', { type: 'button', class: 'btn task', 'aria-haspopup': 'true' });
  const flagButton = h('button', { type: 'button', class: 'flagpill', title: 'Show the flag', onclick: () => tasks.showFlag() }, icon('flag'), 'Flag');
  const rangeButton = menuButton('', { class: 'btn range', title: 'Time range (or drag across the histogram)' }, () => rangeItems());
  const top = h('header', { class: 'top' },
    h('div', { class: 'title' }, h('img', { src: '/icon.svg', alt: '', width: '24', height: '24' }),
      desktop ? desktop.title() : h('span', { class: 'name', title: schema.challengeName }, schema.challengeName)),
    h('button', { type: 'button', class: 'search', title: 'Search tables, fields, queries and actions (Ctrl+K)', onclick: () => palette.open() },
      h('span', {}, 'Search tables, fields and actions'), h('kbd', {}, 'Ctrl K')),
    h('div', { class: 'tools' }, flagButton,
      // The desktop application has files where a deployment has tasks.
      desktop ? desktop.filesButton() : taskButton,
      menuButton('Settings', { class: 'btn', title: 'Settings' }, () => settingsItems())));
  // While a query runs, the Run button stops it.
  const runButton = h('button', { type: 'button', class: 'btn primary run', title: 'Run the query under the cursor (Ctrl+Enter)', onclick: () => (busy ? cancel() : ed.runCurrent()) }, icon('play'), 'Run');
  let busy = false;
  const setBusy = (on: boolean) => {
    busy = on;
    main.classList.toggle('busy', on);
    runButton.replaceChildren(icon(on ? 'stop' : 'play'), on ? 'Stop' : 'Run');
    runButton.title = on ? 'Stop the running query (Esc)' : 'Run the query under the cursor (Ctrl+Enter)';
  };
  const toolbar = h('div', { class: 'toolbar', role: 'toolbar', 'aria-label': 'Query' },
    runButton,
    rangeButton, h('span', { class: 'fill' }),
    h('button', { type: 'button', class: 'btn', title: 'Save the query under the cursor under a name', onclick: () => saveQuery() }, 'Save'),
    desktop?.exportButton(() => exportable, m => {
      clearTimeout(flash);
      setMessage(m);
    }),
    !desktop && h('button', { type: 'button', class: 'btn', title: 'Copy a link to the query under the cursor and its time range', onclick: () => share() }, 'Copy link'));

  // Status line.
  const statusLeft = h('span', { class: 'smsg', role: 'status', 'aria-live': 'polite' });
  const statusDiag = h('span', { class: 'sdiag' });
  const statusPos = h('span', { class: 'spos' });
  const status = h('footer', { class: 'status' }, statusLeft, statusDiag, statusPos);
  const setMessage = (m: Node | string) => {
    message = m;
    statusLeft.replaceChildren(m);
  };
  const say = (text: string) => {
    clearTimeout(flash);
    statusLeft.replaceChildren(text);
    flash = window.setTimeout(() => statusLeft.replaceChildren(message), 1600);
  };
  const copy = async (text: string) => say((await copyText(text)) ? 'Copied.' : 'Could not copy.');

  let editor: Editor | undefined;
  const updateDiag = () => {
    if (!editor) return;
    const d = editor.diagnostic();
    statusDiag.textContent = d ? d.message : '';
    statusDiag.title = d ? d.message : '';
    statusPos.textContent = cursor;
  };

  // Main column.
  const editorWrap = h('div', { class: 'editor' });
  const split = h('div', { class: 'split', role: 'separator', 'aria-orientation': 'horizontal', 'aria-label': 'Resize editor', tabindex: 0 });
  const histogram = new Histogram((s, e) => setRange({ start: new Date(s).toISOString(), end: new Date(e).toISOString() }, true));
  const inspector = new Inspector({
    filter: clause => refine(clause),
    addColumn: clause => refine(clause),
    copy: text => void copy(text),
    topValues: by => topValues((shown?.block ?? ed.current()).text, by),
    close: () => results.deselect(),
  });
  const results = new Results((row, columns) => {
    // Hiding the pane would drop the focus, and the keys with it.
    if (!row && inspector.el.contains(document.activeElement)) results.focus();
    inspector.show(row, columns);
    main.classList.toggle('inspecting', !!row);
  }, text => void copy(text));
  const main = h('main', { class: 'main' }, toolbar, editorWrap, split, histogram.el, results.el);

  const keyCache = new Map<string, Promise<NestedKey[]>>();
  const tasks = new Tasks(state => renderTask(state), text => void copy(text));
  const rail = new Rail(schema, {
    openTable: name => openQuery(`${kqlName(name)}\n| take 100`, false),
    insert: text => editor?.insert(text),
    queries: () => ({ saved: saved(), recent: store.get<string[]>(key('history'), []) }),
    openQuery: q => openQuery(q),
    savedMenu: q => [{ label: 'Rename…', run: () => renameSaved(q) }, { label: 'Delete', run: () => deleteSaved(q) }],
    topValues: (table, by) => topValues(kqlName(table.name), by),
    keys: nestedKeys,
  });
  const body = h('div', { class: 'body' }, rail.el, main, inspector.el);
  const palette = new Palette(commands, desktop ? 'Tables, fields, queries, actions…' : 'Tables, fields, queries, tasks, actions…');
  root.replaceChildren(h('div', { class: 'app' }, top, tasks.el, body, status, palette.el));

  const railOpen = store.get('rail', true);
  body.classList.toggle('norail', !railOpen);

  let saveTimer = 0;
  // Edits not yet saved are written when the page goes away.
  let pendingDoc: string | null = null;
  window.addEventListener('pagehide', () => {
    if (pendingDoc !== null) store.set(key('doc'), pendingDoc);
  });
  const firstTable = schema.tables[0]?.name;
  const firstQuery = firstTable ? `${kqlName(firstTable)}\n| take 100` : 'print "hello"';
  const ed = new Editor(editorWrap, {
    doc: store.get(key('doc'), firstQuery),
    schema: () => schema,
    onRun: block => void run(block),
    onChange: doc => {
      clearTimeout(saveTimer);
      saveTimer = window.setTimeout(() => store.set(key('doc'), doc), 300);
      pendingDoc = doc;
      updateDiag();
    },
    onCursor: (line, col) => {
      cursor = `Ln ${line}, Col ${col}`;
      if (editor) followTable(editor);
      updateDiag();
    },
    onDiagnostic: () => updateDiag(),
    // Samples the table: enough rows to find the usual keys, fast on big tables.
    keys: async (table, path) => (await nestedKeys(table, path)).map(k => k.name),
    validate: async (block, signal) => {
      try {
        await api.validate(block.text, signal);
        return null;
      } catch (e) {
        if (signal.aborted) throw e;
        if (e instanceof APIError && e.status === 400 && e.position) return diagnosticFor(block, e);
        throw e;
      }
    },
  });
  editor = ed;
  followTable(ed);
  const diagnosticFor = (block: Block, e: APIError): Diagnostic => {
    const r = ed.rangeIn(block, e.position!.line, e.position!.column);
    return { ...r, message: e.message };
  };
  if (store.get('vim', false)) void ed.setVim(true);

  // The split between editor and results.
  split.addEventListener('mousedown', e => {
    e.preventDefault();
    const startY = e.clientY;
    const startH = editorWrap.offsetHeight;
    const move = (m: MouseEvent) => resizeEditor(startH + m.clientY - startY);
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  });
  split.addEventListener('keydown', e => {
    if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
      e.preventDefault();
      resizeEditor(editorWrap.offsetHeight + (e.key === 'ArrowUp' ? -lineHeight : lineHeight));
    }
  });
  /** The tallest the editor may grow while a few result rows stay in view. */
  function maxEditorHeight(): number {
    const reserved = toolbar.offsetHeight + split.offsetHeight + histogramSpace + headHeight + 4 * rowHeight;
    return Math.max(80, main.clientHeight - reserved);
  }
  function resizeEditor(height: number): void {
    const max = maxEditorHeight();
    editorHeight = Math.round(Math.min(Math.max(height, 66), max));
    store.set('editorHeight', editorHeight);
    fitEditor();
  }
  /** Applies the chosen height, or less while the window is too short for it. */
  function fitEditor(): void {
    editorWrap.style.height = `${Math.min(editorHeight, maxEditorHeight())}px`;
    describeSplit();
  }
  function describeSplit(): void {
    split.setAttribute('aria-valuemin', '66');
    split.setAttribute('aria-valuemax', String(maxEditorHeight()));
    split.setAttribute('aria-valuenow', String(editorWrap.offsetHeight));
  }
  let editorHeight = store.get('editorHeight', 208);
  fitEditor();
  new ResizeObserver(fitEditor).observe(main);

  function renderTask(state: ChallengeState): void {
    const q = tasks.active;
    taskButton.replaceChildren('Tasks', h('span', { class: 'tcount' + (state.completed ? ' ok' : '') }, `${state.solvedQuestions}/${state.totalQuestions}`));
    taskButton.title = (state.completed ? 'All solved' : q ? `Next: ${q.title}` : 'No tasks') + ' (t)';
    taskButton.setAttribute('aria-expanded', String(tasks.isOpen));
    flagButton.hidden = !(state.completed && state.flag);
  }
  taskButton.addEventListener('click', () => tasks.toggle());
  tasks.set(initial);

  function renderRange(): void {
    const text = `Time range: ${timeRange ? `${short(timeRange.start)} – ${short(timeRange.end)}` : 'All time'}`;
    rangeButton.querySelector('.blabel')!.textContent = text;
    rangeButton.title = `${text} (or drag across the histogram)`;
    rangeButton.classList.toggle('on', !!timeRange);
  }
  renderRange();

  function setRange(range: TimeRange | null, rerun: boolean): void {
    timeRange = range;
    store.set(key('range'), range);
    renderRange();
    const last = pending ?? shown;
    if (!rerun || !last) return;
    // With any edits made since it ran, so the results match the editor.
    const block = ed.latest(last) ?? ed.current();
    if (hasCode(block.text)) void run(block);
  }

  /** Shows a saved or recent query, or a table's rows. It goes to the query
   * if the editor has it, takes the place of one opened this way and not
   * edited since, and otherwise goes below what the player wrote. Runs it
   * unless run is false, as for tables, which are usually refined first. */
  function openQuery(text: string, run = true): void {
    const same = blocks(ed.text).find(b => b.text.trim() === text.trim());
    const here = blockAt(ed.text, ed.view.state.selection.main.head);
    const opened = store.get<string[]>(key('opened'), [firstQuery]);
    if (same) {
      ed.view.dispatch({ selection: { anchor: same.to }, scrollIntoView: true });
    } else {
      store.set(key('opened'), [text, ...opened.filter(x => x !== text)].slice(0, 20));
      if (!here.text.trim() || !opened.includes(here.text)) return addQuery(text, run);
      ed.view.dispatch({
        changes: { from: here.from, to: here.to, insert: text },
        // Its own step to undo, however fast the clicks.
        annotations: isolateHistory.of('full'),
        selection: { anchor: here.from + text.length },
        scrollIntoView: true,
      });
    }
    ed.focus();
    if (run) ed.runCurrent();
  }

  /** Adds a query at the end of the editor, with the cursor at its end. */
  function addQuery(text: string, run = true): void {
    const doc = ed.text;
    const prefix = doc.trim() ? (doc.endsWith('\n\n') ? '' : doc.endsWith('\n') ? '\n' : '\n\n') : '';
    const from = doc.trim() ? doc.length + prefix.length : 0;
    ed.view.dispatch({
      annotations: isolateHistory.of('full'),
      changes: doc.trim() ? { from: doc.length, insert: prefix + text } : { from: 0, to: doc.length, insert: text },
      selection: { anchor: from + text.length },
      scrollIntoView: true,
    });
    ed.focus();
    if (run) ed.runCurrent();
  }

  /** Opens a query counting the values of by over query's rows, ignoring
   * a final take or limit, which only trims the preview. */
  /** The keys under a dynamic path, with the type of their first value,
   * from a sample of the table: enough rows to find the usual keys, fast
   * on big tables. Shared by the rail and editor completion. */
  function nestedKeys(table: string, path: string): Promise<NestedKey[]> {
    const id = `${table}\u0000${path}`;
    let keys = keyCache.get(id);
    if (!keys) {
      keys = api.query(`${kqlName(table)}\n| take 50000\n| project _b = ${path}\n| mv-apply _k = bag_keys(_b) to typeof(string) on (extend _t = gettype(_b[_k]))\n| summarize _n = count(), _t = take_any(_t) by _k\n| top 300 by _n`, null)
        .then(r => r.rows.filter(row => row[0]).map(row => ({ name: String(row[0]), type: String(row[2]) })));
      keys.catch(() => keyCache.delete(id));
      keyCache.set(id, keys);
    }
    return keys;
  }

  /** Shows the fields of the table the query under the cursor reads. */
  function followTable(e: Editor): void {
    const block = blockAt(e.text, e.view.state.selection.main.head);
    // Table names inside strings and comments do not count, and the
    // earliest one wins: the query's source comes before its joins.
    const code = block.text.replace(/@?"(?:[^"\\\n]|\\.)*"|@?'(?:[^'\\\n]|\\.)*'|\/\/[^\n]*/g, m => ' '.repeat(m.length));
    let best: { name: string; at: number } | null = null;
    for (const t of schema.tables) {
      const m = new RegExp(`(^|[^\\w.])${t.name.replace(/[^\w]/g, '\\$&')}($|[^\\w])`).exec(code);
      if (m && (!best || m.index < best.at)) best = { name: t.name, at: m.index };
    }
    if (best) rail.setTable(best.name);
  }

  function topValues(query: string, by: string): void {
    const base = query.trim().replace(/\s*\|\s*(take|limit)\s+\d+$/i, '');
    // A key named count_ would take the count's name and the sort.
    const n = by.split('=')[0].trim().toLowerCase() === 'count_' ? 'rows' : 'count_';
    addQuery(`${base}\n| summarize ${n} = count() by ${by}\n| sort by ${n} desc`);
  }

  /** Adds a clause to the query whose results are shown and runs it. */
  function refine(clause: string): void {
    const block = ed.appendToBlock(clause, shown && ed.latest(shown));
    void run(block);
  }

  async function run(block: Block): Promise<void> {
    running?.abort();
    const controller = new AbortController();
    running = controller;
    const gen = ++generation;
    const tracked = ed.track(block);
    pending = tracked;
    const show = () => {
      ed.untrack(shown);
      shown = tracked;
    };
    setMessage('Running…');
    setBusy(true);
    const ran = { query: block.text, timeRange, at: new Date().toISOString() };
    try {
      const result = await api.query(block.text, timeRange, controller.signal);
      if (gen !== generation) return;
      show();
      exportable = ran;
      results.set(result);
      remember(block.text);
      const parts = [`${count(result.rowCount)} row${result.rowCount === 1 ? '' : 's'}`, `${result.durationMs} ms`];
      const m = h('span', {}, parts.join(' · '));
      if (result.truncated) {
        m.append(' · ', h('span', { class: 'warn' }, result.truncated === 'rows'
          ? `first ${count(result.rowLimit ?? result.rowCount)} rows shown` : 'cut at the size limit'));
      }
      if (timeRange) m.append(' · range');
      setMessage(m);
      void updateHistogram(block, result, gen, controller.signal);
    } catch (e) {
      if (gen !== generation || controller.signal.aborted) return;
      const text = e instanceof Error ? e.message : 'The query failed.';
      show();
      exportable = null;
      // An edit made meanwhile may have moved the query, or changed it.
      const now = ed.unedited(tracked);
      if (now && e instanceof APIError && e.position) ed.showDiagnostic(diagnosticFor(now, e));
      results.message(text, true);
      histogram.set(null);
      setMessage(h('span', { class: 'err' }, e instanceof APIError && e.status === 429 ? 'Rate limited' : 'Query failed'));
      updateDiag();
    } finally {
      // running stays set, so the next run also aborts this run's
      // histogram queries.
      if (gen === generation) setBusy(false);
      if (pending === tracked) pending = null;
      if (shown !== tracked) ed.untrack(tracked);
    }
  }

  /** Stops the running query, keeping the results on screen. */
  function cancel(): void {
    running?.abort();
    generation++;
    setBusy(false);
    setMessage('Stopped');
  }

  async function updateHistogram(block: Block, result: QueryResult, gen: number, signal: AbortSignal): Promise<void> {
    const columns = result.columns;
    const k = [columns.findIndex(c => c.type === 'datetime' && /^(TimeGenerated|Timestamp|timestamp|time)$/.test(c.name)), columns.findIndex(c => c.type === 'datetime')].find(i => i >= 0) ?? -1;
    // Rows of a summarize are not events; counting them would mislead.
    if (k < 0 || !result.rows.length || aggregated(block.text)) return histogram.set(null);
    if (!result.truncated) {
      const times = result.rows.map(r => Date.parse(String(r[k]))).filter(Number.isFinite);
      return histogram.set(binTimes(times));
    }
    const column = kqlName(columns[k].name);
    try {
      // The extent first, so the bins fit the data rather than the deployment.
      const extent = await api.query(`${block.text}\n| summarize _lo = min(${column}), _hi = max(${column})`, timeRange, signal);
      if (gen !== generation) return;
      const lo = Date.parse(String(extent.rows[0]?.[0]));
      const hi = Date.parse(String(extent.rows[0]?.[1]));
      if (!Number.isFinite(lo) || !Number.isFinite(hi)) return histogram.set(null);
      const step = stepFor(Math.max(hi - lo, 1000));
      const bins = await api.query(`${block.text}\n| summarize _n = count() by _t = bin(${column}, ${stepLiteral(step)})`, timeRange, signal);
      if (gen !== generation) return;
      const counts = new Map<number, number>();
      for (const [t, n] of bins.rows) {
        const ms = Date.parse(String(t));
        if (Number.isFinite(ms)) counts.set(ms, Number(n));
      }
      const start = Math.floor(lo / step) * step;
      histogram.set(counts.size ? { start, end: Math.floor(hi / step) * step + step, step, counts } : null);
    } catch {
      if (gen === generation) histogram.set(null);
    }
  }

  function remember(query: string): void {
    const history = store.get<string[]>(key('history'), []).filter(q => q !== query);
    history.unshift(query);
    store.set(key('history'), history.slice(0, 50));
    rail.refreshQueries();
  }

  /** Saves the query under a name of its own. */
  function saveQuery(): void {
    const query = ed.current().text.trim();
    if (!query) return say('There is no query under the cursor to save.');
    const known = saved().find(x => x.query === query);
    ask('Query name', 'Save query', '', 'Save', known?.name ?? oneLine(query).slice(0, 80), (text, replace) => {
      const name = queryName(text);
      if (!replace && known?.name !== name && saved().some(x => x.name === name)) throw new InUse(`Another query is named ${name}.`);
      setSaved([{ name, query }, ...saved().filter(x => x.name !== name)]);
      say('Saved. Find it under Queries in the left rail.');
    });
  }

  function renameSaved(q: SavedQuery): void {
    ask('Query name', 'Rename query', '', 'Rename', q.name, text => {
      const name = queryName(text);
      if (name !== q.name && saved().some(x => x.name === name)) throw new Error(`Another query is named ${name}.`);
      setSaved(saved().map(x => x.name === q.name && x.query === q.query ? { name, query: q.query } : x));
    });
  }

  function deleteSaved(q: SavedQuery): void {
    setSaved(saved().filter(x => x.name !== q.name || x.query !== q.query));
    say(`Deleted ${q.name}.`);
  }

  function setSaved(all: SavedQuery[]): void {
    // The key is from when they were called hunts.
    store.set(key('hunts'), all);
    rail.refreshQueries();
  }

  function share(): void {
    const query = ed.current().text.trim();
    if (!query) return;
    const link = shareLink(query, timeRange);
    if (link) void copy(link);
    else say('The query is too long to share.');
  }

  /** Adds a teammate's query to the editor. It never runs by itself: a
   * link must not spend the player's queries. */
  function openShared(s: Shared): void {
    setRange(s.range, false);
    addQuery(s.query, false);
    setMessage('Shared query added. Ctrl+Enter runs it.');
  }

  /** The time ranges, ending at the deployment's last event. */
  function rangeItems(): MenuItem[] {
    const items: MenuItem[] = [{ label: 'All time', checked: !timeRange, run: () => setRange(null, true) }];
    if (!schema.timeSpan) return items;
    const end = Date.parse(schema.timeSpan.end) + 1;
    for (const [label, ms] of [['Last hour', 3600e3], ['Last 6 hours', 6 * 3600e3], ['Last 24 hours', 24 * 3600e3], ['Last 7 days', 7 * 24 * 3600e3]] as const) {
      const start = new Date(end - ms).toISOString();
      items.push({ label, detail: 'before the last event', checked: timeRange?.start === start, run: () => setRange({ start, end: new Date(end).toISOString() }, true) });
    }
    return items;
  }

  function settingsItems(): MenuItem[] {
    const theme = store.get<string>('theme', 'auto');
    const setTheme = (next: string) => {
      store.set('theme', next);
      applyTheme(next);
      histogram.draw();
    };
    const vim = store.get('vim', false);
    return [
      { label: 'Theme: follow the system', checked: theme === 'auto', run: () => setTheme('auto') },
      { label: 'Theme: dark', checked: theme === 'dark', run: () => setTheme('dark') },
      { label: 'Theme: light', checked: theme === 'light', run: () => setTheme('light') },
      'separator',
      { label: 'Vim keys in the editor', checked: vim, run: () => {
        store.set('vim', !vim);
        void ed.setVim(!vim);
        ed.focus();
      } },
      { label: 'Show the left rail', detail: 'Ctrl+B', checked: !body.classList.contains('norail'), run: toggleRail },
      'separator',
      { label: 'Search tables, fields and queries', detail: 'Ctrl+K', run: () => palette.open() },
      { label: `Striem ${schema.version}`, detail: 'Copy version', run: () => void copy(`Striem ${schema.version}`) },
    ];
  }

  function saved(): SavedQuery[] {
    return store.get<SavedQuery[]>(key('hunts'), []);
  }

  function commands(): Command[] {
    const out: Command[] = [];
    const action = (label: string, run: () => void, detail?: string) => out.push({ group: 'Actions', label, run, detail });
    action('Run query', () => ed.runCurrent(), 'Ctrl+Enter');
    action('Save query…', saveQuery);
    if (desktop) {
      action('Add files', () => void desktop.pick());
      action('Change or remove files', () => void desktop.manage());
      action('New workspace', desktop.create);
      action('Rename workspace', desktop.rename);
      action('Close workspace', () => void desktop.shut());
    } else {
      action('Copy link to query', share);
      action('Open tasks', () => tasks.open(), 't');
    }
    action('Toggle rail', toggleRail, 'Ctrl+B');
    const theme = store.get('theme', 'auto');
    action(`Theme: ${theme === 'auto' ? 'dark' : theme === 'dark' ? 'light' : 'follow system'}`, () => {
      const next = theme === 'auto' ? 'dark' : theme === 'dark' ? 'light' : 'auto';
      store.set('theme', next);
      applyTheme(next);
      histogram.draw();
    });
    const vim = store.get('vim', false);
    action(vim ? 'Turn off vim mode' : 'Turn on vim mode', () => {
      store.set('vim', !vim);
      void ed.setVim(!vim);
      ed.focus();
    });
    action('Focus editor', () => ed.focus(), 'Alt+1');
    action('Focus results', () => results.focus(), 'Alt+2');
    for (const x of rangeItems()) {
      if (x !== 'separator' && x.detail) out.push({ group: 'Time', label: x.label, detail: x.detail, run: x.run });
    }
    out.push({ group: 'Time', label: 'All time', run: () => setRange(null, true), detail: timeRange ? 'clear the range' : 'current' });
    for (const t of schema.tables) {
      out.push({ group: 'Tables', label: t.name, detail: `${count(t.rows)} rows`, run: () => openQuery(`${kqlName(t.name)}\n| take 100`, false) });
    }
    for (const q of tasks.state?.questions ?? []) out.push({ group: 'Tasks', label: q.title, detail: q.solved ? 'solved' : 'task', run: () => tasks.open(q.id) });
    for (const x of saved()) {
      out.push({ group: 'Queries', label: x.name, detail: 'saved', run: () => openQuery(x.query) });
      out.push({ group: 'Queries', label: `Rename ${x.name}…`, detail: 'saved', run: () => renameSaved(x) });
      out.push({ group: 'Queries', label: `Delete ${x.name}`, detail: 'saved', run: () => deleteSaved(x) });
    }
    for (const q of store.get<string[]>(key('history'), [])) {
      out.push({ group: 'Queries', label: oneLine(q).slice(0, 100), detail: 'recent', run: () => openQuery(q) });
    }
    for (const t of schema.tables) {
      for (const c of t.columns) out.push({ group: 'Fields', label: `${t.name}.${c.name}`, detail: c.type, run: () => ed.insert(kqlName(c.name)) });
    }
    return out;
  }

  function toggleRail(): void {
    const open = body.classList.toggle('norail');
    store.set('rail', !open);
  }

  window.addEventListener('keydown', e => {
    // A dialog has the window to itself.
    if (document.querySelector('dialog[open]')) return;
    const mod = e.ctrlKey || e.metaKey;
    if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      if (palette.isOpen) palette.close();
      else palette.open();
      return;
    }
    if (mod && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'b') {
      e.preventDefault();
      toggleRail();
      return;
    }
    if (e.altKey && !mod && ['1', '2', '3'].includes(e.key)) {
      e.preventDefault();
      if (e.key === '1') ed.focus();
      else if (e.key === '2') results.focus();
      else inspector.focus();
      return;
    }
    // From the editor too, where the focus stays after running a query.
    if (e.key === 'Escape' && busy && !palette.isOpen && !mod && (e.target as HTMLElement).closest?.('.cm-editor')) {
      cancel();
      return;
    }
    if (palette.isOpen || mod || e.altKey || typing(e)) return;
    if (e.key === 't' && !desktop) {
      e.preventDefault();
      tasks.toggle();
    } else if (e.key === '/') {
      e.preventDefault();
      ed.focus();
    } else if (e.key === 'Escape' && tasks.isOpen) {
      tasks.close();
    } else if (e.key === 'Escape' && busy) {
      cancel();
    }
  });

  // Refresh tasks when the tab returns, as another tab may have solved some.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') api.questions().then(s => tasks.set(s), () => {});
  });

  // A link pasted into this tab changes only the fragment.
  window.addEventListener('hashchange', () => {
    const s = takeShared();
    if (s) openShared(s);
  });

  ed.focus();
  // One that arrived while the page loaded replaces the first.
  shared = takeShared() ?? shared;
  if (shared) openShared(shared);
  else if (ed.current().text.trim()) ed.runCurrent();
}

function short(iso: string): string {
  return iso.replace('T', ' ').replace(/:00(\.0+)?Z$|(\.\d+)?Z$/, '');
}

void boot();

/** Whether the query's results are aggregates rather than events. */
function aggregated(query: string): boolean {
  const code = query.replace(/@?"(?:[^"\\\n]|\\.)*"|@?'(?:[^'\\\n]|\\.)*'|\/\/[^\n]*/g, '""');
  return /\|\s*(summarize|count|make-series|distinct|top-nested|top-hitters|evaluate)\b/i.test(code);
}
