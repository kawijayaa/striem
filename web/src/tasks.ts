// The task drawer: questions, the answer field, cooldowns and the flag.

import { api, APIError, type ChallengeState, type Question } from './api';
import { h, icon } from './dom';

export class Tasks {
  readonly el: HTMLElement;
  private list: HTMLElement;
  private detail: HTMLElement;
  state: ChallengeState | null = null;
  private current = '';
  // The question on screen, which current may already have left.
  private shown = '';
  private cooldowns = new Map<string, number>();
  private timer = 0;
  // Feedback per question, so a late reply lands on its own question.
  private notices = new Map<string, string>();
  private drafts = new Map<string, string>();
  private restore: HTMLElement | null = null;

  constructor(private onChange: (state: ChallengeState) => void, private copy: (text: string) => void) {
    this.list = h('div', { class: 'tlist', role: 'listbox', 'aria-label': 'Tasks' });
    this.detail = h('div', { class: 'tdetail' });
    this.el = h('section', { class: 'drawer', 'aria-label': 'Tasks' }, this.list, this.detail);
    this.el.hidden = true;
    this.el.addEventListener('keydown', e => {
      if (e.key === 'Escape') {
        e.preventDefault();
        this.close();
      }
    });
  }

  get isOpen(): boolean {
    return !this.el.hidden;
  }

  set(state: ChallengeState): void {
    const changed = JSON.stringify(state) !== JSON.stringify(this.state);
    this.state = state;
    if (!state.questions.some(q => q.id === this.current)) this.current = (state.questions.find(q => !q.solved) ?? state.questions[0])?.id ?? '';
    this.onChange(state);
    if (changed && this.isOpen) this.render();
  }

  /** Opens the drawer at the flag. */
  showFlag(): void {
    this.open();
    this.detail.scrollTop = 0;
    (this.detail.querySelector('.tcopy') as HTMLElement | null)?.focus();
  }

  /** The task shown in the top line: the chosen one, else the first unsolved. */
  get active(): Question | undefined {
    return this.state?.questions.find(q => q.id === this.current);
  }

  open(id?: string): void {
    if (id && id !== this.current) {
      this.current = id;
    }
    if (!this.isOpen) this.restore = document.activeElement as HTMLElement | null;
    this.el.hidden = false;
    this.render();
    const input = this.detail.querySelector('input');
    (input ?? this.list).focus();
    if (this.state) this.onChange(this.state);
  }

  close(): void {
    if (!this.isOpen) return;
    this.el.hidden = true;
    this.restore?.focus();
    this.restore = null;
    if (this.state) this.onChange(this.state);
  }

  toggle(): void {
    if (this.isOpen) this.close();
    else this.open();
  }

  private render(): void {
    const s = this.state;
    if (!s) return;
    const restore = this.keepFocus();
    this.list.replaceChildren(...s.questions.map((q, i) => {
      const item = h('button', {
        class: 'titem' + (q.id === this.current ? ' active' : '') + (q.solved ? ' solved' : ''), role: 'option',
        'aria-selected': String(q.id === this.current), type: 'button',
      }, h('span', { class: 'tmark', 'aria-label': q.solved ? 'solved' : 'unsolved' }, q.solved ? icon('check') : String(i + 1)), q.title);
      item.addEventListener('click', () => {
        this.current = q.id;
        this.render();
        this.onChange(s);
      });
      return item;
    }));
    const q = this.active;
    const parts: (Node | string)[] = [];
    if (s.completed && s.flag) {
      const button = h('button', { type: 'button', class: 'btn primary tcopy' }, 'Copy flag');
      button.addEventListener('click', () => this.copy(s.flag!));
      parts.push(h('div', { class: 'tflag', role: 'region', 'aria-label': 'Flag' },
        h('h2', {}, 'Challenge complete'),
        h('p', {}, 'Every task is solved. Your flag:'),
        h('div', { class: 'flagrow' }, h('code', { class: 'flag' }, s.flag), button)));
    }
    if (q) {
      parts.push(h('h2', { class: 'ttitle' }, q.title), h('p', { class: 'tprompt' }, q.prompt));
      if (q.solved) {
        parts.push(h('p', { class: 'tsolved' }, h('span', { class: 'ok' }, icon('check'), ' Solved'), q.answer ? ': ' : '', q.answer ? h('code', {}, q.answer) : ''));
      } else {
        const input = h('input', { type: 'text', class: 'tanswer', 'aria-label': `Answer to ${q.title}`, placeholder: 'Answer', spellcheck: 'false', autocomplete: 'off' });
        input.value = this.drafts.get(q.id) ?? '';
        input.addEventListener('input', () => this.drafts.set(q.id, input.value));
        const submit = h('button', { type: 'submit', class: 'btn tsubmit' }, 'Submit');
        const status = h('span', { class: 'tstatus', role: 'status', 'aria-live': 'polite' });
        const form = h('form', { class: 'tform' }, input, submit, status);
        form.addEventListener('submit', e => {
          e.preventDefault();
          void this.submit(q, input, submit, status);
        });
        parts.push(form);
        this.tick(q, submit, status);
      }
      parts.push(h('p', { class: 'tmeta' }, `${q.attempts} attempt${q.attempts === 1 ? '' : 's'}`));
    }
    this.detail.replaceChildren(...parts);
    this.shown = this.current;
    restore();
  }

