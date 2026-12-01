import type { Completion } from '@codemirror/autocomplete';
import type { EditorState } from '@codemirror/state';
import { accessRequiredEvent, request } from './api';
import { createQueryEditor } from './features/query-editor';
import {
  nextResultSort,
  resultContext,
  resultIdentity,
  resultRowKey,
  resultTime,
  resultValue,
  sortResultRows,
} from './features/results';
import type { ResultSort } from './features/results';
import { createTimeline } from './features/timeline';
import { formatDatetime, isDatetimeText } from './features/time-format';
import { fieldFilterTarget, jsonPreview } from './features/json-fields';
import { buildChart } from './features/chart-model';
import type { ChartModel } from './features/chart-model';
import { renderChart } from './features/charts';
import {
  parseLocalInput,
  parseStoredRange,
  presetRange,
  timeRangeDescription,
  timeRangeLabel,
  timeRangeRequest,
  toLocalInput,
} from './features/time-range';
import type { QueryTimeRange } from './features/time-range';
import type { TimeZoneMode } from './features/time-format';
import { parseFieldsResponse, parseSchemaResponse } from './features/schema';
import { parseAnswerResponse, parseChallengeState, parseQueryResult } from './features/responses';
import { formatQuery } from './kql/format';
import { addTimeRangeFilter, addValueFilter, matchingEventsQuery, querySource, replaceQuerySource, topValuesQuery } from './kql/query';
import type { QueryBlock } from './kql/query';
import {
  createBrowserStorage,
  readQuestionDrafts,
  readQueryHistory,
  readSavedQueries,
  storageKeys,
} from './storage';
import type {
  ChallengeState,
  EventRow,
  FieldGroup,
  FieldMetadata,
  InvestigationQuestion,
  QueryError,
  QueryHistoryItem,
  QueryResult,
  SavedQuery,
  SchemaTable,
} from './types';
import { createEventDialog } from './ui/event-dialog';
import { createMobileWorkspace } from './ui/mobile';
import { enableTabKeyboardNavigation, renderTabSelection } from './ui/tabs';
import { createToast } from './ui/toast';
import type { ToastAction } from './ui/toast';

function $<T extends Element = HTMLElement>(selector: string): T {
  const element = document.querySelector<T>(selector);
  if (!element) throw new Error(`Missing element ${selector}`);
  return element;
}

const ui = {
  columnSort: 'column-sort',
  rowIconAction: 'row-icon-action',
  rawValue: 'raw-value',
  compactRow: 'compact-row',
  compactMain: 'compact-main',
  compactAction: 'compact-action',
  fieldGroup: 'field-group',
  fieldRow: 'field-row',
  questionCard: 'question-card',
  questionHead: 'question-card-head',
  questionPrompt: 'question-prompt',
  muted: 'muted',
} as const;
const toast = createToast($('#toast'), $('#toast-message'), $('#toast-action'));
const showToast = (message: string, action?: ToastAction) => toast.show(message, action);
const browserStorage = createBrowserStorage(() => {
  showToast('Browser storage is unavailable. Changes will not persist.');
});
const writeStored = <T>(key: string, value: T) => browserStorage.write(key, value);
const eventDialog = createEventDialog(document, showToast);
// The event viewer's Fields view pivots on a field of the row or dynamic
// value it shows.
const showRaw = (value: unknown, base?: string) => eventDialog.show(value, {
  ...(base === undefined ? {} : { base }),
  onPivot: (field, negate) => {
    const target = fieldFilterTarget(field);
    pivotOnValue(target.expression, target.value, negate);
  },
});
const mobileWorkspace = createMobileWorkspace(document, () => runQuery());
// Result times show in UTC, as stored, unless the player switches to the
// browser's zone; the choice persists in this browser.
const timeZoneStorageKey = 'striem.timeZone';
let timeZone: TimeZoneMode = (() => {
  try {
    return window.localStorage.getItem(timeZoneStorageKey) === 'local' ? 'local' : 'utc';
  } catch {
    return 'utc';
  }
})();
const timeline = createTimeline({
  root: $('#result-timeline'),
  bars: $('#timeline-bars'),
  start: $('#timeline-start'),
  end: $('#timeline-end'),
}, addTimelineFilter, () => timeZone);

/** displayValue is how a result value reads in the table, cards and labels. */
function displayValue(value: unknown): string {
  return isDatetimeText(value) ? formatDatetime(value, timeZone) : resultValue(value);
}
const availableTables = new Set(['Events']);
/** How many recent hunts the browser keeps. */
const maxQueryHistory = 50;

let commonFields: FieldMetadata[] = [];
let fieldGroups: FieldGroup[] = [];
let dataSources: SchemaTable[] = [];
let fieldCompletions: Completion[] = [];
let tableCompletions: Completion[] = [{ label: 'Events', type: 'class' }];
let activeTable = 'Events';
let fieldsReady = false;
let fieldsRequestGeneration = 0;
let fieldsController: AbortController | null = null;

let queryHistory = readQueryHistory(browserStorage);
let savedQueries = readSavedQueries(browserStorage);
let queryLibraryView: 'saved' | 'history' = 'saved';
/** The saved hunt the save dialog renames, if it is renaming one. */
let renamingHuntId: string | null = null;
let sidePanelView: 'fields' | 'questions' | 'hunts' = 'fields';
let lastResult: QueryResult | null = null;
let lastResultQuery: string | null = null;
let queryOutcome: 'idle' | 'success' | 'failed' | 'canceled' = 'idle';
let resultSort: ResultSort = { column: null, direction: 'asc' };
const resultColumnWidths = new Map<string, number>();
let selectedResultKey: string | null = null;
let selectedResultValue: { column: string; value: unknown; row: EventRow } | null = null;
let queryRunning = false;
let queryController: AbortController | null = null;
let validationTimer: number | undefined;
let validationController: AbortController | null = null;
let validationGeneration = 0;
let challengeState: ChallengeState = { questions: [], solvedQuestions: 0, totalQuestions: 0, completed: false };
const questionFeedback = new Map<string, string>();
const questionDrafts = readQuestionDrafts(browserStorage);
const questionCooldowns = new Map<string, number>();
const questionCooldownTimers = new Map<string, number>();
let activeQuestionId: string | null = null;
let questionRequestGeneration = 0;
let questionController: AbortController | null = null;
let questionsLoaded = false;
let questionSubmitting = false;
const sharedQuery = new URL(window.location.href).searchParams.get('q');
const timeRangeStorageKey = 'striem.timeRange';
// A shared link's range wins over the one this browser last used.
let queryTimeRange: QueryTimeRange | null = (() => {
  const parameters = new URL(window.location.href).searchParams;
  if (parameters.has('from') && parameters.has('to')) {
    return parseStoredRange({ start: parameters.get('from'), end: parameters.get('to'), preset: 'custom' });
  }
  try {
    return parseStoredRange(JSON.parse(window.localStorage.getItem(timeRangeStorageKey) ?? 'null'));
  } catch {
    return null;
  }
})();
/** The latest event time, for presets relative to the data. */
let latestEventTime: string | null = null;
/** The range the shown results were produced with. */
let lastResultTimeRange: QueryTimeRange | null = null;

function persistQuestionDrafts(): void {
  writeStored(storageKeys.questionDrafts, Array.from(questionDrafts, ([id, value]) => ({ id, value })));
}

function activeQuestion(): InvestigationQuestion | undefined {
  return challengeState.questions.find(question => question.id === activeQuestionId);
}

function nextUnsolvedQuestionId(afterQuestionId: string): string | null {
  const questions = challengeState.questions;
  const currentIndex = questions.findIndex(question => question.id === afterQuestionId);
  if (currentIndex < 0) return questions.find(question => !question.solved)?.id || null;
  for (let offset = 1; offset < questions.length; offset++) {
    const candidate = questions[(currentIndex + offset) % questions.length];
    if (candidate && !candidate.solved) return candidate.id;
  }
  return null;
}

const defaultQuery = 'Events\n| order by TimeGenerated desc\n| take 100';
const queryEditor = createQueryEditor({
  parent: $('#query'),
  initialDocument: sharedQuery || defaultQuery,
  availableTables,
  getTableCompletions: () => tableCompletions,
  getFieldCompletions: () => {
    const query = queryEditor.currentQuery().text;
    // Composite queries can expose fields from several sources or aliases.
    const source = /\b(?:join|union|lookup|let)\b/i.test(query) ? 'Events' : querySource(query) || activeTable;
    const seen = new Set<string>();
    return fieldCompletions.filter(completion => {
      if (source !== 'Events' && !completion.detail?.endsWith(` · ${source}`)
        && !completion.detail?.endsWith(' · Common')) return false;
      if (seen.has(completion.label)) return false;
      seen.add(completion.label);
      return true;
    });
  },
  onDocumentChange: () => {
    queryController?.abort();
    queryOutcome = 'idle';
    updateResultNotice();
    syncActiveTable();
    $('#query-error').classList.add('hidden');
    scheduleQueryValidation(queryEditor.currentQuery());
    if (activeTabId) scheduleSaveQueryTabs();
  },
  onSelectionChange: () => {
    updateResultNotice();
    syncActiveTable();
  },
  onRun: () => void runQuery(),
  onFormat: () => formatEditorQueries(),
});
const editor = queryEditor.view;

$('.skip-link').addEventListener('click', event => {
  event.preventDefault();
  mobileWorkspace.show('query');
  editor.focus();
});

function asQueryError(error: unknown): QueryError {
  if (!error || typeof error !== 'object') return { message: String(error) };
  const candidate = error as Record<string, unknown>;
  const queryError: QueryError = {};
  if (typeof candidate.error === 'string') queryError.error = candidate.error;
  if (typeof candidate.message === 'string') queryError.message = candidate.message;
  if (typeof candidate.retryAfterMs === 'number') queryError.retryAfterMs = candidate.retryAfterMs;
  const position = candidate.position;
  if (position && typeof position === 'object') {
    const coordinates = position as Record<string, unknown>;
    if (typeof coordinates.line === 'number' && typeof coordinates.column === 'number') {
      queryError.position = { line: coordinates.line, column: coordinates.column };
    }
  }
  return queryError;
}

function cancelQueryValidation(): void {
  window.clearTimeout(validationTimer);
  validationTimer = undefined;
  validationController?.abort();
  validationController = null;
  validationGeneration++;
}

function updateResultNotice(): void {
  const notice = $('#results-notice');
  let message = '';
  if (lastResult !== null) {
    if (queryRunning) message = 'Query running. Showing results from the last successful run.';
    else if (queryOutcome === 'failed') message = 'Query failed. Showing results from the last successful run.';
    else if (queryOutcome === 'canceled') message = 'Query canceled. Showing results from the last successful run.';
    else if (queryEditor.currentQuery().text !== lastResultQuery) message = 'Query changed. Run it to update these results.';
    else if (lastResultTimeRange !== queryTimeRange) message = 'Time range changed. Run the query to update these results.';
  }
  notice.textContent = message;
  notice.classList.toggle('hidden', !message);
}

function scheduleQueryValidation(block: QueryBlock): void {
  cancelQueryValidation();
  const query = block.text;
  if (!query.trim()) return;
  const generation = validationGeneration;
  validationTimer = window.setTimeout(async () => {
    const controller = new AbortController();
    validationController = controller;
    try {
      await request<void>('/api/query/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ query, timeRange: timeRangeRequest(queryTimeRange) }),
        signal: controller.signal,
      });
    } catch (error) {
      if (controller.signal.aborted || generation !== validationGeneration) return;
      const queryError = asQueryError(error);
      if (queryError.position) queryEditor.showDiagnostic(queryError, block);
    } finally {
      if (validationController === controller) validationController = null;
    }
  }, 400);
}

