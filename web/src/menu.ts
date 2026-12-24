// Drop-down menus for the toolbar and top line: a button that opens a list
// of actions under it. Arrow keys move, Enter or Space runs, Escape closes.

import { h, icon } from './dom';

export type MenuItem = { label: string; detail?: string; checked?: boolean; run: () => void } | 'separator';

let openMenu: { close: (refocus: boolean) => void } | null = null;

/** With no label, the button shows dots and needs an aria-label. */
export function menuButton(label: string | null, attrs: Record<string, string>, items: () => MenuItem[]): HTMLButtonElement {
  const button = h('button', { type: 'button', 'aria-haspopup': 'menu', 'aria-expanded': 'false', ...attrs },
    ...(label === null ? [icon('dots')] : [h('span', { class: 'blabel' }, label), icon('down')])) as HTMLButtonElement;
  button.addEventListener('click', () => {
    if (button.getAttribute('aria-expanded') === 'true') openMenu?.close(true);
    else open(button, items());
  });
  button.addEventListener('keydown', e => {
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      open(button, items());
    }
  });
  return button;
}

function open(button: HTMLButtonElement, items: MenuItem[]): void {
  openMenu?.close(false);
  const entries: HTMLButtonElement[] = [];
  let first = -1;
  const menu = h('div', { class: 'menu', role: 'menu', 'aria-label': button.title || button.textContent || 'Menu' });
  for (const item of items) {
    if (item === 'separator') {
      menu.append(h('div', { class: 'msep', role: 'separator' }));
      continue;
    }
    const radio = item.checked !== undefined;
    const entry = h('button', {
      type: 'button', class: 'mitem', role: radio ? 'menuitemradio' : 'menuitem', tabindex: -1,
      'aria-checked': radio ? String(item.checked) : false,
    }, h('span', { class: 'mcheck', 'aria-hidden': 'true' }, item.checked ? icon('check') : ''), h('span', { class: 'mlabel' }, item.label),
    item.detail ? h('span', { class: 'mdetail' }, item.detail) : '') as HTMLButtonElement;
    entry.addEventListener('click', () => {
      close(true);
      item.run();
    });
    if (item.checked && first < 0) first = entries.length;
    // The mouse moves the focus, so only one item is ever highlighted.
    entry.addEventListener('mousemove', () => entry.focus());
    entries.push(entry);
    menu.append(entry);
  }
  const r = button.getBoundingClientRect();
  menu.style.top = `${r.bottom + 4}px`;
  document.body.append(menu);
  // One that would leave the window lines up with the button's other end.
  const left = r.left + menu.offsetWidth + 8 > window.innerWidth ? r.right - menu.offsetWidth : r.left;
  menu.style.left = `${Math.max(8, left)}px`;
  button.setAttribute('aria-expanded', 'true');

  const focusAt = (i: number) => entries[(i + entries.length) % entries.length]?.focus();
  menu.addEventListener('keydown', e => {
    const i = entries.indexOf(document.activeElement as HTMLButtonElement);
    if (e.key === 'ArrowDown') focusAt(i + 1);
    else if (e.key === 'ArrowUp') focusAt(i - 1);
    else if (e.key === 'Home') focusAt(0);
    else if (e.key === 'End') focusAt(-1);
    else if (e.key === 'Escape') close(true);
    else if (e.key === 'Tab') return close(false);
    else return;
    e.preventDefault();
    e.stopPropagation();
  });
  const outside = (e: MouseEvent) => {
    if (!menu.contains(e.target as Node) && !button.contains(e.target as Node)) close(false);
  };
  // Focus moving elsewhere, as when a shortcut opens the palette or the
  // task drawer, closes the menu, so it never floats over them.
  const away = (e: FocusEvent) => {
    if (!menu.contains(e.target as Node) && !button.contains(e.target as Node)) close(false);
  };
  document.addEventListener('mousedown', outside);
  document.addEventListener('focusin', away);
  function close(refocus: boolean): void {
    if (!menu.isConnected) return;
    menu.remove();
    document.removeEventListener('mousedown', outside);
    document.removeEventListener('focusin', away);
    button.setAttribute('aria-expanded', 'false');
    if (refocus) button.focus();
    openMenu = null;
  }
  openMenu = { close };
  focusAt(Math.max(first, 0));
}
