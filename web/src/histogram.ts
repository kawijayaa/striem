// The 32 px histogram of events over time; dragging across it sets the
// time range.

import { h } from './dom';
import { count } from './format';

export type Bins = { start: number; end: number; step: number; counts: Map<number, number> };

const steps = [1, 5, 10, 30, 60, 300, 600, 1800, 3600, 3 * 3600, 6 * 3600, 12 * 3600, 86400, 7 * 86400, 30 * 86400].map(s => s * 1000);

/** The smallest round step giving at most target bins over span. */
export function stepFor(spanMs: number, target = 120): number {
  for (const s of steps) if (spanMs / s <= target) return s;
  return Math.ceil(spanMs / target / 86400000) * 86400000;
}

/** The KQL timespan literal for a step. */
export function stepLiteral(ms: number): string {
  if (ms % 86400000 === 0) return `${ms / 86400000}d`;
  if (ms % 3600000 === 0) return `${ms / 3600000}h`;
  if (ms % 60000 === 0) return `${ms / 60000}m`;
  if (ms % 1000 === 0) return `${ms / 1000}s`;
  return `${ms}ms`;
}

/** Bins times client-side, for results that are complete. */
export function binTimes(times: number[]): Bins | null {
  if (!times.length) return null;
  let lo = Infinity;
  let hi = -Infinity;
  for (const t of times) {
    if (t < lo) lo = t;
    if (t > hi) hi = t;
  }
  let step = stepFor(Math.max(hi - lo, 1000));
  // Few distinct times, such as the bins of a summarize: one bar each,
  // as wide as the smallest gap allows.
  const distinct = [...new Set(times)].sort((a, b) => a - b);
  if (distinct.length > 1 && distinct.length <= 60) {
    let gap = Infinity;
    for (let k = 1; k < distinct.length; k++) gap = Math.min(gap, distinct[k] - distinct[k - 1]);
    const wide = steps.filter(s => s <= gap).pop();
    if (wide && wide > step && distinct.every(t => t % wide === distinct[0] % wide)) step = wide;
  }
  const counts = new Map<number, number>();
  for (const t of times) {
    const b = Math.floor(t / step) * step;
    counts.set(b, (counts.get(b) ?? 0) + 1);
  }
  const start = Math.floor(lo / step) * step;
  return { start, end: Math.floor(hi / step) * step + step, step, counts };
}

export class Histogram {
  readonly el: HTMLElement;
  private canvas: HTMLCanvasElement;
  private brush: HTMLElement;
  private tip: HTMLElement;
  private bins: Bins | null = null;
  private drag: { x0: number; x1: number } | null = null;

  constructor(private onRange: (start: number, end: number) => void) {
    this.canvas = h('canvas', { 'aria-hidden': 'true' });
    this.brush = h('div', { class: 'brush' });
    this.tip = h('div', { class: 'htip' });
    this.el = h('div', { class: 'histogram', role: 'img', 'aria-label': 'Events over time' }, this.canvas, this.brush, this.tip);
    this.el.hidden = true;
    this.brush.hidden = true;
    this.tip.hidden = true;
    this.el.addEventListener('mousedown', e => this.down(e));
    this.el.addEventListener('mousemove', e => this.hover(e));
    this.el.addEventListener('mouseleave', () => (this.tip.hidden = true));
    new ResizeObserver(() => this.draw()).observe(this.el);
    matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => this.draw());
  }

  set(bins: Bins | null): void {
    this.bins = bins;
    this.el.hidden = !bins;
    if (bins) {
      let total = 0;
      for (const n of bins.counts.values()) total += n;
      this.el.setAttribute('aria-label', `${count(total)} event${total === 1 ? '' : 's'} from ${iso(bins.start)} to ${iso(bins.end)}`);
    }
    this.draw();
  }

  draw(): void {
    const b = this.bins;
    if (!b || this.el.hidden) return;
    const dpr = window.devicePixelRatio || 1;
    const w = this.el.clientWidth;
    const hgt = this.el.clientHeight;
    this.canvas.width = Math.round(w * dpr);
    this.canvas.height = Math.round(hgt * dpr);
    this.canvas.style.width = `${w}px`;
    this.canvas.style.height = `${hgt}px`;
    const ctx = this.canvas.getContext('2d');
    if (!ctx) return;
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, hgt);
    let max = 0;
    for (const n of b.counts.values()) max = Math.max(max, n);
    if (!max) return;
    const style = getComputedStyle(this.el);
    ctx.fillStyle = style.getPropertyValue('--bar').trim() || '#888';
    const span = b.end - b.start;
    const bw = (w * b.step) / span;
    for (const [t, n] of b.counts) {
      const x = ((t - b.start) / span) * w;
      const bh = Math.max(1, Math.round((n / max) * (hgt - 4)));
      ctx.fillRect(Math.floor(x), hgt - bh, Math.max(1, Math.floor(bw) - (bw > 3 ? 1 : 0)), bh);
    }
  }

  private timeAt(x: number): number {
    const b = this.bins!;
    const w = this.el.clientWidth || 1;
    return b.start + (Math.min(Math.max(x, 0), w) / w) * (b.end - b.start);
  }

  private hover(e: MouseEvent): void {
    if (!this.bins || this.drag) return;
    const x = e.clientX - this.el.getBoundingClientRect().left;
    const b = this.bins;
    const t = Math.floor(this.timeAt(x) / b.step) * b.step;
    const n = b.counts.get(t) ?? 0;
    this.tip.textContent = `${iso(t)} · ${count(n)} ${n === 1 ? 'row' : 'rows'}`;
    this.tip.hidden = false;
    const left = Math.min(Math.max(0, x + 8), this.el.clientWidth - this.tip.offsetWidth);
    this.tip.style.left = `${left}px`;
  }

  private down(e: MouseEvent): void {
    if (!this.bins || e.button !== 0) return;
    e.preventDefault();
    const left = this.el.getBoundingClientRect().left;
    this.drag = { x0: e.clientX - left, x1: e.clientX - left };
    this.tip.hidden = true;
    const move = (m: MouseEvent) => {
      this.drag!.x1 = m.clientX - left;
      const a = Math.max(0, Math.min(this.drag!.x0, this.drag!.x1));
      const z = Math.min(this.el.clientWidth, Math.max(this.drag!.x0, this.drag!.x1));
      this.brush.hidden = false;
      this.brush.style.left = `${a}px`;
      this.brush.style.width = `${z - a}px`;
    };
    const up = () => {
      window.removeEventListener('mousemove', move);
      window.removeEventListener('mouseup', up);
      const d = this.drag!;
      this.drag = null;
      this.brush.hidden = true;
      if (Math.abs(d.x1 - d.x0) < 3) return;
      const b = this.bins!;
      // Snap outward to whole bins so the range keeps what was covered.
      const start = Math.floor(this.timeAt(Math.min(d.x0, d.x1)) / b.step) * b.step;
      const end = Math.ceil(this.timeAt(Math.max(d.x0, d.x1)) / b.step) * b.step;
      if (end > start) this.onRange(start, end);
    };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  }
}

function iso(t: number): string {
  return new Date(t).toISOString().replace('T', ' ').replace(/\.000Z$|Z$/, '');
}