async function runQuery() {
  if (queryRunning) {
    queryController?.abort();
    return;
  }
  cancelQueryValidation();
  queryRunning = true;
  mobileWorkspace.setRunning(true);
  const controller = new AbortController();
  queryController = controller;
  const errorBox = $('#query-error');
  const runButton = $<HTMLButtonElement>('#run-query');
  const mobileRunButton = $<HTMLButtonElement>('#mobile-run-query');
  const block = queryEditor.currentQuery();
  const query = block.text;
  const tabAtStart = activeTabId;
  if (!query.trim()) {
    queryRunning = false;
    mobileWorkspace.setRunning(false);
    queryController = null;
    showToast('Place the cursor in a query to run it.');
    return;
  }
  errorBox.classList.add('hidden');
  queryEditor.clearDiagnostics();
  runButton.classList.add('loading');
  runButton.setAttribute('aria-label', 'Cancel running query');
  mobileRunButton.setAttribute('aria-label', 'Cancel running query');
  $('#run-label').textContent = 'Cancel';
  $('#mobile-run-label').textContent = 'Cancel';
  $('#query-stats').textContent = 'Running KQL query';
  $('#results-content').classList.toggle('query-stale', lastResult !== null);
  $('#results-content').setAttribute('aria-busy', 'true');
  updateResultNotice();
  recordQuery(query);
  const started = performance.now();
  const elapsedTimer = window.setInterval(() => {
    const elapsed = Math.max(1, Math.floor((performance.now() - started) / 1000));
    $('#query-stats').textContent = `Running KQL query · ${elapsed} s`;
  }, 1000);
  try {
    const ranAt = queryTimeRange;
    const rawResult = await request<unknown>('/api/query', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ query, timeRange: timeRangeRequest(ranAt) }),
      signal: controller.signal,
    });
    if (controller.signal.aborted || queryEditor.currentQuery().text !== query) {
      throw new DOMException('Query canceled', 'AbortError');
    }
    const result = parseQueryResult(rawResult);
    lastResultQuery = query;
    lastResultTimeRange = ranAt;
    queryOutcome = 'success';
    renderResults(result);
    if (window.matchMedia('(max-width: 900px)').matches) {
      mobileWorkspace.show('results');
    }
    const stats = $('#query-stats');
    stats.textContent = `${formatCount(result.rowCount, 'row')}${result.truncated ? ' (truncated)' : ''} · ${result.durationMs} ms`;
    stats.title = '';
    if (result.visualization && !chartModel) {
      // Visualizations Striem does not draw are reported with the table.
      stats.textContent += ` · render ${result.visualization.type}`;
      stats.title = chartUnsupported;
    }
  } catch (error) {
    if (controller.signal.aborted || (error instanceof DOMException && error.name === 'AbortError')) {
      // Switching tabs cancels a running query; the new tab keeps its state.
      if (tabAtStart !== activeTabId) return;
      queryOutcome = 'canceled';
      $('#query-stats').textContent = 'Query canceled';
      return;
    }
    queryOutcome = 'failed';
    const queryError = asQueryError(error);
    const editorLine = queryError.position ? queryError.position.line + block.line - 1 : 0;
    const editorColumn = queryError.position?.line === 1 ? queryError.position.column + block.column - 1 : queryError.position?.column;
    const position = queryError.position ? `Line ${editorLine}, column ${editorColumn}: ` : '';
    const serverMessage = queryError.error || queryError.message;
    const message = !serverMessage || /failed to fetch|invalid server response/i.test(serverMessage)
      ? 'The query service did not respond. Your query is unchanged. Run it again.'
      : serverMessage;
    errorBox.textContent = position + message;
    errorBox.classList.remove('hidden');
    $('#query-stats').textContent = 'Query failed';
    queryEditor.showDiagnostic(queryError, block);
    if (!lastResult) renderFailedQueryState(Boolean(queryError.position));
  } finally {
    window.clearInterval(elapsedTimer);
    queryRunning = false;
    mobileWorkspace.setRunning(false);
    if (queryController === controller) queryController = null;
    runButton.classList.remove('loading');
    runButton.removeAttribute('aria-label');
    mobileRunButton.setAttribute('aria-label', 'Run query');
    $('#run-label').textContent = 'Run query';
    $('#mobile-run-label').textContent = 'Run';
    $('#results-content').classList.remove('query-stale');
    $('#results-content').removeAttribute('aria-busy');
    updateResultNotice();
  }
}

// ---------- Query tabs ----------

interface QueryTab {
  id: string;
  state: EditorState;
  result: QueryResult | null;
  resultQuery: string | null;
  resultTimeRange: QueryTimeRange | null;
  outcome: typeof queryOutcome;
  sort: ResultSort;
}

const queryTabsStorageKey = 'striem.queryTabs';
const maxQueryTabs = 12;
let queryTabs: QueryTab[] = [];
let activeTabId = '';
let saveTabsTimer: number | undefined;

function newTabId(): string {
  return crypto.randomUUID?.() || `${Date.now()}-${Math.random()}`;
}

function newQueryTab(document: string): QueryTab {
  return {
    id: newTabId(), state: queryEditor.createState(document), result: null, resultQuery: null,
    resultTimeRange: null, outcome: 'idle', sort: { column: null, direction: 'asc' },
  };
}

// initializeQueryTabs restores the tabs this browser had open. A shared
// link opens in a tab of its own, or in the tab that already holds it.
function initializeQueryTabs(): void {
  let stored: { active?: unknown; tabs?: unknown } | null = null;
  try {
    stored = JSON.parse(window.localStorage.getItem(queryTabsStorageKey) ?? 'null');
  } catch {
    stored = null;
  }
  const documents = Array.isArray(stored?.tabs)
    ? stored.tabs.filter((tab): tab is { id: string; doc: string } => Boolean(tab) && typeof tab === 'object'
      && typeof (tab as { id?: unknown }).id === 'string' && typeof (tab as { doc?: unknown }).doc === 'string'
      && (tab as { doc: string }).doc.length <= 32 << 10).slice(0, maxQueryTabs)
    : [];
  if (!documents.length) {
    queryTabs = [{ ...newQueryTab(''), state: editor.state }];
    activeTabId = queryTabs[0]!.id;
    forgetSharedLink();
    return;
  }
  queryTabs = documents.map(tab => ({ ...newQueryTab(tab.doc), id: tab.id }));
  let active = queryTabs.find(tab => tab.id === stored?.active) ?? queryTabs[0]!;
  if (sharedQuery) {
    active = queryTabs.find(tab => tab.state.doc.toString() === sharedQuery) ?? (() => {
      const tab = newQueryTab(sharedQuery);
      queryTabs.push(tab);
      if (queryTabs.length > maxQueryTabs) queryTabs.shift();
      return tab;
    })();
  }
  activeTabId = active.id;
  queryEditor.setState(active.state);
  forgetSharedLink();
}

// forgetSharedLink drops an opened share link's query from the address bar,
// so reloading restores the tabs instead of opening the link again.
function forgetSharedLink(): void {
  if (!sharedQuery) return;
  const url = new URL(window.location.href);
  ['q', 'from', 'to'].forEach(name => url.searchParams.delete(name));
  window.history.replaceState(null, '', url);
}

function activeQueryTab(): QueryTab {
  return queryTabs.find(tab => tab.id === activeTabId)!;
}

function saveQueryTabs(): void {
  window.clearTimeout(saveTabsTimer);
  activeQueryTab().state = editor.state;
  writeStored(queryTabsStorageKey, {
    active: activeTabId,
    tabs: queryTabs.map(tab => ({ id: tab.id, doc: tab.state.doc.toString() })),
  });
}

function scheduleSaveQueryTabs(): void {
  window.clearTimeout(saveTabsTimer);
  saveTabsTimer = window.setTimeout(() => {
    saveQueryTabs();
    renderQueryTabs();
  }, 400);
}

function renderQueryTabs(): void {
  const list = $('#query-tab-list');
  const focusedId = (document.activeElement as HTMLElement | null)?.dataset?.tabId;
  list.replaceChildren();
  queryTabs.forEach((tab, index) => {
    const document = tab.id === activeTabId ? editor.state.doc.toString() : tab.state.doc.toString();
    const button = window.document.createElement('button');
    button.type = 'button';
    button.className = 'query-tab';
    button.id = `query-tab-${tab.id}`;
    button.dataset.tabId = tab.id;
    button.setAttribute('role', 'tab');
    button.setAttribute('aria-controls', 'query');
    const selected = tab.id === activeTabId;
    button.setAttribute('aria-selected', String(selected));
    button.classList.toggle('selected', selected);
    button.tabIndex = selected ? 0 : -1;
    const label = document.trim() ? queryLabel(document) : `Query ${index + 1}`;
    button.textContent = label;
    button.title = label;
    button.addEventListener('click', () => switchQueryTab(tab.id));
    button.addEventListener('auxclick', event => {
      if (event.button === 1) closeQueryTab(tab.id);
    });
    button.addEventListener('keydown', event => {
      if (event.key === 'Delete') {
        event.preventDefault();
        closeQueryTab(tab.id);
      }
    });
    list.append(button);
  });
  $('#query').setAttribute('aria-labelledby', `query-tab-${activeTabId}`);
  $('#close-query-tab').classList.toggle('hidden', queryTabs.length < 2);
  $('.query-tabs').classList.toggle('single', queryTabs.length < 2);
  $<HTMLButtonElement>('#new-query-tab').disabled = queryTabs.length >= maxQueryTabs;
  if (focusedId) list.querySelector<HTMLButtonElement>(`[data-tab-id="${CSS.escape(focusedId)}"]`)?.focus();
}

// switchQueryTab shows another tab's query and results. A query still
// running in the old tab is canceled.
function switchQueryTab(id: string): void {
  if (id === activeTabId || !queryTabs.some(tab => tab.id === id)) return;
  if (queryRunning) queryController?.abort();
  cancelQueryValidation();
  const current = activeQueryTab();
  Object.assign(current, {
    state: editor.state, result: lastResult, resultQuery: lastResultQuery, resultTimeRange: lastResultTimeRange,
    outcome: queryRunning ? 'canceled' : queryOutcome, sort: resultSort,
  });
  activeTabId = id;
  const next = activeQueryTab();
  queryEditor.setState(next.state);
  lastResult = next.result;
  lastResultQuery = next.resultQuery;
  lastResultTimeRange = next.resultTimeRange;
  queryOutcome = next.outcome;
  resultSort = next.sort;
  $('#query-error').classList.add('hidden');
  if (lastResult) {
    renderResults(lastResult, false);
    $('#query-stats').textContent = `${formatCount(lastResult.rowCount, 'row')}${lastResult.truncated ? ' (truncated)' : ''} · ${lastResult.durationMs} ms`;
  } else {
    clearResultsView();
  }
  updateResultNotice();
  syncActiveTable();
  saveQueryTabs();
  renderQueryTabs();
  scheduleQueryValidation(queryEditor.currentQuery());
}

function addQueryTab(document = ''): void {
  if (queryTabs.length >= maxQueryTabs) {
    showToast(`Close a tab first; at most ${maxQueryTabs} query tabs stay open.`);
    return;
  }
  const tab = newQueryTab(document);
  queryTabs.push(tab);
  switchQueryTab(tab.id);
  editor.focus();
}

function closeQueryTab(id: string): void {
  if (queryTabs.length < 2) return;
  const index = queryTabs.findIndex(tab => tab.id === id);
  if (index < 0) return;
  if (id === activeTabId) switchQueryTab((queryTabs[index + 1] ?? queryTabs[index - 1])!.id);
  const [closed] = queryTabs.splice(index, 1);
  saveQueryTabs();
  renderQueryTabs();
  $<HTMLButtonElement>(`#query-tab-${activeTabId}`).focus();
  if (closed && closed.state.doc.toString().trim()) {
    showToast('Query tab closed', { label: 'Undo', handler: () => {
      if (queryTabs.length >= maxQueryTabs) return;
      queryTabs.splice(Math.min(index, queryTabs.length), 0, closed);
      switchQueryTab(closed.id);
    } });
  }
}

// clearResultsView shows the first-run state for a tab without results.
function clearResultsView(): void {
  clearSelectedResultValue();
  chartedResult = null;
  chartModel = null;
  $('#result-view-tabs').classList.add('hidden');
  $('#result-chart').classList.add('hidden');
  $('#result-chart').replaceChildren();
  $('#results-content').classList.remove('hidden');
  ['#result-head', '#result-body', '#mobile-result-list'].forEach(selector => $(selector).replaceChildren());
  ['#table-wrap', '#mobile-result-list', '#result-value-actions', '#result-timeline', '#results-truncated', '#results-time-range']
    .forEach(selector => $(selector).classList.add('hidden'));
  $('#empty-results').classList.remove('hidden');
  $('#empty-results-title').textContent = 'Run a query to begin';
  $('#empty-results-detail').textContent = 'Write a query, or choose a data source and fields from the Fields panel. Press Shift+Enter to run.';
  const action = $<HTMLButtonElement>('#empty-results-action');
  action.textContent = 'Run current query';
  action.dataset.action = 'run';
  $('#query-stats').textContent = 'Ready to run';
  $('#mobile-result-count').textContent = '0';
}

