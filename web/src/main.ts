import './style.css';
import { accessRequired, api, APIError, readiness, type ChallengeState, type QueryResult, type Schema, type TimeRange } from './api';
import { copyText, h, store, typing } from './dom';
import { Editor, type Diagnostic } from './editor';
import { count, kqlName } from './format';
import { binTimes, Histogram, stepFor, stepLiteral } from './histogram';
import { Inspector } from './inspector';
import { blockAt, type Block } from './kql';
import { Palette, type Command } from './palette';
import { Rail } from './rail';
import { Results, toCSV, toJSON } from './results';
import { Tasks } from './tasks';

type Hunt = { name: string; query: string };

const root = document.getElementById('app')!;
let accessDenied = false;

window.addEventListener(accessRequired, () => {
  if (accessDenied) return;
  accessDenied = true;
  screen('Access link required', 'Open the access link the organizers shared to use this Striem.');
});

applyTheme(store.get<string>('theme', 'auto'));

function applyTheme(theme: string): void {
  if (theme === 'dark' || theme === 'light') document.documentElement.dataset.theme = theme;
  else delete document.documentElement.dataset.theme;
}

function screen(title: string, text: string, error = false): void {
  root.replaceChildren(h('div', { class: 'screen' + (error ? ' err' : ''), role: error ? 'alert' : 'status' },
    h('h1', {}, title), h('p', {}, text)));
}

async function boot(): Promise<void> {
  screen('Striem', 'Loading…');
  for (let delay = 400; ; delay = Math.min(delay * 1.5, 3000)) {
    let ready: Awaited<ReturnType<typeof readiness>>;
    try {
      ready = await readiness();
    } catch {
      ready = { status: 'loading' };
    }
    if (accessDenied) return;
    if (ready.challengeName) document.title = `${ready.challengeName} · Striem`;
    if (ready.status === 'ok') break;
    if (ready.status === 'error') {
      screen(ready.challengeName || 'Striem', `The deployment could not load: ${ready.error ?? 'unknown error'}`, true);
      return;
    }
    screen(ready.challengeName || 'Striem', 'Loading the datasets…');
    await new Promise(r => setTimeout(r, delay));
  }
  try {
    const [schema, state] = await Promise.all([api.schema(), api.questions()]);
    start(schema, state);
  } catch (e) {
    if (!accessDenied) screen('Striem', e instanceof Error ? e.message : 'Could not load.', true);
  }
}

