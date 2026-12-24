// Small DOM helpers.

type Child = Node | string | null | undefined | false;

export function h<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  props: Partial<Record<string, string | number | boolean | EventListener>> = {},
  ...children: Child[]
): HTMLElementTagNameMap[K] {
  const el = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (value === undefined || value === false) continue;
    if (typeof value === 'function') el.addEventListener(key.replace(/^on/, ''), value);
    else if (key === 'class') el.className = String(value);
    else if (key === 'text') el.textContent = String(value);
    else el.setAttribute(key, value === true ? '' : String(value));
  }
  append(el, ...children);
  return el;
}

/** A small symbol, drawn by the style sheet: the fonts lack them, and what a
 * system puts in their place differs in size and height. */
export function icon(name: 'play' | 'stop' | 'right' | 'down' | 'check' | 'flag' | 'dots'): HTMLElement {
  return h('i', { class: `i i-${name}`, 'aria-hidden': 'true' });
}

export function append(el: Node, ...children: Child[]): void {
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    el.appendChild(typeof child === 'string' ? document.createTextNode(child) : child);
  }
}

export function clear(el: Element): void {
  el.replaceChildren();
}

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // The Clipboard API needs a secure context; CTF deployments are often
    // served over plain HTTP, where only the legacy command works.
    const area = h('textarea', { 'aria-hidden': 'true', readonly: true });
    area.value = text;
    area.style.cssText = 'position:fixed;top:0;left:0;width:1px;height:1px;opacity:0';
    const focused = document.activeElement as HTMLElement | null;
    document.body.append(area);
    area.select();
    let ok = false;
    try {
      ok = document.execCommand('copy');
    } catch {
      ok = false;
    }
    area.remove();
    focused?.focus();
    return ok;
  }
}

/** True when text inside el is selected, as after dragging across it. */
export function selecting(el: HTMLElement): boolean {
  const s = getSelection();
  return !!s && !s.isCollapsed && el.contains(s.anchorNode);
}

/** True when the event comes from a text input, where letter keys type. */
export function typing(event: KeyboardEvent): boolean {
  const t = event.target as HTMLElement | null;
  if (!t) return false;
  return t.isContentEditable || t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || !!t.closest('.cm-editor');
}

const storagePrefix = 'striem.v2.';

export const store = {
  get<T>(key: string, fallback: T): T {
    try {
      const v = localStorage.getItem(storagePrefix + key);
      return v === null ? fallback : (JSON.parse(v) as T);
    } catch {
      return fallback;
    }
  },
  set(key: string, value: unknown): void {
    try {
      localStorage.setItem(storagePrefix + key, JSON.stringify(value));
    } catch {
      // Storage is full or disabled; the setting lasts this session only.
    }
  },
  /** Removes every setting whose key starts with prefix. */
  drop(prefix: string): void {
    for (const k of Object.keys(localStorage)) if (k.startsWith(storagePrefix + prefix)) localStorage.removeItem(k);
  },
};