// renderFailedQueryState replaces the first-run prompt after a failure, so
// the empty results do not offer to run the same failing query again.
function renderFailedQueryState(positioned: boolean): void {
  $('#empty-results-title').textContent = 'The query failed';
  $('#empty-results-detail').textContent = positioned
    ? 'The error is marked in the editor. Fix it, then run the query again.'
    : 'Read the error under the editor, adjust the query, then run it again.';
  const action = $<HTMLButtonElement>('#empty-results-action');
  action.textContent = 'Edit query';
  action.dataset.action = 'edit';
}

function sortedResultRows(result: QueryResult): EventRow[] {
  return sortResultRows(result, resultSort);
}

function formatCount(count: number, noun: string): string {
  return `${count.toLocaleString()} ${noun}${count === 1 ? '' : 's'}`;
}

function sortResults(column: string): void {
  resultSort = nextResultSort(resultSort, column);
  if (lastResult) renderResults(lastResult, false);
  document.querySelector<HTMLButtonElement>(`.column-sort[data-column="${CSS.escape(column)}"]`)?.focus();
}

function addColumnResizer(header: HTMLTableCellElement, column: string): void {
  const resizer = document.createElement('span');
  resizer.className = 'column-resizer';
  resizer.setAttribute('role', 'separator');
  resizer.setAttribute('aria-orientation', 'vertical');
  resizer.setAttribute('aria-label', `Resize ${column} column`);
  resizer.setAttribute('aria-valuemin', '96');
  resizer.tabIndex = 0;
  const resize = (width: number) => {
    const next = Math.max(96, width);
    resultColumnWidths.set(column, next);
    header.style.width = `${next}px`;
    header.style.minWidth = `${next}px`;
    header.style.maxWidth = `${next}px`;
    resizer.setAttribute('aria-valuenow', String(Math.round(next)));
    resizer.setAttribute('aria-valuetext', `${Math.round(next)} pixels wide`);
  };
  let finishDrag: (() => void) | undefined;
  let cancelDrag: (() => void) | undefined;
  resizer.addEventListener('pointerdown', event => {
    if (!event.isPrimary || event.button !== 0) return;
    event.preventDefault();
    finishDrag?.();
    const startX = event.clientX;
    const startWidth = header.getBoundingClientRect().width;
    const pointerId = event.pointerId;
    resizer.setPointerCapture(pointerId);
    const move = (moveEvent: PointerEvent) => {
      if (moveEvent.pointerId === pointerId) resize(startWidth + moveEvent.clientX - startX);
    };
    const cleanup = () => {
      resizer.removeEventListener('pointermove', move);
      resizer.removeEventListener('pointerup', stop);
      resizer.removeEventListener('pointercancel', stop);
      resizer.removeEventListener('lostpointercapture', stop);
      finishDrag = undefined;
      cancelDrag = undefined;
      if (resizer.hasPointerCapture(pointerId)) resizer.releasePointerCapture(pointerId);
    };
    const stop = (stopEvent: PointerEvent) => {
      if (stopEvent.pointerId === pointerId) cleanup();
    };
    finishDrag = cleanup;
    cancelDrag = () => { resize(startWidth); cleanup(); };
    resizer.addEventListener('pointermove', move);
    resizer.addEventListener('pointerup', stop);
    resizer.addEventListener('pointercancel', stop);
    resizer.addEventListener('lostpointercapture', stop);
  });
  resizer.addEventListener('keydown', event => {
    if (event.key === 'Escape' && cancelDrag) {
      event.preventDefault();
      cancelDrag();
      return;
    }
    if (!['ArrowLeft', 'ArrowRight'].includes(event.key)) return;
    event.preventDefault();
    resize(header.getBoundingClientRect().width + (event.key === 'ArrowRight' ? 16 : -16));
  });
  const storedWidth = resultColumnWidths.get(column);
  if (storedWidth) resize(storedWidth);
  const initialWidth = storedWidth || 96;
  resizer.setAttribute('aria-valuenow', String(Math.round(initialWidth)));
  resizer.setAttribute('aria-valuetext', `${Math.round(initialWidth)} pixels wide`);
  header.append(resizer);
  if (!storedWidth) window.requestAnimationFrame(() => {
    if (!header.isConnected) return;
    const renderedWidth = Math.max(96, header.getBoundingClientRect().width);
    resizer.setAttribute('aria-valuenow', String(Math.round(renderedWidth)));
    resizer.setAttribute('aria-valuetext', `${Math.round(renderedWidth)} pixels wide`);
  });
}

function createRowAction(
  label: string,
  iconPath: string,
  handler: (button: HTMLButtonElement) => void,
  active = false,
): HTMLButtonElement {
  const button = document.createElement('button');
  button.className = `${ui.rowIconAction}${active ? ' active' : ''}`;
  button.setAttribute('aria-label', label);
  button.title = label;
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 16 16');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', iconPath);
  svg.append(path);
  button.append(svg);
  button.addEventListener('click', event => {
    event.stopPropagation();
    handler(button);
  });
  return button;
}

function selectResultValue(element: HTMLElement, column: string, value: unknown, row: EventRow): void {
  selectedResultValue = { column, value, row };
  document.querySelectorAll('.result-value-selected').forEach(candidate => candidate.classList.remove('result-value-selected'));
  element.classList.add('result-value-selected');
  const shown = displayValue(value);
  $('#result-value-label').textContent = `${column}: ${shown}`;
  $('#result-value-label').setAttribute('title', `${column}: ${shown}`);
  setValueActionsEnabled(true);
  $('#matching-events').classList.toggle('hidden', matchingEventKeys(row) === null);
}

// matchingEventKeys finds the group keys of a summarized row: its scalar
// columns that are fields of the query's source table. Raw events (with
// RawData) and rows without such columns have none. TimeGenerated is left
// out, since summarized times are usually bins.
function matchingEventKeys(row: EventRow): { source: string; keys: [string, unknown][] } | null {
  if (!lastResult || lastResultQuery === null || lastResult.columns.includes('RawData')) return null;
  const source = querySource(lastResultQuery);
  if (!source || !availableTables.has(source)) return null;
  const known = new Set([...commonFields, ...fieldGroups.filter(group => source === 'Events' || group.table === source).flatMap(group => group.fields)]
    .filter(field => field.type !== 'dynamic').map(field => field.path));
  const keys = lastResult.columns.filter(column => column !== 'TimeGenerated' && known.has(column)
    && (row[column] === null || typeof row[column] !== 'object'))
    .map(column => [column, row[column]] as [string, unknown]);
  return keys.length && keys.length < lastResult.columns.length ? { source, keys } : null;
}

// showMatchingEvents adds a query for the selected summarized row's events
// below the current queries and runs it, keeping the summary.
function showMatchingEvents(): void {
  const target = selectedResultValue && matchingEventKeys(selectedResultValue.row);
  if (!target) return;
  const query = matchingEventsQuery(target.source, target.keys);
  const document = editor.state.doc.toString().replace(/\s+$/, '');
  const from = document.length + 2;
  editor.dispatch({
    changes: { from: 0, to: editor.state.doc.length, insert: `${document}\n\n${query}` },
    selection: { anchor: from + query.length },
  });
  mobileWorkspace.show('query');
  void runQuery();
}

// The value toolbar stays in place while results are shown, so selecting a
// value never shifts the table under the pointer (which broke double-click
// pivots); its actions are disabled until a value is selected.
const valueActionButtons = ['#filter-result-value', '#exclude-result-value', '#copy-result-value', '#copy-result-row'];
function setValueActionsEnabled(enabled: boolean): void {
  valueActionButtons.forEach(selector => { $<HTMLButtonElement>(selector).disabled = !enabled; });
}

function clearSelectedResultValue(): void {
  selectedResultValue = null;
  $('#matching-events').classList.add('hidden');
  $('#result-value-label').textContent = 'Select a value to filter, exclude or copy it';
  $('#result-value-label').removeAttribute('title');
  setValueActionsEnabled(false);
  document.querySelectorAll('.result-value-selected').forEach(candidate => candidate.classList.remove('result-value-selected'));
}

function focusResultCell(row: number, column: number): void {
  if (column === -1) {
    focusResultRowAction(row);
    return;
  }
  const cell = document.querySelector<HTMLTableCellElement>(`.result-navigation-cell[data-result-row="${row}"][data-result-column-index="${column}"]`);
  if (!cell) return;
  const target = cell.querySelector<HTMLButtonElement>('button') ?? cell;
  target.tabIndex = 0;
  target.focus();
}

function focusResultRowAction(row: number): void {
  const action = document.querySelector<HTMLButtonElement>(`.result-row-action[data-result-row="${row}"]`);
  if (!action) return;
  action.tabIndex = 0;
  action.focus();
}

function renderMobileResult(row: EventRow, rowKey: string, columns: string[]): HTMLElement {
  const card = document.createElement('article');
  card.className = 'mobile-result-card';
  const open = document.createElement('button');
  open.className = 'mobile-result-card-main';
  open.setAttribute('aria-label', `Open ${resultIdentity(row)} event details`);
  const title = document.createElement('strong');
  title.textContent = resultIdentity(row);
  open.append(title);
  const contextValue = resultContext(row);
  if (contextValue) {
    const context = document.createElement('span');
    context.textContent = contextValue;
    open.append(context);
  }
  const timeValue = resultTime(row, timeZone);
  if (timeValue) {
    const time = document.createElement('time');
    time.textContent = timeValue;
    time.dateTime = String(row.TimeGenerated);
    open.append(time);
  }
  const standardColumns = new Set(['TimeGenerated', 'Source', 'RawData']);
  let detailList: HTMLDListElement | undefined;
  const details = columns.filter(column => !standardColumns.has(column)
    && row[column] !== null && row[column] !== undefined && typeof row[column] !== 'object').slice(0, 3);
  if (details.length) {
    const list = document.createElement('dl');
    list.className = 'mobile-result-details';
    details.forEach(column => {
      const item = document.createElement('div');
      const term = document.createElement('dt');
      term.textContent = column;
      const value = document.createElement('dd');
      const valueButton = document.createElement('button');
      valueButton.className = 'mobile-result-value';
      valueButton.type = 'button';
      valueButton.textContent = displayValue(row[column]);
      valueButton.title = `Select ${column} value`;
      valueButton.addEventListener('click', () => selectResultValue(valueButton, column, row[column], row));
      value.append(valueButton);
      item.append(term, value);
      list.append(item);
    });
    detailList = list;
  }
  open.addEventListener('click', () => showRaw(row));
  const actions = document.createElement('div');
  actions.className = 'mobile-result-card-actions';
  const pivotColumn = columns.find(column => !['TimeGenerated', 'RawData'].includes(column)
    && row[column] !== null && row[column] !== undefined && typeof row[column] !== 'object');
  if (pivotColumn) {
    const filter = document.createElement('button');
    filter.className = 'mobile-pivot-action';
    filter.type = 'button';
    filter.textContent = `Filter ${pivotColumn}`;
    filter.setAttribute('aria-label', `Filter to ${pivotColumn} ${resultValue(row[pivotColumn])}`);
    filter.addEventListener('click', () => pivotOnValue(pivotColumn, row[pivotColumn], false));
    const exclude = document.createElement('button');
    exclude.className = 'mobile-pivot-action';
    exclude.type = 'button';
    exclude.textContent = `Exclude ${pivotColumn}`;
    exclude.setAttribute('aria-label', `Exclude ${pivotColumn} ${resultValue(row[pivotColumn])}`);
    exclude.addEventListener('click', () => pivotOnValue(pivotColumn, row[pivotColumn], true));
    actions.append(filter, exclude);
  }
  card.append(open);
  if (detailList) card.append(detailList);
  card.append(actions);
  return card;
}