  /** Returns a function that puts the focus, and the caret in the answer,
   * back on what replaces the focused element. */
  private keepFocus(): () => void {
    const el = document.activeElement;
    const item = [...this.list.children].indexOf(el as Element);
    if (item >= 0) return () => (this.list.children[item] as HTMLElement | undefined)?.focus();
    if (!el || !this.detail.contains(el) || this.shown !== this.current) return () => {};
    if (!(el instanceof HTMLInputElement)) return () => this.detail.querySelector('input')?.focus();
    const { selectionStart, selectionEnd } = el;
    return () => {
      const input = this.detail.querySelector('input');
      input?.focus();
      input?.setSelectionRange(selectionStart, selectionEnd);
    };
  }

  private tick(q: Question, submit: HTMLButtonElement, status: HTMLElement): void {
    clearInterval(this.timer);
    const update = () => {
      const left = (this.cooldowns.get(q.id) ?? 0) - Date.now();
      const notice = this.notices.get(q.id) ?? '';
      if (left > 0) {
        submit.disabled = true;
        status.className = notice ? 'tstatus err' : 'tstatus';
        status.textContent = `${notice ? notice + ' ' : ''}Try again in ${Math.ceil(left / 1000)}s.`;
        return;
      }
      submit.disabled = false;
      status.textContent = notice;
      status.className = notice ? 'tstatus err' : 'tstatus';
      clearInterval(this.timer);
    };
    update();
    if (!submit.disabled) return;
    this.timer = window.setInterval(update, 250);
  }

  private async submit(q: Question, input: HTMLInputElement, submit: HTMLButtonElement, status: HTMLElement): Promise<void> {
    const answer = input.value.trim();
    if (!answer || submit.disabled) return;
    submit.disabled = true;
    status.textContent = 'Checking…';
    status.className = 'tstatus';
    try {
      const result = await api.answer(q.id, answer);
      if (result.retryAfterMs) this.cooldowns.set(q.id, Date.now() + result.retryAfterMs);
      this.notices.set(q.id, result.correct ? '' : 'Not correct.');
      this.set(result.state);
      if (result.correct) {
        this.cooldowns.delete(q.id);
        this.drafts.delete(q.id);
        this.render();
        if (this.current !== q.id) return;
        const next = result.state.questions.find(x => !x.solved);
        if (next && !result.state.completed) this.detail.querySelector('.tsolved')?.append(' ', this.nextButton(next));
        // The flag panel sits first, so this focuses Copy flag once it unlocks.
        this.detail.scrollTop = 0;
        (this.detail.querySelector('button') as HTMLElement | null)?.focus();
        return;
      }
      this.render();
      if (this.current === q.id) (this.detail.querySelector('input') as HTMLInputElement | null)?.select();
    } catch (e) {
      if (e instanceof APIError && e.retryAfterMs) {
        this.cooldowns.set(q.id, Date.now() + e.retryAfterMs);
        this.notices.set(q.id, '');
      } else this.notices.set(q.id, e instanceof Error ? e.message : 'Could not submit.');
      this.render();
    }
  }

  private nextButton(next: Question): HTMLElement {
    const b = h('button', { type: 'button', class: 'link' }, 'Next task');
    b.addEventListener('click', () => this.open(next.id));
    return b;
  }
}
