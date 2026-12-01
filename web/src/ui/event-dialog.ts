import { findJSONSearchMatches } from './json-search';
import { jsonFields } from '../features/json-fields';
import type { JSONField } from '../features/json-fields';
import { enableTabKeyboardNavigation, renderTabSelection } from './tabs';

export interface EventDialogOptions {
  /** The column a dynamic value came from; omitted for a whole result row. */
  base?: string;
  /** Adds a filter on field to the query; Fields view offers it when set. */
  onPivot?: (field: JSONField, negate: boolean) => void;
}

export interface EventDialogController {
  show(value: unknown, options?: EventDialogOptions): void;
  isOpen(): boolean;
}

type ElementConstructor<T extends Element> = new (...args: never[]) => T;

function required<T extends Element>(root:ParentNode, selector: string, constructor: ElementConstructor<T>): T {
  const element = root.querySelector(selector);
  if (!(element instanceof constructor)) throw new Error(`Missing element ${selector}`);
  return element;
}

export function createEventDialog(
  root: Document,
  notify: (message: string) => void,
): EventDialogController {
  const dialog = required(root, '#raw-dialog', HTMLDialogElement);
  const closeButton = required(root, '#close-dialog', HTMLButtonElement);
  const search = required(root, '#raw-search', HTMLInputElement);
  const searchStatus = required(root, '#raw-search-status', HTMLElement);
  const copyButton = required(root, '#copy-raw', HTMLButtonElement);
  const output = required(root, '#raw-json', HTMLPreElement);
  const fieldsPanel = required(root, '#raw-fields', HTMLDivElement);
  const jsonTab = required(root, '#raw-view-json', HTMLButtonElement);
  const fieldsTab = required(root, '#raw-view-fields', HTMLButtonElement);
  let currentValue: unknown = null;
  let currentOptions: EventDialogOptions = {};
  let view: 'json' | 'fields' = 'json';

  function renderView(): void {
    renderTabSelection(view, [
      { name: 'json', tab: jsonTab, panel: output },
      { name: 'fields', tab: fieldsTab, panel: fieldsPanel },
    ]);
    if (view === 'json') renderJson();
    else renderFields();
  }

  // renderFields lists every scalar with its path, and filter and exclude
  // actions that add it to the query.
  function renderFields(): void {
    const query = search.value.trim().toLowerCase();
    const fields = jsonFields(currentValue, currentOptions.base ?? '');
    const shown = query ? fields.filter(field => field.path.toLowerCase().includes(query)
      || String(field.value).toLowerCase().includes(query)) : fields;
    const table = document.createElement('table');
    table.className = 'raw-field-table';
    const caption = document.createElement('caption');
    caption.className = 'sr-only';
    caption.textContent = 'Event fields';
    const body = document.createElement('tbody');
    shown.forEach(field => {
      const row = document.createElement('tr');
      const path = document.createElement('th');
      path.scope = 'row';
      const code = document.createElement('code');
      code.textContent = field.path;
      path.append(code);
      const value = document.createElement('td');
      value.className = field.value === null ? 'raw-field-value nil' : 'raw-field-value';
      value.textContent = field.value === null || field.value === undefined ? 'null' : typeof field.value === 'string' ? field.value : JSON.stringify(field.value);
      row.append(path, value);
      const actions = document.createElement('td');
      actions.className = 'raw-field-actions';
      if (currentOptions.onPivot) {
        for (const negate of [false, true]) {
          const button = document.createElement('button');
          button.type = 'button';
          button.className = 'compact-action';
          button.textContent = negate ? 'Exclude' : 'Filter';
          button.setAttribute('aria-label', `${negate ? 'Exclude' : 'Filter to'} ${field.path} ${value.textContent}`);
          button.addEventListener('click', () => {
            dialog.close();
            currentOptions.onPivot?.(field, negate);
          });
          actions.append(button);
        }
      }
      row.append(actions);
      body.append(row);
    });
    table.append(caption, body);
    fieldsPanel.replaceChildren(table);
    if (!shown.length) {
      const empty = document.createElement('p');
      empty.className = 'muted';
      empty.textContent = fields.length ? 'No fields match the search.' : 'This value has no fields.';
      fieldsPanel.replaceChildren(empty);
    }
    searchStatus.textContent = query ? `${shown.length} field${shown.length === 1 ? '' : 's'}` : `${fields.length} field${fields.length === 1 ? '' : 's'}`;
  }

  function renderJson(): void {
    const query = search.value.trim();
    const json = JSON.stringify(currentValue, null, 2) ?? String(currentValue);
    const matches = findJSONSearchMatches(json, query);
    let matchIndex = 0;
    // Walk the matches once across syntax segments, preserving highlighting
    // even when a search spans a key, punctuation, and its value.
    function appendSearchText(parent: Node, text: string, offset: number): void {
      let cursor = 0;
      const end = offset + text.length;
      while (matchIndex < matches.length) {
        const match = matches[matchIndex]!;
        if (match.start >= end) break;
        if (match.end <= offset) {
          matchIndex++;
          continue;
        }
        const start = Math.max(match.start, offset) - offset;
        const stop = Math.min(match.end, end) - offset;
        parent.appendChild(document.createTextNode(text.slice(cursor, start)));
        const mark = document.createElement('mark');
        mark.textContent = text.slice(start, stop);
        parent.appendChild(mark);
        cursor = stop;
        if (match.end > end) break;
        matchIndex++;
      }
      parent.appendChild(document.createTextNode(text.slice(cursor)));
    }
    const tokenPattern = /("(?:\\.|[^"\\])*"\s*:)|("(?:\\.|[^"\\])*")|\b(true|false|null)\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
    let cursor = 0;
    output.replaceChildren();
    for (const token of json.matchAll(tokenPattern)) {
      appendSearchText(output, json.slice(cursor, token.index), cursor);
      const span = document.createElement('span');
      span.className = token[1] ? 'json-key' : token[2] ? 'json-string' : token[3] ? 'json-literal' : 'json-number';
      appendSearchText(span, token[0], token.index);
      output.append(span);
      cursor = token.index + token[0].length;
    }
    appendSearchText(output, json.slice(cursor), cursor);
    searchStatus.textContent = query ? `${matches.length} match${matches.length === 1 ? '' : 'es'}` : '';
  }

  function show(value: unknown, options: EventDialogOptions = {}): void {
    currentValue = value;
    currentOptions = options;
    search.value = '';
    renderView();
    dialog.showModal();
  }

  closeButton.addEventListener('click', () => dialog.close());
  search.addEventListener('input', renderView);
  jsonTab.addEventListener('click', () => { view = 'json'; renderView(); });
  fieldsTab.addEventListener('click', () => { view = 'fields'; renderView(); });
  enableTabKeyboardNavigation(jsonTab.parentElement!, '.dialog-view-tab');
  copyButton.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(JSON.stringify(currentValue, null, 2) ?? String(currentValue));
      notify('JSON copied');
    } catch {
      notify('Could not copy JSON');
    }
  });
  dialog.addEventListener('click', event => {
    if (event.target !== dialog) return;
    const bounds = dialog.getBoundingClientRect();
    const outside = event.clientX < bounds.left || event.clientX > bounds.right
      || event.clientY < bounds.top || event.clientY > bounds.bottom;
    if (outside) dialog.close();
  });

  return { show, isOpen: () => dialog.open };
}