const mobileLayout = window.matchMedia('(max-width: 600px)');
mobileLayout.addEventListener('change', () => {
  if (lastResult) renderResults(lastResult, false);
});

function renderResults(result: QueryResult, resetSort = true): void {
  lastResult = result;
  // Only the layout on screen is built: rendering both the table and the
  // mobile cards doubled the DOM and slowed sorting.
  const mobile = mobileLayout.matches;
  clearSelectedResultValue();
  if (resetSort) resultSort = { column: null, direction: 'asc' };
  const head = $('#result-head');
  const body = $('#result-body');
  const mobileList = $('#mobile-result-list');
  let firstFocusableValue = true;
  head.replaceChildren();
  body.replaceChildren();
  mobileList.replaceChildren();
  const headerRow = document.createElement('tr');
  const actionHeader = document.createElement('th');
  actionHeader.className = 'row-action';
  actionHeader.scope = 'col';
  actionHeader.setAttribute('aria-label', 'Row actions');
  headerRow.append(actionHeader);
  result.columns.forEach(column => {
    const th = document.createElement('th');
    th.scope = 'col';
    const sort = document.createElement('button');
    sort.className = ui.columnSort;
    sort.dataset.column = column;
    sort.textContent = column;
    sort.addEventListener('click', () => sortResults(column));
    if (resultSort.column === column) {
      th.setAttribute('aria-sort', resultSort.direction === 'asc' ? 'ascending' : 'descending');
      const indicator = document.createElement('span');
      indicator.className = 'sort-indicator';
      indicator.setAttribute('aria-hidden', 'true');
      indicator.textContent = resultSort.direction === 'asc' ? '▲' : '▼';
      sort.append(indicator);
    } else {
      th.setAttribute('aria-sort', 'none');
    }
    th.append(sort);
    addColumnResizer(th, column);
    headerRow.append(th);
  });
  head.append(headerRow);
  sortedResultRows(result).forEach((row, rowIndex) => {
    if (mobile) {
      mobileList.append(renderMobileResult(row, resultRowKey(result, row), result.columns));
      return;
    }
    const tr = document.createElement('tr');
    tr.style.setProperty('--row', String(Math.min(rowIndex, 16)));
    const rowKey = resultRowKey(result, row);
    tr.classList.toggle('selected', rowKey === selectedResultKey);
    const selectRow = () => {
      selectedResultKey = rowKey;
      body.querySelectorAll('tr').forEach(candidate => {
        const selected = candidate === tr;
        candidate.classList.toggle('selected', selected);
      });
    };
    tr.addEventListener('click', selectRow);
    const action = document.createElement('td');
    action.className = 'row-action';
    const view = createRowAction(`View event details for row ${rowIndex + 1}`, 'M2.5 3.5h11v9h-11zM5 6h6M5 8.5h6M5 11h3', () => {
      clearSelectedResultValue();
      showRaw(row);
    });
    view.classList.add('result-row-action');
    view.dataset.resultRow = String(rowIndex);
    view.tabIndex = rowIndex === 0 ? 0 : -1;
    view.addEventListener('focus', () => {
      document.querySelectorAll<HTMLButtonElement>('.result-row-action').forEach(candidate => {
        candidate.tabIndex = candidate === view ? 0 : -1;
      });
      clearSelectedResultValue();
      selectRow();
    });
    view.addEventListener('keydown', event => {
      if (event.key === 'ArrowRight') {
        event.preventDefault();
        focusResultCell(rowIndex, 0);
        return;
      }
      const direction = event.key === 'ArrowDown' ? 1 : event.key === 'ArrowUp' ? -1 : 0;
      if (!direction && event.key !== 'Home' && event.key !== 'End') return;
      event.preventDefault();
      const nextRow = event.key === 'Home' ? 0 : event.key === 'End' ? result.rows.length - 1 : rowIndex + direction;
      focusResultRowAction(nextRow);
    });
    action.append(view);
    tr.append(action);
    result.columns.forEach((column, columnIndex) => {
      const td = document.createElement('td');
      const value = row[column];
      if (value !== null && typeof value === 'object') {
        td.className = 'raw';
        const dynamic = document.createElement('button');
        dynamic.className = ui.rawValue;
        dynamic.type = 'button';
        // A one-line preview reads the value without opening it.
        dynamic.textContent = jsonPreview(value);
        dynamic.title = `Open ${column} JSON`;
        dynamic.setAttribute('aria-label', `Open ${column} JSON`);
        dynamic.tabIndex = firstFocusableValue ? 0 : -1;
        firstFocusableValue = false;
        dynamic.addEventListener('focus', () => {
          clearSelectedResultValue();
        });
        dynamic.addEventListener('click', event => {
          event.stopPropagation();
          clearSelectedResultValue();
          selectRow();
          showRaw(value, column);
        });
        td.append(dynamic);
      } else {
        if (value === null || value === undefined) td.className = 'nil';
        else if (typeof value === 'number') td.className = 'num';
        else if (column === 'TimeGenerated' || isDatetimeText(value)) td.className = 'time';
        td.textContent = value === null || value === undefined ? '—' : isDatetimeText(value) ? formatDatetime(value, timeZone) : String(value);
        td.title = value === null || value === undefined ? 'null' : String(value);
        td.classList.add('result-value-cell');
        td.tabIndex = firstFocusableValue ? 0 : -1;
        firstFocusableValue = false;
        td.setAttribute('aria-label', `${column}: ${displayValue(value)}. Press Enter to filter or Shift+Enter to exclude.`);
        td.addEventListener('focus', () => selectResultValue(td, column, value, row));
        td.addEventListener('click', () => selectResultValue(td, column, value, row));
        td.addEventListener('keydown', event => {
          if (event.key === 'Enter') {
            event.preventDefault();
            pivotOnValue(column, value, event.shiftKey);
            return;
          }
        });
        td.addEventListener('dblclick', event => {
          event.preventDefault();
          pivotOnValue(column, value, event.altKey);
        });
      }
      td.classList.add('result-navigation-cell');
      td.dataset.resultRow = String(rowIndex);
      td.dataset.resultColumnIndex = String(columnIndex);
      td.addEventListener('focusin', () => {
        document.querySelectorAll<HTMLTableCellElement>('.result-navigation-cell').forEach(candidate => {
          const target = candidate.querySelector<HTMLButtonElement>('button') ?? candidate;
          target.tabIndex = candidate === td ? 0 : -1;
        });
      });
      td.addEventListener('keydown', event => {
        const rowDirection = event.key === 'ArrowDown' ? 1 : event.key === 'ArrowUp' ? -1 : 0;
        const columnDirection = event.key === 'ArrowRight' ? 1 : event.key === 'ArrowLeft' ? -1 : 0;
        if (!rowDirection && !columnDirection && event.key !== 'Home' && event.key !== 'End') return;
        event.preventDefault();
        const nextRow = event.key === 'Home' ? 0 : event.key === 'End' ? result.rows.length - 1 : rowIndex + rowDirection;
        focusResultCell(nextRow, columnIndex + columnDirection);
      });
      tr.append(td);
    });
    body.append(tr);
  });
  const emptyState = $('#empty-results');
  emptyState.classList.toggle('hidden', result.rows.length > 0);
  $('#empty-results-title').textContent = result.rows.length ? '' : 'No events matched this query';
  $('#empty-results-detail').textContent = result.rows.length
    ? ''
    : 'Remove a filter or widen the time range, then run the query again.';
  const emptyAction = $<HTMLButtonElement>('#empty-results-action');
  emptyAction.textContent = 'Edit query';
  emptyAction.dataset.action = 'edit';
  $('#table-wrap').classList.toggle('hidden', result.rows.length === 0);
  $('#result-value-actions').classList.toggle('hidden', result.rows.length === 0);
  mobileList.classList.toggle('hidden', result.rows.length === 0);
  $('#mobile-result-count').textContent = result.rowCount.toLocaleString();
  renderTruncation(result);
  renderResultTimeRange();
  timeline.render(result.rows);
  renderResultChart(result);
}

// ---------- Charts ----------

let chartModel: ChartModel | null = null;
let chartUnsupported = '';
/** Rendered results open on their chart; the table stays one tab away. */
let resultView: 'chart' | 'table' = 'chart';
let chartedResult: QueryResult | null = null;

function renderResultChart(result: QueryResult): void {
  if (result !== chartedResult) {
    chartedResult = result;
    resultView = 'chart';
    chartModel = null;
    chartUnsupported = '';
    if (result.visualization) {
      const build = buildChart(result.columns, result.rows, result.visualization);
      if ('model' in build) chartModel = build.model;
      else chartUnsupported = build.unsupported;
    }
  }
  const tabs = $('#result-view-tabs');
  const chart = $('#result-chart');
  tabs.classList.toggle('hidden', !chartModel);
  const showChart = Boolean(chartModel) && resultView === 'chart';
  renderTabSelection(showChart ? 'chart' : 'table', [
    { name: 'chart', tab: $<HTMLButtonElement>('#result-view-chart'), panel: chart },
    { name: 'table', tab: $<HTMLButtonElement>('#result-view-table'), panel: $('#results-content') },
  ]);
  if (!chartModel) {
    chart.classList.add('hidden');
    $('#results-content').classList.remove('hidden');
    chart.replaceChildren();
    return;
  }
  if (showChart) renderChart(chart, chartModel, { timeZone });
}

function setResultView(view: 'chart' | 'table'): void {
  resultView = view;
  if (lastResult) renderResultChart(lastResult);
}

// renderResultTimeRange reminds the player that a picked range hid events.
function renderResultTimeRange(): void {
  const notice = $('#results-time-range');
  const range = lastResult ? lastResultTimeRange : null;
  notice.textContent = range ? `Time range: ${timeRangeDescription(range, timeZone)}. Events outside it were not searched.` : '';
  notice.classList.toggle('hidden', !range);
}

// renderTruncation says when the rows shown are only part of the result.
function renderTruncation(result: QueryResult): void {
  const notice = $('#results-truncated');
  const shown = formatCount(result.rowCount, 'row');
  const message = result.truncated === 'rows'
    ? `Showing the first ${shown}; the query returned more. Add filters, summarize or take to see the rest.`
    : result.truncated === 'size'
      ? `Showing the first ${shown}; the rest exceed the size the server sends. Project fewer columns or add filters.`
      : '';
  notice.textContent = message;
  notice.classList.toggle('hidden', !message);
}

// resultQueryBlock locates the query that produced the current results, so
// pivots refine it even when the editor holds several queries.
function resultQueryBlock(): QueryBlock {
  const document = editor.state.doc.toString();
  const current = queryEditor.currentQuery();
  if (lastResultQuery === null || current.text === lastResultQuery) return current;
  const from = document.indexOf(lastResultQuery);
  if (from < 0) return current;
  return { text: lastResultQuery, from, to: from + lastResultQuery.length, line: 1, column: 1 };
}

// replaceQueryText replaces part of the editor and leaves the cursor at the
// end of the new text, inside the query it changed.
function replaceQueryText(block: QueryBlock, text: string): void {
  editor.dispatch({
    changes: { from: block.from, to: block.to, insert: text },
    selection: { anchor: block.from + text.length },
  });
  queryEditor.clearDiagnostics();
  syncActiveTable();
  editor.focus();
}

function addTimelineFilter(start: Date, end: Date): void {
  const block = resultQueryBlock();
  replaceQueryText(block, addTimeRangeFilter(block.text, start, end));
  mobileWorkspace.show('query');
  showToast('Time filter added to the query', {
    label: 'Run query',
    handler: () => void runQuery(),
  });
}

// pivotOnValue adds a filter to the query that produced the results, or,
// for filters chosen outside the results, to the query at the cursor.
function pivotOnValue(column: string, value: unknown, negate: boolean, target: 'results' | 'cursor' = 'results'): void {
  const previous = editor.state.doc.toString();
  if (window.matchMedia('(max-width: 900px)').matches) mobileWorkspace.show('query');
  const block = target === 'results' ? resultQueryBlock() : queryEditor.currentQuery();
  replaceQueryText(block, addValueFilter(block.text, column, value, negate));
  const filtered = editor.state.doc.toString();
  showToast(`${negate ? 'Excluded' : 'Included'} ${column}: ${String(value).slice(0, 40)}`, {
    label: 'Undo',
    handler: () => {
      if (editor.state.doc.toString() !== filtered) {
        showToast('Your newer edits were kept. Use Undo in the editor to step back.');
        mobileWorkspace.show('query');
        editor.focus();
        return;
      }
      replaceQuery(previous);
    },
  });
}

