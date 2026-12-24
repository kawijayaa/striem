// A small dialog that asks for a name, or only to go ahead.

import { h } from './dom';

/** An error as a sentence. One that starts with a file's name stays as it is. */
export const messageOf = (e: unknown) => {
  const text = e instanceof Error ? e.message : 'Something went wrong.';
  return /^[a-z]+[ ,;]/.test(text) ? text[0].toUpperCase() + text.slice(1) : text;
};

/** Refuses a name that is in use, though a second try replaces what has it. */
export class InUse extends Error {}

/** Asks for a value called label, or only to go ahead if value is null. The
 * dialog stays open with the reason if act fails. */
export function ask(label: string, heading: string, text: string, action: string, value: string | null, act: (value: string, replace: boolean) => Promise<void> | void): void {
  const input = h('input', { name: 'name', maxlength: 80, 'aria-label': label, placeholder: label, autocomplete: 'off', spellcheck: 'false' });
  input.value = value ?? '';
  let replace = false;
  const error = h('p', { class: 'err', role: 'alert' });
  const go = h('button', { class: 'btn primary' }, action);
  const cancel = h('button', { type: 'button', class: 'btn', onclick: () => box.close() }, 'Cancel');
  const box = h('dialog', { class: 'dialog small', 'aria-labelledby': 'ask-title' }, h('form', { onsubmit: async e => {
    e.preventDefault();
    go.disabled = true;
    try {
      await act(input.value, replace);
      box.close();
    } catch (e) {
      error.textContent = messageOf(e);
      go.disabled = false;
      replace = e instanceof InUse;
      if (replace) go.textContent = 'Replace';
      if (value !== null) input.focus();
    }
  } } as Record<string, EventListener>, h('h2', { id: 'ask-title' }, heading), text && h('p', {}, text),
  value !== null && h('div', { class: 'iname' }, input), error, h('footer', {}, cancel, go)));
  input.addEventListener('input', () => {
    replace = false;
    error.textContent = '';
    go.textContent = action;
  });
  // Closing it, with Escape too, returns the focus.
  box.addEventListener('close', () => box.remove());
  document.body.append(box);
  box.showModal();
  if (value === null) cancel.focus();
  else input.select();
}