function start(schema: Schema, initial: ChallengeState): void {
  const key = (k: string) => `${schema.challengeName}.${k}`;
  let timeRange: TimeRange | null = store.get<TimeRange | null>(key('range'), null);
  let running: AbortController | null = null;
  let lastBlock: Block | null = null;
  let generation = 0;
  let cursor = '';
  let message: Node | string = '';
  let flash = 0;

  // Top line.
  const taskButton = h('button', { type: 'button', class: 'task', title: 'Tasks (t)', 'aria-haspopup': 'true' });
  const rangeButton = h('button', { type: 'button', class: 'range', title: 'Time range' });
  const top = h('header', { class: 'top' },
    h('span', { class: 'name' }, schema.challengeName), taskButton, h('span', { class: 'fill' }), rangeButton,
    h('button', { type: 'button', class: 'kbd', title: 'Command palette (Ctrl+K)', onclick: () => palette.open() }, 'Ctrl K'));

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
  });
  const results = new Results((row, columns) => {
    inspector.show(row, columns);
    main.classList.toggle('inspecting', !!row);
  }, text => void copy(text));
  const main = h('main', { class: 'main' }, editorWrap, split, histogram.el, results.el);

  const tasks = new Tasks(state => renderTask(state), text => void copy(text));
  const rail = new Rail(schema, { openTable: name => openQuery(`${kqlName(name)}\n| take 100`), insert: text => editor?.insert(text) });
  const body = h('div', { class: 'body' }, rail.el, main, inspector.el);
  const palette = new Palette(commands);
  root.replaceChildren(h('div', { class: 'app' }, top, tasks.el, body, status, palette.el));

  const railOpen = store.get('rail', true);
  body.classList.toggle('norail', !railOpen);
  editorWrap.style.height = `${store.get('editorHeight', 200)}px`;

  let saveTimer = 0;
  const firstTable = schema.tables[0]?.name;
  const ed = new Editor(editorWrap, {
    doc: store.get(key('doc'), firstTable ? `${kqlName(firstTable)}\n| take 100` : 'print "hello"'),
    schema: () => schema,
    onRun: block => void run(block),
    onChange: doc => {
      clearTimeout(saveTimer);
      saveTimer = window.setTimeout(() => store.set(key('doc'), doc), 300);
      updateDiag();
    },
    onCursor: (line, col) => {
      cursor = `Ln ${line}, Col ${col}`;
      if (editor) {
        const block = blockAt(editor.text, editor.view.state.selection.main.head);
        const table = schema.tables.find(t => new RegExp(`(^|[^\\w.])${t.name.replace(/[^\w]/g, '\\$&')}($|[^\\w])`).test(block.text));
        if (table) rail.setTable(table.name);
      }
      updateDiag();
    },
    onDiagnostic: () => updateDiag(),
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
      resizeEditor(editorWrap.offsetHeight + (e.key === 'ArrowUp' ? -22 : 22));
    }
  });
  function resizeEditor(height: number): void {
    const max = Math.max(80, main.clientHeight - 120);
    const v = Math.round(Math.min(Math.max(height, 66), max));
    editorWrap.style.height = `${v}px`;
    store.set('editorHeight', v);
    describeSplit();
  }
  function describeSplit(): void {
    split.setAttribute('aria-valuemin', '66');
    split.setAttribute('aria-valuemax', String(Math.max(80, main.clientHeight - 120)));
    split.setAttribute('aria-valuenow', String(editorWrap.offsetHeight));
  }
  describeSplit();

  function renderTask(state: ChallengeState): void {
    const q = tasks.active;
    taskButton.replaceChildren(
      h('span', { class: state.completed ? 'ok' : '' }, `${state.solvedQuestions}/${state.totalQuestions}`),
      ' ▸ ', state.completed ? 'Flag unlocked' : q ? q.title : 'No tasks');
    taskButton.setAttribute('aria-expanded', String(tasks.isOpen));
  }
  taskButton.addEventListener('click', () => tasks.toggle());
  tasks.set(initial);

  function renderRange(): void {
    rangeButton.textContent = timeRange ? `${short(timeRange.start)} – ${short(timeRange.end)}` : 'All time';
    rangeButton.classList.toggle('on', !!timeRange);
  }
  rangeButton.addEventListener('click', () => palette.open('time: '));
  renderRange();

  function setRange(range: TimeRange | null, rerun: boolean): void {
    timeRange = range;
    store.set(key('range'), range);
    renderRange();
    if (rerun && lastBlock) void run(lastBlock);
  }

  /** Opens a query as a new block at the end of the editor and runs it. */
  function openQuery(text: string): void {
    const doc = ed.text;
    const prefix = doc.trim() ? (doc.endsWith('\n\n') ? '' : doc.endsWith('\n') ? '\n' : '\n\n') : '';
    const from = doc.trim() ? doc.length + prefix.length : 0;
    ed.view.dispatch({
      changes: doc.trim() ? { from: doc.length, insert: prefix + text } : { from: 0, to: doc.length, insert: text },
      selection: { anchor: from + text.length },
      scrollIntoView: true,
    });
    ed.focus();
    ed.runCurrent();
  }

  /** Adds a clause to the query under the cursor and runs it. */
  function refine(clause: string): void {
    const block = ed.appendToBlock(clause);
    void run(block);
  }

  async function run(block: Block): Promise<void> {
    running?.abort();
    const controller = new AbortController();
    running = controller;
    const gen = ++generation;
    lastBlock = block;
    setMessage('Running…');
    main.classList.add('busy');
    try {
      const result = await api.query(block.text, timeRange, controller.signal);
      if (gen !== generation) return;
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
      if (e instanceof APIError && e.position) ed.showDiagnostic(diagnosticFor(block, e));
      results.message(text, true);
      histogram.set(null);
      setMessage(h('span', { class: 'err' }, e instanceof APIError && e.status === 429 ? 'Too many queries at once; try again.' : 'Query failed'));
      updateDiag();
    } finally {
      if (gen === generation) {
        main.classList.remove('busy');
        running = null;
      }
    }
  }

  async function updateHistogram(block: Block, result: QueryResult, gen: number, signal: AbortSignal): Promise<void> {
    const columns = result.columns;
    const k = [columns.findIndex(c => c.type === 'datetime' && /^(TimeGenerated|Timestamp|timestamp|time)$/.test(c.name)), columns.findIndex(c => c.type === 'datetime')].find(i => i >= 0) ?? -1;
    if (k < 0 || !result.rows.length) return histogram.set(null);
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
  }

  function hunts(): Hunt[] {
    return store.get<Hunt[]>(key('hunts'), []);
  }

  function commands(): Command[] {
    const out: Command[] = [];
    const action = (label: string, run: () => void, detail?: string) => out.push({ group: 'Actions', label, run, detail });
    action('Run query', () => ed.runCurrent(), 'Ctrl+Enter');
    action('Copy results as CSV', () => {
      const r = results.result;
      if (r.columns.length) void copy(toCSV(r.columns, r.rows));
    });
    action('Copy results as JSON', () => {
      const r = results.result;
      if (r.columns.length) void copy(toJSON(r.columns, r.rows));
    });
    action('Save query as hunt', () => {
      const query = ed.current().text.trim();
      if (!query) return;
      const name = query.split('\n').find(l => l.trim())!.trim().slice(0, 60);
      store.set(key('hunts'), [{ name, query }, ...hunts().filter(x => x.query !== query)]);
      say('Saved.');
    });
    action('Open tasks', () => tasks.open(), 't');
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
    const time = (label: string, ms: number) => {
      if (!schema.timeSpan) return;
      const end = Date.parse(schema.timeSpan.end) + 1;
      out.push({ group: 'Time', label: `time: ${label}`, run: () => setRange({ start: new Date(end - ms).toISOString(), end: new Date(end).toISOString() }, true), detail: 'before the last event' });
    };
    out.push({ group: 'Time', label: 'time: all', run: () => setRange(null, true), detail: timeRange ? 'clear the range' : 'current' });
    time('last hour', 3600e3);
    time('last 6 hours', 6 * 3600e3);
    time('last 24 hours', 24 * 3600e3);
    time('last 7 days', 7 * 24 * 3600e3);
    for (const t of schema.tables) {
      out.push({ group: 'Tables', label: t.name, detail: `${count(t.rows)} rows`, run: () => openQuery(`${kqlName(t.name)}\n| take 100`) });
    }
    for (const q of tasks.state?.questions ?? []) out.push({ group: 'Tasks', label: q.title, detail: q.solved ? 'solved' : 'task', run: () => tasks.open(q.id) });
    for (const x of hunts()) {
      out.push({ group: 'Hunts', label: x.name, detail: 'saved', run: () => openQuery(x.query) });
      out.push({ group: 'Hunts', label: `delete: ${x.name}`, detail: 'saved', run: () => store.set(key('hunts'), hunts().filter(y => y.query !== x.query)) });
    }
    for (const q of store.get<string[]>(key('history'), [])) {
      out.push({ group: 'Hunts', label: q.replace(/\s*\n\s*/g, ' ').slice(0, 100), detail: 'recent', run: () => openQuery(q) });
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
    if (palette.isOpen || mod || e.altKey || typing(e)) return;
    if (e.key === 't') {
      e.preventDefault();
      tasks.toggle();
    } else if (e.key === '/') {
      e.preventDefault();
      ed.focus();
    } else if (e.key === 'Escape' && tasks.isOpen) {
      tasks.close();
    }
  });

  // Refresh tasks when the tab returns, as another tab may have solved some.
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') api.questions().then(s => tasks.set(s), () => {});
  });

  ed.focus();
  if (ed.current().text.trim()) ed.runCurrent();
}

function short(iso: string): string {
  return iso.replace('T', ' ').replace(/:00(\.0+)?Z$|(\.\d+)?Z$/, '');
}

void boot();