async function copySelectedResultRow(): Promise<void> {
  if (!selectedResultValue) return;
  try {
    await navigator.clipboard.writeText(JSON.stringify(selectedResultValue.row, null, 2));
    showToast('Copied the row as JSON');
  } catch {
    showToast('Could not copy the row. Open its details and copy the JSON there.');
  }
}

async function copySelectedResultValue(): Promise<void> {
  if (!selectedResultValue) return;
  try {
    const value = selectedResultValue.value;
    await navigator.clipboard.writeText(value === null || value === undefined ? 'null' : String(value));
    showToast(`Copied ${selectedResultValue.column} value`);
  } catch {
    showToast('Could not copy the value. Select it and copy it manually.');
  }
}

function queryLabel(query: string): string {
  const line = query.split('\n').map(value => value.trim()).find(Boolean) || 'Query';
  return line.length > 42 ? `${line.slice(0, 39)}...` : line;
}

// formatEditorQueries formats every query in the editor as one undoable change.
function formatEditorQueries(): void {
  const document = editor.state.doc.toString();
  const formatted = formatQuery(document);
  if (formatted === document.trim() || !formatted) return;
  const cursor = editor.state.selection.main.head;
  editor.dispatch({
    changes: { from: 0, to: editor.state.doc.length, insert: formatted },
    selection: { anchor: Math.min(cursor, formatted.length) },
  });
}

function syncActiveTable() {
  const source = querySource(queryEditor.currentQuery().text);
  if (!source || source === activeTable || !availableTables.has(source)) return;
  activeTable = source;
  renderDataSources();
  renderFields($<HTMLInputElement>('#field-search').value);
}

function recordQuery(query: string): void {
  const normalized = query.trim();
  if (!normalized) return;
  queryHistory = [
    { query: normalized, runAt: new Date().toISOString() },
    ...queryHistory.filter(item => item.query !== normalized),
  ].slice(0, maxQueryHistory);
  writeStored(storageKeys.history, queryHistory);
  renderQueryLibrary();
}

function saveCurrentQuery() {
  const query = editor.state.doc.toString().trim();
  if (!query) {
    showToast('Enter a query before saving a hunt.');
    editor.focus();
    return;
  }
  renamingHuntId = null;
  $('#save-query-title').textContent = 'Save hunt';
  $('#save-query-submit').textContent = 'Save hunt';
  $<HTMLInputElement>('#save-query-name').value = queryLabel(query);
  $<HTMLDialogElement>('#save-query-dialog').showModal();
  $<HTMLInputElement>('#save-query-name').select();
}

function saveNamedQuery(name: string): void {
  const query = editor.state.doc.toString().trim();
  if (!query || !name.trim()) return;
  savedQueries = [{
    id: crypto.randomUUID?.() || `${Date.now()}-${Math.random()}`,
    name: name.trim(),
    query,
    savedAt: new Date().toISOString(),
  }, ...savedQueries];
  const persisted = writeStored(storageKeys.saved, savedQueries);
  renderQueryLibrary();
  if (persisted) showToast('Hunt saved to this browser');
}

async function shareCurrentQuery() {
  const url = new URL(window.location.href);
  url.searchParams.set('q', editor.state.doc.toString());
  const range = timeRangeRequest(queryTimeRange);
  if (range) {
    url.searchParams.set('from', range.start);
    url.searchParams.set('to', range.end);
  } else {
    url.searchParams.delete('from');
    url.searchParams.delete('to');
  }
  if (url.toString().length > 7000) {
    showToast('This query is too long for a share link.');
    return;
  }
  window.history.replaceState(null, '', url);
  try {
    await navigator.clipboard.writeText(url.toString());
    showToast('Share link copied to the clipboard');
  } catch {
    showToast('Share link added to the address bar. Copy it from there.');
  }
}

function createQueryListItem(item: SavedQuery | QueryHistoryItem): HTMLElement {
  const saved = 'id' in item;
  const container = document.createElement('div');
  container.className = ui.compactRow;
  const open = document.createElement('button');
  open.className = ui.compactMain;
  const title = document.createElement('strong');
  title.textContent = saved ? item.name : new Date(item.runAt).toLocaleString();
  const detail = document.createElement('code');
  detail.className = 'query-preview';
  detail.textContent = item.query;
  open.append(title, detail);
  open.addEventListener('click', () => {
    replaceQuery(item.query);
    mobileWorkspace.show('query');
  });
  container.append(open);
  if (saved) {
    const rename = document.createElement('button');
    rename.className = ui.compactAction;
    rename.textContent = 'Rename';
    rename.setAttribute('aria-label', `Rename ${item.name}`);
    rename.addEventListener('click', () => {
      renamingHuntId = item.id;
      $('#save-query-title').textContent = 'Rename hunt';
      $('#save-query-submit').textContent = 'Rename hunt';
      $<HTMLInputElement>('#save-query-name').value = item.name;
      $<HTMLDialogElement>('#save-query-dialog').showModal();
      $<HTMLInputElement>('#save-query-name').select();
    });
    container.append(rename);
    const remove = document.createElement('button');
    remove.className = ui.compactAction;
    remove.textContent = 'Remove';
    remove.addEventListener('click', () => {
      const previous = [...savedQueries];
      savedQueries = savedQueries.filter(query => query.id !== item.id);
      const persisted = writeStored(storageKeys.saved, savedQueries);
      renderQueryLibrary();
      if (persisted) {
        showToast('Saved hunt removed', { label: 'Undo', handler: () => {
          savedQueries = previous;
          writeStored(storageKeys.saved, savedQueries);
          renderQueryLibrary();
        } });
      }
    });
    container.append(remove);
  } else {
    container.classList.add('history-row');
  }
  return container;
}

function renderQueryLibrary() {
  const savedList = $('#saved-query-list');
  const historyList = $('#query-history');
  savedList.replaceChildren();
  historyList.replaceChildren();
  $('#saved-count').textContent = String(savedQueries.length);
  $('#history-count').textContent = String(queryHistory.length);
  const showingHistory = queryLibraryView === 'history';
  renderTabSelection(queryLibraryView, [
    { name: 'saved', tab: $('#saved-view'), panel: savedList },
    { name: 'history', tab: $('#history-view'), panel: historyList },
  ]);
  $('#clear-history').classList.toggle('hidden', !showingHistory || queryHistory.length === 0);
  if (!savedQueries.length) savedList.append(createHuntEmpty(
    'No saved hunts yet',
    'Save a useful query to keep a proven investigation path in this browser.',
    'Save current query',
    saveCurrentQuery,
  ));
  if (!queryHistory.length) historyList.append(createHuntEmpty(
    'No recent hunts yet',
    'Queries appear here after they run, so you can retrace an investigation quickly.',
    'Run current query',
    () => void runQuery(),
  ));
  savedQueries.forEach(item => savedList.append(createQueryListItem(item)));
  queryHistory.forEach(item => historyList.append(createQueryListItem(item)));
}

function parseHuntExport(value: unknown): SavedQuery[] {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('invalid export');
  const record = value as Record<string, unknown>;
  if (record.format !== 'striem-hunts' || !Array.isArray(record.saved)) throw new Error('invalid export');
  return record.saved.filter((item): item is SavedQuery => Boolean(item) && typeof item === 'object'
    && typeof (item as SavedQuery).name === 'string' && typeof (item as SavedQuery).query === 'string'
    && (item as SavedQuery).name.trim() !== '' && (item as SavedQuery).query.trim() !== ''
    && (item as SavedQuery).name.length <= 80 && (item as SavedQuery).query.length <= 32 << 10)
    .slice(0, 500)
    .map(item => ({ id: '', name: item.name.trim(), query: item.query, savedAt: typeof item.savedAt === 'string' ? item.savedAt : new Date().toISOString() }));
}

function createHuntEmpty(title: string, detail: string, action: string, handler: () => void): HTMLElement {
  const empty = document.createElement('div');
  empty.className = 'hunt-empty';
  const heading = document.createElement('strong');
  heading.textContent = title;
  const copy = document.createElement('p');
  copy.textContent = detail;
  const button = document.createElement('button');
  button.className = 'secondary';
  button.type = 'button';
  button.textContent = action;
  button.addEventListener('click', handler);
  empty.append(heading, copy, button);
  return empty;
}

function replaceQuery(query: string): void {
  editor.dispatch({
    changes: { from: 0, to: editor.state.doc.length, insert: query },
    selection: { anchor: query.length },
  });
  queryEditor.clearDiagnostics();
  const source = querySource(query);
  if (source && availableTables.has(source)) {
    activeTable = source;
    renderDataSources();
    renderFields($<HTMLInputElement>('#field-search').value);
  }
  editor.focus();
}

function insertField(path: string): void {
  const selection = editor.state.selection.main;
  const previous = selection.from > 0 ? editor.state.doc.sliceString(selection.from - 1, selection.from) : '';
  const prefix = previous && !/\s/.test(previous) ? ' ' : '';
  editor.dispatch({
    changes: { from: selection.from, to: selection.to, insert: prefix + path },
    selection: { anchor: selection.from + prefix.length + path.length },
  });
  editor.focus();
}

function renderSidePanelView() {
  const views = ['fields', 'questions', 'hunts'] as const;
  renderTabSelection(sidePanelView, views.map(name => ({
    name,
    tab: $<HTMLButtonElement>(`[data-side-view="${name}"]`),
    panel: $(`#${name}-pane`),
  })));
}

function setQuestionUIVisibility(visible: boolean): void {
  $('#active-task-bar').classList.toggle('hidden', !visible);
  $('#questions-tab').classList.toggle('hidden', !visible);
  $('.side-tabs').classList.toggle('without-questions', !visible);
  if (!visible && sidePanelView === 'questions') sidePanelView = 'fields';
  renderSidePanelView();
}

function showInvestigationPanel(view: 'questions' | 'hunts'): void {
  if (view === 'questions' && !challengeState.totalQuestions) return;
  sidePanelView = view;
  renderSidePanelView();
  mobileWorkspace.show('investigate');
  window.requestAnimationFrame(() => {
    $<HTMLButtonElement>(`[data-side-view="${view}"]`).focus();
  });
}

// startOnLargestTable points the untouched starting query at the largest
// table: the Events union spreads every table's columns, mostly empty.
function startOnLargestTable(): void {
  if (sharedQuery || editor.state.doc.toString() !== defaultQuery) return;
  const largest = dataSources.filter(source => source.name !== 'Events')
    .sort((left, right) => (right.eventCount ?? 0) - (left.eventCount ?? 0))[0];
  if (!largest) return;
  const query = replaceQuerySource(defaultQuery, largest.name);
  editor.dispatch({ changes: { from: 0, to: editor.state.doc.length, insert: query } });
  activeTable = largest.name;
}

function renderDataSources(): void {
  if (!fieldsReady) return;
  const list = $('#source-list');
  list.replaceChildren();
  $('#source-count').textContent = String(dataSources.length);
  if (!dataSources.length) {
    const empty = document.createElement('span');
    empty.className = ui.muted;
    empty.textContent = 'No data sources are configured for this workspace.';
    list.append(empty);
    return;
  }
  dataSources.forEach(source => {
    const button = document.createElement('button');
    button.className = 'source-row';
    button.type = 'button';
    button.title = `Use ${source.name} in the current query`;
    button.classList.toggle('selected', source.name === activeTable);
    button.setAttribute('aria-current', source.name === activeTable ? 'true' : 'false');
    const details = document.createElement('span');
    details.className = 'source-details';
    const name = document.createElement('strong');
    name.textContent = source.name;
    const description = document.createElement('small');
    description.textContent = source.description || 'Configured data source';
    details.append(name, description);
    const state = document.createElement('span');
    state.className = 'source-state';
    state.textContent = source.name === activeTable ? 'Active' : 'Use';
    button.append(details, state);
    button.addEventListener('click', () => {
      const block = queryEditor.currentQuery();
      if (block.text.trim()) replaceQueryText(block, replaceQuerySource(block.text, source.name));
      else replaceQuery(replaceQuerySource(editor.state.doc.toString(), source.name));
    });
    list.append(button);
  });
}

function setActiveQuestion(questionId: string): void {
  if (!challengeState.questions.some(question => question.id === questionId)) return;
  activeQuestionId = questionId;
  renderActiveTask();
  renderQuestions();
}

function updateActiveTaskCooldown(question: InvestigationQuestion): void {
  const deadline = questionCooldowns.get(question.id) || 0;
  const remaining = deadline - Date.now();
  const input = $<HTMLInputElement>('#active-task-answer');
  const submit = $<HTMLButtonElement>('#active-task-submit');
  const status = $('#active-task-cooldown');
  if (remaining <= 0) {
    questionCooldowns.delete(question.id);
    status.classList.add('hidden');
    status.textContent = '';
    input.disabled = questionSubmitting;
    submit.disabled = questionSubmitting;
    return;
  }
  const seconds = Math.max(1, Math.ceil(remaining / 1000));
  status.textContent = `You can answer again in ${seconds} second${seconds === 1 ? '' : 's'}.`;
  status.classList.remove('hidden');
  input.disabled = questionSubmitting;
  submit.disabled = true;
}

// syncPromptToggle offers the full task text when narrow screens clamp it.
function syncPromptToggle(): void {
  const prompt = $('#active-task-prompt');
  const toggle = $<HTMLButtonElement>('#active-task-prompt-toggle');
  const expanded = prompt.classList.contains('expanded');
  const clamped = prompt.scrollHeight > prompt.clientHeight + 1;
  toggle.classList.toggle('hidden', !expanded && !clamped);
  toggle.textContent = expanded ? 'Show less' : 'Show full task';
  toggle.setAttribute('aria-expanded', String(expanded));
}

function renderActiveTask(): void {
  questionCooldownTimers.forEach(timer => window.clearInterval(timer));
  questionCooldownTimers.clear();
  const bar = $('#active-task-bar');
  const progress = $('#active-task-progress');
  const title = $('#active-task-title');
  const prompt = $('#active-task-prompt');
  const form = $('#active-task-form');
  const input = $<HTMLInputElement>('#active-task-answer');
  const submit = $<HTMLButtonElement>('#active-task-submit');
  const resolution = $('#active-task-resolution');
  const answerValue = $<HTMLOutputElement>('#active-task-answer-value');
  const next = $<HTMLButtonElement>('#active-task-next');
  const feedback = $('#active-task-feedback');
  bar.setAttribute('aria-busy', String(!questionsLoaded));
  form.classList.add('hidden');
  resolution.classList.add('hidden');
  feedback.classList.add('hidden');
  $('#active-task-cooldown').classList.add('hidden');

  if (!questionsLoaded) return;
  setQuestionUIVisibility(challengeState.totalQuestions > 0);
  if (!challengeState.totalQuestions) {
    return;
  }

  if (!activeQuestionId || !challengeState.questions.some(question => question.id === activeQuestionId)) {
    activeQuestionId = challengeState.questions.find(question => !question.solved)?.id
      || challengeState.questions[0]?.id
      || null;
  }
  const question = activeQuestion();
  if (!question) return;
  const questionIndex = challengeState.questions.findIndex(candidate => candidate.id === question.id);
  progress.textContent = challengeState.completed
    ? `All ${challengeState.totalQuestions} tasks solved`
    : `Task ${questionIndex + 1} of ${challengeState.totalQuestions} · ${challengeState.solvedQuestions} solved`;
  title.textContent = challengeState.completed ? 'Challenge complete' : question.title;
  prompt.textContent = challengeState.completed
    ? 'Every task is solved. Copy the flag and submit it to the CTF platform.'
    : question.prompt;
  syncPromptToggle();
  if (!lastResult && queryOutcome !== 'failed') {
    $('#empty-results-title').textContent = challengeState.completed ? 'Run a query' : `Run a query for “${question.title}”`;
    $('#empty-results-detail').textContent = 'Start with the prepared query, then use Fields to add the evidence you need. Press Shift+Enter to run.';
    const emptyAction = $<HTMLButtonElement>('#empty-results-action');
    emptyAction.textContent = 'Run current query';
    emptyAction.dataset.action = 'run';
  }

  if (challengeState.completed && challengeState.flag) {
    answerValue.textContent = challengeState.flag;
    answerValue.setAttribute('aria-label', `Unlocked flag: ${challengeState.flag}`);
    answerValue.setAttribute('title', challengeState.flag);
    next.textContent = 'Copy flag';
    next.dataset.action = 'copy-flag';
    resolution.classList.remove('hidden');
    return;
  }

  if (question.solved && question.answer) {
    answerValue.textContent = question.answer;
    answerValue.setAttribute('aria-label', `Correct answer: ${question.answer}`);
    answerValue.removeAttribute('title');
    const nextQuestion = challengeState.questions.find(candidate => !candidate.solved);
    next.textContent = nextQuestion ? 'Next task' : 'View tasks';
    next.dataset.action = nextQuestion ? 'next-task' : 'all-tasks';
    next.dataset.questionId = nextQuestion?.id || '';
    resolution.classList.remove('hidden');
    return;
  }

  input.value = questionDrafts.get(question.id) || '';
  input.setAttribute('aria-label', `Answer for ${question.title}`);
  input.dataset.questionId = question.id;
  submit.textContent = questionSubmitting ? 'Checking answer' : 'Check answer';
  form.classList.remove('hidden');
  const feedbackMessage = questionFeedback.get(question.id);
  if (feedbackMessage) {
    feedback.textContent = feedbackMessage;
    feedback.classList.remove('hidden');
  }
  updateActiveTaskCooldown(question);
  const deadline = questionCooldowns.get(question.id) || 0;
  if (deadline > Date.now()) {
    const timer = window.setInterval(() => {
      if (!form.isConnected || activeQuestionId !== question.id) {
        window.clearInterval(timer);
        questionCooldownTimers.delete(question.id);
        return;
      }
      updateActiveTaskCooldown(question);
      if ((questionCooldowns.get(question.id) || 0) <= Date.now()) {
        window.clearInterval(timer);
        questionCooldownTimers.delete(question.id);
      }
    }, 250);
    questionCooldownTimers.set(question.id, timer);
  }
}

async function submitActiveQuestion(): Promise<void> {
  const question = activeQuestion();
  const input = $<HTMLInputElement>('#active-task-answer');
  if (!question || questionSubmitting) return;
  const answer = input.value.trim();
  if (!answer) return;
  let correct = false;
  let advancedToNextQuestion = false;
  questionSubmitting = true;
  questionRequestGeneration++;
  questionController?.abort();
  questionDrafts.set(question.id, input.value);
  persistQuestionDrafts();
  renderActiveTask();
  const focusAfterSubmit = document.activeElement;
  const controller = new AbortController();
  const timeout = window.setTimeout(() => controller.abort(), 10000);
  try {
    const rawResult = await request<unknown>(`/api/questions/${encodeURIComponent(question.id)}/answer`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ answer }),
      signal: controller.signal,
    });
    if (controller.signal.aborted) throw new DOMException('Answer request timed out', 'AbortError');
    const result = parseAnswerResponse(rawResult);
    questionRequestGeneration++;
    challengeState = result.state;
    correct = result.correct;
    if (!correct && result.alreadySolved) {
      // A teammate solved this task; the submitted answer did not match.
      questionFeedback.delete(question.id);
      questionDrafts.delete(question.id);
      persistQuestionDrafts();
      showToast('This task is already solved');
    } else if (correct) {
      questionFeedback.delete(question.id);
      questionDrafts.delete(question.id);
      persistQuestionDrafts();
      questionCooldowns.delete(question.id);
      const nextQuestionId = challengeState.completed ? null : nextUnsolvedQuestionId(question.id);
      if (nextQuestionId && activeQuestionId === question.id) {
        activeQuestionId = nextQuestionId;
        advancedToNextQuestion = true;
      }
      const message = result.alreadySolved
        ? 'Answer saved'
        : challengeState.completed ? 'Challenge complete. Flag unlocked.' : 'Task solved';
      showToast(message);
    } else {
      questionFeedback.set(question.id, 'That answer does not match. Check the requested format and your evidence, then try again.');
      // The wrong answer started a cooldown; show it now rather than after
      // a second answer is refused.
      if (result.retryAfterMs) questionCooldowns.set(question.id, Date.now() + result.retryAfterMs);
    }
  } catch (error) {
    questionRequestGeneration++;
    const queryError = asQueryError(error);
    const retry = Number(queryError.retryAfterMs);
    if (retry > 0) questionCooldowns.set(question.id, Date.now() + retry);
    const serverMessage = queryError.error || queryError.message;
    const message = retry > 0
      ? 'Answers to this task are paused for a moment. This answer was not checked; send it again when the timer ends.'
      : controller.signal.aborted || !serverMessage || /invalid server response|failed to fetch/i.test(serverMessage)
        ? 'The answer service did not respond. Your draft is kept; try again.'
        : serverMessage;
    questionFeedback.set(question.id, message);
  } finally {
    window.clearTimeout(timeout);
    const focused = document.activeElement;
    const restoreFocus = (activeQuestionId === question.id || advancedToNextQuestion)
      && (focused === focusAfterSubmit || Boolean(focused?.closest('#active-task-form')));
    questionSubmitting = false;
    renderQuestions();
    renderActiveTask();
    const focusAfterRender = document.activeElement;
    window.requestAnimationFrame(() => {
      if (!restoreFocus || document.activeElement !== focusAfterRender) return;
      if (correct && !advancedToNextQuestion) $<HTMLButtonElement>('#active-task-next').focus();
      else $<HTMLInputElement>('#active-task-answer').focus();
    });
  }
}

function renderQuestions() {
  const list = $('#question-list');
  list.replaceChildren();
  const solved = challengeState.solvedQuestions || 0;
  const total = challengeState.totalQuestions || 0;
  $('#question-tab-count').textContent = `${solved}/${total}`;
  if (!total) {
    const empty = document.createElement('span');
    empty.className = ui.muted;
    empty.textContent = 'No tasks are configured for this challenge.';
    list.append(empty);
    return;
  }

  challengeState.questions.forEach(question => {
    const card = document.createElement('article');
    card.className = ui.questionCard;
    card.classList.toggle('solved', question.solved);
    card.classList.toggle('active', question.id === activeQuestionId);
    const select = document.createElement('button');
    select.className = 'question-select';
    select.type = 'button';
    select.setAttribute('aria-current', question.id === activeQuestionId ? 'true' : 'false');
    const heading = document.createElement('span');
    heading.className = ui.questionHead;
    const title = document.createElement('strong');
    title.textContent = question.title;
    heading.append(title);
    const state = document.createElement('span');
    state.className = 'question-state';
    state.textContent = question.solved ? 'Solved' : question.id === activeQuestionId ? 'Active' : 'Open';
    heading.append(state);
    const prompt = document.createElement('span');
    prompt.className = ui.questionPrompt;
    prompt.textContent = question.prompt;
    select.append(heading, prompt);
    select.addEventListener('click', () => setActiveQuestion(question.id));
    card.append(select);

    if (question.solved && question.answer) {
      const answer = document.createElement('output');
      answer.className = 'question-answer';
      answer.setAttribute('aria-label', 'Correct answer');
      answer.textContent = question.answer;
      card.append(answer);
    }
    list.append(card);
  });
}

function renderLoadFailure(target: HTMLElement, message: string, retry: () => void): void {
  const container = document.createElement('div');
  container.className = 'load-failure';
  const detail = document.createElement('span');
  detail.textContent = message;
  const button = document.createElement('button');
  button.className = 'secondary';
  button.type = 'button';
  button.textContent = 'Try again';
  button.addEventListener('click', retry);
  container.append(detail, button);
  target.replaceChildren(container);
}

function renderActiveTaskFailure(): void {
  setQuestionUIVisibility(true);
  $('#active-task-bar').setAttribute('aria-busy', 'false');
  $('#active-task-progress').textContent = 'Tasks unavailable';
  $('#active-task-title').textContent = 'Could not load investigation tasks';
  $('#active-task-prompt').textContent = 'The query editor is still available. Try loading the tasks again.';
  $('#active-task-form').classList.add('hidden');
  $('#active-task-feedback').classList.add('hidden');
  $('#active-task-answer-value').textContent = '';
  const resolution = $('#active-task-resolution');
  const retry = $<HTMLButtonElement>('#active-task-next');
  retry.textContent = 'Retry tasks';
  retry.dataset.action = 'retry-tasks';
  resolution.classList.remove('hidden');
}

async function loadQuestions(backgroundRefresh = false) {
  if (questionSubmitting) return;
  if (!backgroundRefresh) {
    $('#active-task-bar').setAttribute('aria-busy', 'true');
    $('#active-task-progress').textContent = 'Loading investigation tasks';
    $('#active-task-title').textContent = 'Preparing workspace';
    $('#active-task-prompt').textContent = 'Loading the active task. You can query the prepared telemetry while this completes.';
    $('#active-task-form').classList.add('hidden');
    $('#active-task-resolution').classList.add('hidden');
  }
  const generation = ++questionRequestGeneration;
  questionController?.abort();
  const controller = new AbortController();
  questionController = controller;
  const timeout = window.setTimeout(() => controller.abort(), 10000);
  try {
    const rawState = await request<unknown>('/api/questions', { signal: controller.signal });
    if (generation !== questionRequestGeneration) return;
    if (controller.signal.aborted) throw new DOMException('Task loading timed out', 'AbortError');
    const nextState = parseChallengeState(rawState);
    if (backgroundRefresh && JSON.stringify(nextState) === JSON.stringify(challengeState)) return;
    challengeState = nextState;
    questionsLoaded = true;
    if (!activeQuestionId || !challengeState.questions.some(question => question.id === activeQuestionId)) {
      activeQuestionId = challengeState.questions.find(question => !question.solved)?.id
        || challengeState.questions[0]?.id
        || null;
    }
    renderActiveTask();
    renderQuestions();
  } catch {
    if (generation !== questionRequestGeneration) return;
    if (backgroundRefresh && questionsLoaded) return;
    renderLoadFailure($('#question-list'), 'Could not load tasks.', () => void loadQuestions());
    renderActiveTaskFailure();
  } finally {
    window.clearTimeout(timeout);
    if (questionController === controller) questionController = null;
  }
}

function renderFields(filter = ''): void {
  if (!fieldsReady) return;
  const list = $('#field-list');
  const normalized = filter.trim().toLowerCase();
  list.replaceChildren();
  const selectedGroups = activeTable === 'Events'
    ? fieldGroups
    : fieldGroups.filter(group => group.table === activeTable);
  const groups = [{ table: 'Common', fields: commonFields }, ...selectedGroups]
    .map(group => ({
      ...group,
      fields: group.fields.filter(field => field.path.toLowerCase().includes(normalized)
        || group.table.toLowerCase().includes(normalized)),
    }))
    .filter(group => group.fields.length > 0);
  if (!groups.length) {
    const empty = document.createElement('span');
    empty.className = ui.muted;
    empty.textContent = normalized ? `No fields match “${filter.trim()}”.` : 'No fields are available for this data source.';
    list.append(empty);
    return;
  }
  groups.forEach(group => {
    const heading = document.createElement('div');
    heading.className = ui.fieldGroup;
    heading.textContent = group.table;
    list.append(heading);
    group.fields.forEach(field => {
      const item = document.createElement('div');
      item.className = 'field-item';
      const button = document.createElement('button');
      button.className = ui.fieldRow;
      button.title = `Insert ${field.path}`;
      const path = document.createElement('span');
      path.className = 'field-path';
      path.textContent = field.path;
      const type = document.createElement('span');
      type.className = 'field-type';
      type.textContent = field.type;
      button.append(path, type);
      button.addEventListener('click', () => insertField(field.path));
      item.append(button);
      if (field.type !== 'dynamic' && field.path !== 'TimeGenerated') {
        const top = document.createElement('button');
        top.className = 'field-top-values';
        top.type = 'button';
        top.textContent = 'Top';
        top.setAttribute('aria-label', `Top values of ${field.path}`);
        top.setAttribute('aria-expanded', 'false');
        top.title = `Count the most common values of ${field.path}`;
        top.addEventListener('click', () => void toggleTopValues(item, top, group.table === 'Common' ? activeTable : group.table, field.path));
        item.append(top);
      }
      list.append(item);
    });
  });
}

// toggleTopValues shows a field's ten most common values under it; each
// value adds a filter to the query at the cursor.
async function toggleTopValues(item: HTMLElement, button: HTMLButtonElement, table: string, path: string): Promise<void> {
  const existing = item.querySelector('.field-values');
  if (existing) {
    existing.remove();
    button.setAttribute('aria-expanded', 'false');
    return;
  }
  const panel = document.createElement('div');
  panel.className = 'field-values';
  panel.setAttribute('role', 'status');
  panel.textContent = `Counting ${path} values…`;
  item.append(panel);
  button.setAttribute('aria-expanded', 'true');
  const nested = path.includes('.');
  try {
    const raw = await request<unknown>('/api/query', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ query: topValuesQuery(table, path, nested), timeRange: timeRangeRequest(queryTimeRange) }),
    });
    const result = parseQueryResult(raw);
    const list = document.createElement('ol');
    list.className = 'field-value-list';
    list.setAttribute('aria-label', `Most common values of ${path} in ${table}`);
    result.rows.forEach(row => {
      const entry = document.createElement('li');
      const value = document.createElement('button');
      value.type = 'button';
      value.className = 'field-value';
      const text = row.Value === null || row.Value === undefined || row.Value === '' ? '(empty)' : displayValue(row.Value);
      value.title = `Filter the query to ${path} ${text}`;
      const label = document.createElement('span');
      label.textContent = text;
      const count = document.createElement('span');
      count.className = 'field-value-count';
      count.textContent = resultValue(row.Count);
      value.append(label, count);
      value.addEventListener('click', () => {
        const column = nested ? `tostring(${path})` : path;
        pivotOnValue(column, row.Value, false, 'cursor');
      });
      entry.append(value);
      list.append(entry);
    });
    panel.replaceChildren(result.rows.length ? list : document.createTextNode(`${path} has no values in ${table}.`));
    panel.removeAttribute('role');
  } catch (error) {
    const queryError = asQueryError(error);
    panel.textContent = `Could not count values: ${queryError.error || queryError.message || 'the query service did not respond'}`;
  }
}

async function loadFields() {
  const generation = ++fieldsRequestGeneration;
  fieldsController?.abort();
  const controller = new AbortController();
  fieldsController = controller;
  fieldsReady = false;
  const targets = [$('#source-list'), $('#field-list')];
  targets.forEach(target => {
    target.setAttribute('aria-busy', 'true');
    const loading = document.createElement('span');
    loading.className = ui.muted;
    loading.textContent = target.id === 'source-list' ? 'Loading data sources…' : 'Loading field catalog…';
    target.replaceChildren(loading);
  });
  const timeout = window.setTimeout(() => controller.abort(), 10000);
  try {
    const [rawFields, rawSchema] = await Promise.all([
      request<unknown>('/api/fields', { signal: controller.signal }),
      request<unknown>('/api/schema', { signal: controller.signal }),
    ]);
    if (generation !== fieldsRequestGeneration) return;
    if (controller.signal.aborted) throw new DOMException('Field loading timed out', 'AbortError');
    const result = parseFieldsResponse(rawFields);
    const schema = parseSchemaResponse(rawSchema);
    commonFields = result.common;
    fieldGroups = result.tables;
    dataSources = schema.tables ?? [];
    latestEventTime = schema.timeSpan?.end ?? null;
    const challengeName = schema.challengeName?.trim() || 'Investigation workspace';
    const challengeLabel = $('#challenge-name');
    challengeLabel.textContent = challengeName;
    challengeLabel.setAttribute('title', challengeName);
    document.title = `${challengeName} | Striem`;
    availableTables.clear();
    availableTables.add('Events');
    fieldGroups.forEach(group => availableTables.add(group.table));
    if (!availableTables.has(activeTable)) activeTable = 'Events';
    const source = querySource(queryEditor.currentQuery().text);
    if (source && availableTables.has(source)) activeTable = source;
    fieldCompletions = [
      ...commonFields.map(field => ({ ...field, table: 'Common' })),
      ...fieldGroups.flatMap(group => group.fields.map(field => ({ ...field, table: group.table }))),
    ].map(field => ({
      label: field.path,
      type: field.type === 'dynamic' ? 'property' : 'variable',
      detail: `${field.type} · ${field.table}`,
    }));
    tableCompletions = [
      { label: 'Events', type: 'class' },
      ...fieldGroups.map(group => ({ label: group.table, type: 'class' })),
    ];
    fieldsReady = true;
    startOnLargestTable();
    renderDataSources();
    renderFields($<HTMLInputElement>('#field-search').value);
  } catch {
    if (generation !== fieldsRequestGeneration) return;
    controller.abort();
    renderLoadFailure($('#source-list'), 'Could not load data sources.', () => void loadFields());
    renderLoadFailure($('#field-list'), 'Could not load fields.', () => void loadFields());
  } finally {
    window.clearTimeout(timeout);
    if (generation === fieldsRequestGeneration) {
      fieldsController = null;
      targets.forEach(target => target.setAttribute('aria-busy', 'false'));
    }
  }
}

document.querySelectorAll<HTMLDialogElement>('.form-dialog').forEach(dialog => {
  dialog.querySelectorAll('.dialog-close, .dialog-cancel').forEach(button => {
    button.addEventListener('click', () => dialog.close());
  });
});

$('#save-query-form').addEventListener('submit', event => {
  event.preventDefault();
  const name = $<HTMLInputElement>('#save-query-name').value.trim();
  if (renamingHuntId) {
    if (name) {
      savedQueries = savedQueries.map(query => query.id === renamingHuntId ? { ...query, name } : query);
      if (writeStored(storageKeys.saved, savedQueries)) showToast('Hunt renamed');
      renderQueryLibrary();
    }
    renamingHuntId = null;
  } else {
    saveNamedQuery(name);
  }
  $<HTMLDialogElement>('#save-query-dialog').close();
});

// Hunts export to a JSON file and import from one, so a team can share
// proven queries between browsers.
$('#export-hunts').addEventListener('click', () => {
  const file = new Blob([JSON.stringify({ format: 'striem-hunts', version: 1, saved: savedQueries }, null, 2)], { type: 'application/json' });
  const url = URL.createObjectURL(file);
  const link = document.createElement('a');
  link.href = url;
  link.download = 'striem-hunts.json';
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  showToast(`Exported ${formatCount(savedQueries.length, 'saved hunt')}`);
});
$('#import-hunts').addEventListener('click', () => $<HTMLInputElement>('#import-hunts-file').click());
$<HTMLInputElement>('#import-hunts-file').addEventListener('change', async event => {
  const input = event.currentTarget as HTMLInputElement;
  const file = input.files?.[0];
  input.value = '';
  if (!file) return;
  try {
    if (file.size > 2 << 20) throw new Error('too large');
    const imported = parseHuntExport(JSON.parse(await file.text()));
    const known = new Set(savedQueries.map(query => `${query.name}\u0000${query.query}`));
    const added = imported.filter(query => !known.has(`${query.name}\u0000${query.query}`)).map(query => ({
      ...query, id: crypto.randomUUID?.() || `${Date.now()}-${Math.random()}`,
    }));
    savedQueries = [...added, ...savedQueries];
    if (writeStored(storageKeys.saved, savedQueries)) {
      showToast(added.length ? `Imported ${formatCount(added.length, 'hunt')}` : 'These hunts are already saved');
    }
    queryLibraryView = 'saved';
    renderQueryLibrary();
  } catch {
    showToast('Could not import hunts. Choose a file exported from Striem.');
  }
});

$('#confirm-form').addEventListener('submit', event => {
  event.preventDefault();
  const previous = [...queryHistory];
  queryHistory = [];
  const persisted = writeStored(storageKeys.history, queryHistory);
  renderQueryLibrary();
  $<HTMLDialogElement>('#confirm-dialog').close();
  if (persisted) {
    showToast('Recent hunts cleared', { label: 'Undo', handler: () => {
      const recentQueries = new Set(queryHistory.map(item => item.query));
      queryHistory = [...queryHistory, ...previous.filter(item => !recentQueries.has(item.query))].slice(0, maxQueryHistory);
      writeStored(storageKeys.history, queryHistory);
      renderQueryLibrary();
    } });
  }
});

document.addEventListener('keydown', event => {
  const target = event.target instanceof Element ? event.target : null;
  const inEditor = Boolean(target?.closest('#query'));
  const inTextField = Boolean(target?.closest('input, textarea, select, [contenteditable="true"]'));

  if (event.defaultPrevented) return;

  if (event.key === '?' && !inEditor && !inTextField && !document.querySelector('dialog[open]')) {
    event.preventDefault();
    $<HTMLDialogElement>('#shortcuts-dialog').showModal();
    return;
  }

  const isRunShortcut = event.key === 'Enter' && !event.altKey
    && ((event.shiftKey && !event.ctrlKey && !event.metaKey) || ((event.ctrlKey || event.metaKey) && !event.shiftKey));
  if (!isRunShortcut || document.querySelector('dialog[open]')) return;
  if (inTextField && !inEditor) return;
  event.preventDefault();
  runQuery();
});
$('#run-query').addEventListener('click', runQuery);
$('#active-task-form').addEventListener('submit', event => {
  event.preventDefault();
  void submitActiveQuestion();
});
$('#active-task-answer').addEventListener('input', event => {
  const question = activeQuestion();
  if (!question || !(event.target instanceof HTMLInputElement)) return;
  questionDrafts.set(question.id, event.target.value);
  persistQuestionDrafts();
  questionFeedback.delete(question.id);
  $('#active-task-feedback').classList.add('hidden');
});
$('#show-all-tasks').addEventListener('click', () => showInvestigationPanel('questions'));
$('#active-task-prompt-toggle').addEventListener('click', () => {
  $('#active-task-prompt').classList.toggle('expanded');
  syncPromptToggle();
});
$('#active-task-next').addEventListener('click', async event => {
  if (!(event.currentTarget instanceof HTMLButtonElement)) return;
  const action = event.currentTarget.dataset.action;
  if (action === 'next-task' && event.currentTarget.dataset.questionId) {
    setActiveQuestion(event.currentTarget.dataset.questionId);
    $<HTMLInputElement>('#active-task-answer').focus();
  }
  if (action === 'all-tasks') showInvestigationPanel('questions');
  if (action === 'retry-tasks') void loadQuestions();
  if (action === 'copy-flag' && challengeState.flag) {
    try {
      await navigator.clipboard.writeText(challengeState.flag);
      showToast('Flag copied');
    } catch {
      showToast('Could not copy the flag. Select it and copy manually.');
    }
  }
});
$('#filter-result-value').addEventListener('click', () => {
  if (selectedResultValue) pivotOnValue(selectedResultValue.column, selectedResultValue.value, false);
});
$('#exclude-result-value').addEventListener('click', () => {
  if (selectedResultValue) pivotOnValue(selectedResultValue.column, selectedResultValue.value, true);
});
$('#copy-result-value').addEventListener('click', () => void copySelectedResultValue());
const timeRangeButton = $<HTMLButtonElement>('#time-range-button');
function renderTimeRangeButton(): void {
  timeRangeButton.textContent = `Time range: ${timeRangeLabel(queryTimeRange)}`;
  timeRangeButton.classList.toggle('active', queryTimeRange !== null);
  timeRangeButton.title = queryTimeRange
    ? `Every table is limited to ${timeRangeDescription(queryTimeRange, timeZone)}`
    : 'Limit every table the query reads to a time range';
}
function setQueryTimeRange(range: QueryTimeRange | null): void {
  queryTimeRange = range;
  try {
    if (range) window.localStorage.setItem(timeRangeStorageKey, JSON.stringify({ ...timeRangeRequest(range), preset: range.preset }));
    else window.localStorage.removeItem(timeRangeStorageKey);
  } catch {
    // The range still applies until the page reloads.
  }
  renderTimeRangeButton();
  updateResultNotice();
  scheduleQueryValidation(queryEditor.currentQuery());
}
const timeRangeDialog = $<HTMLDialogElement>('#time-range-dialog');
const timeRangeForm = $<HTMLFormElement>('#time-range-form');
const timeRangeStart = $<HTMLInputElement>('#time-range-start');
const timeRangeEnd = $<HTMLInputElement>('#time-range-end');
function selectedTimeRangeChoice(): string {
  return timeRangeForm.querySelector<HTMLInputElement>('input[name="time-range"]:checked')?.value ?? 'query';
}
function syncTimeRangeInputs(): void {
  const custom = selectedTimeRangeChoice() === 'custom';
  timeRangeStart.disabled = !custom;
  timeRangeEnd.disabled = !custom;
  $('#time-range-error').classList.add('hidden');
}
timeRangeButton.addEventListener('click', () => {
  const choice = queryTimeRange?.preset ?? 'query';
  timeRangeForm.querySelectorAll<HTMLInputElement>('input[name="time-range"]').forEach(input => {
    input.checked = input.value === choice;
    input.disabled = ['1h', '24h', '7d'].includes(input.value) && !latestEventTime;
  });
  document.querySelectorAll('.time-range-zone').forEach(zone => { zone.textContent = timeZone === 'utc' ? 'UTC' : 'local time'; });
  const latest = latestEventTime ? new Date(Date.parse(latestEventTime) + 1) : new Date();
  timeRangeStart.value = toLocalInput(queryTimeRange?.start ?? new Date(latest.getTime() - 86_400_000), timeZone);
  timeRangeEnd.value = toLocalInput(queryTimeRange?.end ?? latest, timeZone);
  $('#time-range-span').textContent = latestEventTime
    ? `Applies to every table the query reads. The latest event is at ${displayValue(latestEventTime)}.`
    : 'Applies to every table the query reads.';
  syncTimeRangeInputs();
  timeRangeDialog.showModal();
});
timeRangeForm.addEventListener('change', syncTimeRangeInputs);
timeRangeForm.addEventListener('submit', event => {
  event.preventDefault();
  const choice = selectedTimeRangeChoice();
  const error = $('#time-range-error');
  let range: QueryTimeRange | null = null;
  if (choice === '1h' || choice === '24h' || choice === '7d') {
    range = latestEventTime ? presetRange(choice, latestEventTime) : null;
  } else if (choice === 'custom') {
    const start = parseLocalInput(timeRangeStart.value, timeZone);
    const end = parseLocalInput(timeRangeEnd.value, timeZone);
    if (!start || !end || start >= end) {
      error.textContent = 'Enter a start and an end, with the start first.';
      error.classList.remove('hidden');
      (start ? timeRangeEnd : timeRangeStart).focus();
      return;
    }
    range = { start, end, preset: 'custom' };
  }
  setQueryTimeRange(range);
  timeRangeDialog.close();
  showToast(range ? `Time range set: ${timeRangeDescription(range, timeZone)}` : 'Time range is set in the query', {
    label: 'Run query',
    handler: () => void runQuery(),
  });
});
renderTimeRangeButton();

const timeZoneToggle = $<HTMLButtonElement>('#time-zone-toggle');
function renderTimeZoneToggle(): void {
  timeZoneToggle.textContent = timeZone === 'utc' ? 'Times: UTC' : 'Times: local';
  timeZoneToggle.setAttribute('aria-pressed', String(timeZone === 'local'));
}
timeZoneToggle.addEventListener('click', () => {
  timeZone = timeZone === 'utc' ? 'local' : 'utc';
  try {
    window.localStorage.setItem(timeZoneStorageKey, timeZone);
  } catch {
    // The choice still applies until the page reloads.
  }
  renderTimeZoneToggle();
  renderTimeRangeButton();
  if (lastResult) renderResults(lastResult, false);
});
renderTimeZoneToggle();
$('#result-view-chart').addEventListener('click', () => setResultView('chart'));
$('#result-view-table').addEventListener('click', () => setResultView('table'));
enableTabKeyboardNavigation($('#result-view-tabs'), '.result-view-tab');
// Charts follow the panel's width.
let chartWidth = 0;
new ResizeObserver(entries => {
  const width = Math.round(entries[0]?.contentRect.width ?? 0);
  if (!width || width === chartWidth) return;
  chartWidth = width;
  if (chartModel && resultView === 'chart' && lastResult) renderChart($('#result-chart'), chartModel, { timeZone });
}).observe($('#result-chart'));
$('#copy-result-row').addEventListener('click', () => void copySelectedResultRow());
$('#matching-events').addEventListener('click', showMatchingEvents);
$('#empty-results-action').addEventListener('click', event => {
  const button = event.currentTarget as HTMLButtonElement;
  if (button.dataset.action === 'edit') {
    mobileWorkspace.show('query');
    editor.focus();
    return;
  }
  void runQuery();
});
$('#save-query').addEventListener('click', saveCurrentQuery);
$('#format-query').addEventListener('click', () => {
  formatEditorQueries();
  editor.focus();
});
const shortcutsDialog = $<HTMLDialogElement>('#shortcuts-dialog');
$('#shortcuts-button').addEventListener('click', () => shortcutsDialog.showModal());
shortcutsDialog.querySelector('.dialog-close')?.addEventListener('click', () => shortcutsDialog.close());
$('#share-query').addEventListener('click', shareCurrentQuery);
const vimToggle = $<HTMLButtonElement>('#vim-toggle');
vimToggle.addEventListener('click', () => void queryEditor.toggleVim(vimToggle));
$('#saved-view').addEventListener('click', () => {
  queryLibraryView = 'saved';
  renderQueryLibrary();
});
$('#history-view').addEventListener('click', () => {
  queryLibraryView = 'history';
  renderQueryLibrary();
});
$('#clear-history').addEventListener('click', () => {
  $<HTMLDialogElement>('#confirm-dialog').showModal();
});
const fieldSearch = $<HTMLInputElement>('#field-search');
fieldSearch.addEventListener('input', () => renderFields(fieldSearch.value));
document.querySelectorAll<HTMLButtonElement>('.side-tab').forEach(button => {
  button.addEventListener('click', () => {
    const view = button.dataset.sideView;
    if (view !== 'fields' && view !== 'questions' && view !== 'hunts') return;
    sidePanelView = view;
    renderSidePanelView();
  });
});
enableTabKeyboardNavigation($('.query-view-tabs'), '.query-view-tab');
enableTabKeyboardNavigation($('.side-tabs'), '.side-tab');

window.addEventListener(accessRequiredEvent, () => $('#access-banner').classList.remove('hidden'));

initializeQueryTabs();
renderQueryTabs();
enableTabKeyboardNavigation($('#query-tab-list'), '.query-tab');
$('#new-query-tab').addEventListener('click', () => addQueryTab());
$('#close-query-tab').addEventListener('click', () => closeQueryTab(activeTabId));
window.addEventListener('pagehide', () => saveQueryTabs());

renderQueryLibrary();
renderActiveTask();
renderSidePanelView();
loadFields();
loadQuestions();
void showKustoLink();
scheduleQueryValidation(queryEditor.currentQuery());
let timelineResizeTimer: number | undefined;
window.addEventListener('resize', () => {
  window.clearTimeout(timelineResizeTimer);
  timelineResizeTimer = window.setTimeout(() => {
    if (lastResult) timeline.render(lastResult.rows);
    syncPromptToggle();
  }, 100);
});
window.setInterval(() => {
  if (!challengeState.totalQuestions || document.hidden || document.activeElement?.matches('#active-task-answer')) return;
  void loadQuestions(true);
}, 15_000);

// showKustoLink reveals the native console link only when an administrator
// configured a Kusto service.
async function showKustoLink(): Promise<void> {
  try {
    const capabilities = await request<unknown>('/api/kusto/capabilities');
    if (capabilities && typeof capabilities === 'object' && 'enabled' in capabilities && capabilities.enabled === true) {
      $('#kusto-link').classList.remove('hidden');
    }
  } catch {
    // The link stays hidden when capabilities are unavailable.
  }
}
