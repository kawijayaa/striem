import { compactNumber, niceTicks } from './chart-model.ts';
import type { ChartModel, ChartSeries } from './chart-model.ts';
import type { TimeZoneMode } from './time-format.ts';
import { formatInstant } from './time-format.ts';

const svgNamespace = 'http://www.w3.org/2000/svg';

/**
 * The categorical palette, stepped for the dark surface and validated
 * there (adjacent CVD ΔE ≥ 10.1, normal-vision ΔE ≥ 21.1, all ≥ 3:1). The
 * order is the colorblind-safety mechanism; slots are assigned in order.
 */
const seriesColors = ['#338ced', '#e76624', '#00a888', '#d28e05', '#e24d8b', '#0aac23', '#9887ef', '#eb6263'];
const otherColor = '#8a8886';
const surface = '#252423';

export interface ChartRenderOptions {
  timeZone: TimeZoneMode;
}

interface Slot {
  /** Position along the x axis in pixels (band center for categories). */
  position: number;
  label: string;
  values: { series: ChartSeries; color: string; value: number }[];
}

function svg<K extends keyof SVGElementTagNameMap>(name: K, attributes: Record<string, string | number> = {}): SVGElementTagNameMap[K] {
  const element = document.createElementNS(svgNamespace, name);
  for (const [key, value] of Object.entries(attributes)) element.setAttribute(key, String(value));
  return element;
}

function html<K extends keyof HTMLElementTagNameMap>(name: K, className = '', text = ''): HTMLElementTagNameMap[K] {
  const element = document.createElement(name);
  if (className) element.className = className;
  if (text) element.textContent = text;
  return element;
}

function colorOf(model: ChartModel, series: ChartSeries): string {
  if (series.other) return otherColor;
  return seriesColors[model.series.filter(item => !item.other).indexOf(series) % seriesColors.length] ?? otherColor;
}

/** timeLabel formats an axis tick at a precision that suits the tick step. */
function timeLabel(milliseconds: number, step: number, mode: TimeZoneMode): string {
  const full = formatInstant(new Date(milliseconds), mode).replace(/ UTC.*$/, '');
  if (step >= 86_400_000) return full.slice(0, 10);
  if (step >= 60_000) return full.slice(5, 16);
  return full.slice(11, 19);
}

const timeSteps = [1e3, 5e3, 15e3, 30e3, 6e4, 3e5, 9e5, 18e5, 36e5, 108e5, 216e5, 432e5, 864e5, 1728e5, 6048e5, 2592e6, 7776e6, 31536e6];

function timeTicks(min: number, max: number, count: number): { ticks: number[]; step: number } {
  const step = timeSteps.find(candidate => (max - min) / candidate <= count) ?? timeSteps[timeSteps.length - 1]!;
  const ticks: number[] = [];
  for (let tick = Math.ceil(min / step) * step; tick <= max; tick += step) ticks.push(tick);
  return { ticks: ticks.length ? ticks : [min], step };
}

/** renderChart draws model into root, replacing its contents. */
export function renderChart(root: HTMLElement, model: ChartModel, options: ChartRenderOptions): void {
  root.replaceChildren();
  if (model.title) root.append(html('h3', 'chart-title', model.title));
  if (model.form === 'card' && model.card) {
    const card = html('div', 'chart-card');
    const value = model.card.value;
    card.append(
      html('span', 'chart-card-label', model.card.label),
      html('strong', 'chart-card-value', typeof value === 'number' ? value.toLocaleString() : String(value ?? 'null')),
    );
    root.append(card);
    return;
  }

  if (model.legend) {
    const legend = html('ul', 'chart-legend');
    legend.setAttribute('aria-label', 'Legend');
    model.series.forEach(series => {
      const item = html('li', 'chart-legend-item');
      const key = html('span', `chart-key chart-key-${model.form === 'column' || model.form === 'bar' ? 'box' : model.form === 'scatter' ? 'dot' : 'line'}`);
      key.style.background = colorOf(model, series);
      item.append(key, html('span', '', series.name));
      legend.append(item);
    });
    root.append(legend);
  }

  const frame = html('div', 'chart-frame');
  root.append(frame);
  const width = Math.max(280, Math.floor(root.clientWidth || 640));
  // Fill the panel's height, leaving room for the title, legend and notes.
  const reserved = 40 + (model.title ? 26 : 0) + (model.legend ? 28 : 0) + (model.notes.length ? 26 : 0);
  const height = Math.max(width < 520 ? 220 : 260, Math.min(520, (root.clientHeight || 0) - reserved));
  const horizontal = model.form === 'bar';
  const stacked = model.stacked !== 'none' && model.form !== 'scatter' && model.form !== 'line';

  // Values per x slot, stacked when asked.
  const xs = model.xAxis === 'category'
    ? model.categories.map((_, index) => index)
    : Array.from(new Set(model.series.flatMap(series => series.points.map(point => point.x)))).sort((left, right) => left - right);
  const valueAt = new Map(model.series.map(series => [series, new Map(series.points.map(point => [point.x, point.y]))]));
  const totals = new Map(xs.map(x => [x, model.series.reduce((sum, series) => sum + Math.max(0, valueAt.get(series)?.get(x) ?? 0), 0)]));
  const scaled = (series: ChartSeries, x: number) => {
    const value = valueAt.get(series)?.get(x);
    if (value === undefined) return undefined;
    return model.stacked === 'stacked100' && stacked ? (totals.get(x) ? (value / totals.get(x)!) * 100 : 0) : value;
  };

  let yLow = Infinity;
  let yHigh = -Infinity;
  for (const x of xs) {
    let positive = 0;
    let negative = 0;
    for (const series of model.series) {
      const value = scaled(series, x);
      if (value === undefined) continue;
      if (stacked) {
        if (value >= 0) positive += value;
        else negative += value;
      } else {
        yLow = Math.min(yLow, value);
        yHigh = Math.max(yHigh, value);
      }
    }
    if (stacked) {
      yLow = Math.min(yLow, negative);
      yHigh = Math.max(yHigh, positive);
    }
  }
  const fromZero = model.form !== 'line' && model.form !== 'scatter';
  if (fromZero) {
    yLow = Math.min(0, yLow);
    yHigh = Math.max(0, yHigh);
  }
  if (model.yLog) {
    const positives = model.series.flatMap(series => series.points.map(point => point.y)).filter(value => value > 0);
    yLow = Math.min(...positives, 1);
  }
  if (model.yMin !== undefined) yLow = model.yMin;
  if (model.yMax !== undefined) yHigh = model.yMax;
  const yTicks = model.yLog ? logTicks(yLow, yHigh) : niceTicks(yLow, yHigh, height < 260 ? 4 : 5);
  const yStart = model.yLog ? yTicks[0]! : Math.min(yTicks[0]!, yLow);
  const yEnd = model.yLog ? yTicks[yTicks.length - 1]! : Math.max(yTicks[yTicks.length - 1]!, yHigh);

  const valueLabels = yTicks.map(tick => compactNumber(tick));
  const categoryLabels = model.categories.map(category => category.length > 18 ? `${category.slice(0, 17)}…` : category);
  const left = horizontal
    ? Math.min(150, 12 + 7 * Math.max(4, ...categoryLabels.map(item => item.length)))
    : 14 + 7 * Math.max(3, ...valueLabels.map(item => item.length));
  const margin = { top: 10, right: 18, bottom: model.xTitle ? 46 : 30, left: left + (model.yTitle && !horizontal ? 14 : 0) };
  const plotWidth = width - margin.left - margin.right;
  const plotHeight = height - margin.top - margin.bottom;

  // Scales: value axis vertical, except for horizontal bars.
  const valueSpan = model.yLog ? Math.log10(yEnd) - Math.log10(yStart) : yEnd - yStart || 1;
  const valueScale = (value: number) => {
    const fraction = model.yLog ? (Math.log10(Math.max(value, yStart)) - Math.log10(yStart)) / valueSpan : (value - yStart) / valueSpan;
    return horizontal ? margin.left + fraction * plotWidth : margin.top + plotHeight - fraction * plotHeight;
  };
  const bandCount = Math.max(1, model.categories.length);
  const bandSize = (horizontal ? plotHeight : plotWidth) / bandCount;
  let xMin = xs[0] ?? 0;
  let xMax = xs[xs.length - 1] ?? 1;
  if (xMin === xMax) {
    const pad = model.xAxis === 'time' ? 3_600_000 : Math.abs(xMin) || 1;
    xMin -= pad;
    xMax += pad;
  }
  const logX = model.xLog && xMin > 0;
  const xScale = (x: number) => {
    if (model.xAxis === 'category') {
      const center = (x + 0.5) * bandSize;
      return horizontal ? margin.top + center : margin.left + center;
    }
    const fraction = logX ? (Math.log10(x) - Math.log10(xMin)) / (Math.log10(xMax) - Math.log10(xMin)) : (x - xMin) / (xMax - xMin);
    return margin.left + fraction * plotWidth;
  };

  const chart = svg('svg', { viewBox: `0 0 ${width} ${height}`, width, height, class: 'chart-svg', 'aria-hidden': 'true', focusable: 'false' });
  frame.append(chart);

  // Gridlines and value labels.
  const grid = svg('g', { class: 'chart-grid' });
  yTicks.forEach((tick, index) => {
    const position = valueScale(tick);
    if (horizontal) {
      grid.append(svg('line', { x1: position, x2: position, y1: margin.top, y2: margin.top + plotHeight }));
      const text = svg('text', { x: position, y: height - margin.bottom + 16, 'text-anchor': 'middle' });
      text.textContent = valueLabels[index]!;
      grid.append(text);
    } else {
      grid.append(svg('line', { x1: margin.left, x2: margin.left + plotWidth, y1: position, y2: position }));
      const text = svg('text', { x: margin.left - 8, y: position + 4, 'text-anchor': 'end' });
      text.textContent = valueLabels[index]!;
      grid.append(text);
    }
  });
  chart.append(grid);

  // Category or x labels.
  const axis = svg('g', { class: 'chart-axis' });
  if (model.xAxis === 'category') {
    const every = horizontal ? Math.ceil(16 / Math.max(1, bandSize)) : Math.ceil((7 * Math.max(...categoryLabels.map(item => item.length), 1) + 8) / Math.max(1, bandSize));
    categoryLabels.forEach((category, index) => {
      if (index % every !== 0) return;
      const text = horizontal
        ? svg('text', { x: margin.left - 8, y: xScale(index) + 4, 'text-anchor': 'end' })
        : svg('text', { x: xScale(index), y: height - margin.bottom + 16, 'text-anchor': 'middle' });
      text.textContent = category;
      axis.append(text);
    });
  } else {
    const count = Math.max(3, Math.floor(plotWidth / 110));
    const { ticks, step } = model.xAxis === 'time' ? timeTicks(xMin, xMax, count) : { ticks: niceTicks(xMin, xMax, count).filter(tick => tick >= xMin && tick <= xMax), step: 0 };
    ticks.forEach(tick => {
      const content = model.xAxis === 'time' ? timeLabel(tick, step, options.timeZone) : compactNumber(tick);
      // Labels near the edges align inward so they are never clipped.
      const position = xScale(tick);
      const half = content.length * 3.4;
      const anchor = position - half < 0 ? 'start' : position + half > width ? 'end' : 'middle';
      const text = svg('text', { x: position, y: height - margin.bottom + 16, 'text-anchor': anchor });
      text.textContent = content;
      axis.append(text);
    });
  }
  const baseline = fromZero ? valueScale(Math.max(yStart, Math.min(0, yEnd))) : horizontal ? margin.left : margin.top + plotHeight;
  axis.append(horizontal
    ? svg('line', { class: 'chart-baseline', x1: baseline, x2: baseline, y1: margin.top, y2: margin.top + plotHeight })
    : svg('line', { class: 'chart-baseline', x1: margin.left, x2: margin.left + plotWidth, y1: baseline, y2: baseline }));
  if (model.xTitle) {
    const title = horizontal
      ? svg('text', { class: 'chart-axis-title', x: margin.left + plotWidth / 2, y: height - 6, 'text-anchor': 'middle' })
      : svg('text', { class: 'chart-axis-title', x: margin.left + plotWidth / 2, y: height - 6, 'text-anchor': 'middle' });
    title.textContent = horizontal ? model.yTitle || '' : model.xTitle;
    if (title.textContent) axis.append(title);
  }
  if (model.yTitle && !horizontal) {
    const title = svg('text', { class: 'chart-axis-title', transform: `translate(12 ${margin.top + plotHeight / 2}) rotate(-90)`, 'text-anchor': 'middle' });
    title.textContent = model.yTitle;
    axis.append(title);
  }
  chart.append(axis);

  // Marks.
  const marks = svg('g', { class: 'chart-marks' });
  chart.append(marks);
  const slots: Slot[] = xs.map(x => ({
    position: xScale(x),
    label: model.xAxis === 'category' ? model.categories[x] ?? '' : model.xAxis === 'time' ? formatInstant(new Date(x), options.timeZone) : compactNumber(x),
    values: model.series.flatMap(series => {
      const value = valueAt.get(series)?.get(x);
      return value === undefined ? [] : [{ series, color: colorOf(model, series), value }];
    }),
  }));
  const markGroups: SVGGElement[] = [];

  if (model.form === 'column' || model.form === 'bar') {
    const groupSize = Math.min(bandSize * 0.72, stacked ? 24 : 24 * model.series.length + 2 * (model.series.length - 1));
    const thickness = stacked ? groupSize : Math.max(2, Math.min(24, (groupSize - 2 * (model.series.length - 1)) / model.series.length));
    xs.forEach(x => {
      const group = svg('g', { class: 'chart-slot' });
      let positive = 0;
      let negative = 0;
      const tops = model.series.map(series => {
        const value = scaled(series, x);
        return value === undefined ? undefined : value >= 0 ? positive += value : negative += value;
      });
      model.series.forEach((series, index) => {
        const value = scaled(series, x);
        if (value === undefined || value === 0) return;
        let start = 0;
        let end = value;
        if (stacked) {
          end = tops[index]!;
          start = end - value;
        }
        // Only the outermost stack segment (or every unstacked bar) gets the
        // rounded data end; stack segments are parted by a 2px surface gap.
        const outermost = !stacked || tops.slice(index + 1).every((top, offset) => top === undefined
          || Math.sign(scaled(model.series[index + 1 + offset]!, x) ?? 0) !== Math.sign(value));
        const offset = stacked ? -thickness / 2 : -groupSize / 2 + index * (thickness + 2);
        const center = xScale(x) + offset;
        const from = valueScale(start);
        const to = valueScale(end);
        const gap = stacked && !outermost ? 2 : 0;
        group.append(svg('path', {
          d: barPath(horizontal, center, thickness, from, to, outermost ? 4 : 0, gap),
          fill: colorOf(model, series),
        }));
      });
      marks.append(group);
      markGroups.push(group);
    });
  } else if (model.form === 'scatter') {
    model.series.forEach(series => {
      const group = svg('g');
      series.points.forEach(point => group.append(svg('circle', {
        cx: xScale(point.x), cy: valueScale(point.y), r: 4, fill: colorOf(model, series), stroke: surface, 'stroke-width': 2,
      })));
      marks.append(group);
    });
  } else {
    const lower = new Map<number, number>();
    model.series.forEach(series => {
      const color = colorOf(model, series);
      const points = xs.flatMap(x => {
        const value = scaled(series, x);
        if (value === undefined) return [];
        const base = stacked ? lower.get(x) ?? 0 : 0;
        const top = base + value;
        if (stacked) lower.set(x, top);
        return [{ x: xScale(x), y: valueScale(top), base: valueScale(stacked ? base : Math.max(yStart, Math.min(0, yEnd))) }];
      });
      if (!points.length) return;
      if (model.form === 'area') {
        const fill = `M${points.map(point => `${point.x},${point.y}`).join('L')}L${points.slice().reverse().map(point => `${point.x},${point.base}`).join('L')}Z`;
        marks.append(svg('path', { d: fill, fill: color, 'fill-opacity': stacked ? 0.16 : 0.1, stroke: 'none' }));
      }
      if (points.length === 1) {
        marks.append(svg('circle', { cx: points[0]!.x, cy: points[0]!.y, r: 4, fill: color, stroke: surface, 'stroke-width': 2 }));
      } else {
        marks.append(svg('path', {
          d: `M${points.map(point => `${point.x},${point.y}`).join('L')}`,
          fill: 'none', stroke: color, 'stroke-width': 2, 'stroke-linejoin': 'round', 'stroke-linecap': 'round',
        }));
      }
    });
  }

  // Hover and keyboard layer: one readout lists every series at a slot.
  const crosshair = svg('line', { class: 'chart-crosshair hidden' });
  const focusDots = svg('g', { class: 'chart-focus' });
  chart.append(crosshair, focusDots);
  const tooltip = html('div', 'chart-tooltip hidden');
  const live = html('div', 'sr-only');
  live.setAttribute('aria-live', 'polite');
  frame.append(tooltip, live);
  frame.tabIndex = 0;
  frame.setAttribute('role', 'group');
  frame.setAttribute('aria-roledescription', 'chart');
  frame.setAttribute('aria-label', `${model.title ? `${model.title}. ` : ''}${chartDescription(model)}. Use the left and right arrow keys to read values; the table view lists every value.`);
  let active = -1;

  const show = (index: number, pointerX?: number, pointerY?: number) => {
    const slot = slots[index];
    if (!slot) return;
    active = index;
    markGroups.forEach((group, groupIndex) => group.classList.toggle('chart-slot-active', groupIndex === index));
    focusDots.replaceChildren();
    if (model.form === 'line' || model.form === 'area') {
      crosshair.classList.remove('hidden');
      crosshair.setAttribute('x1', String(slot.position));
      crosshair.setAttribute('x2', String(slot.position));
      crosshair.setAttribute('y1', String(margin.top));
      crosshair.setAttribute('y2', String(margin.top + plotHeight));
      let base = 0;
      slot.values.forEach(item => {
        const top = stacked ? base += (model.stacked === 'stacked100' ? (totals.get(xs[index]!) ? item.value / totals.get(xs[index]!)! * 100 : 0) : item.value) : item.value;
        focusDots.append(svg('circle', { cx: slot.position, cy: valueScale(top), r: 4, fill: item.color, stroke: surface, 'stroke-width': 2 }));
      });
    }
    const heading = html('div', 'chart-tooltip-heading', slot.label);
    const rows = slot.values.slice().sort((leftValue, rightValue) => rightValue.value - leftValue.value).map(item => {
      const row = html('div', 'chart-tooltip-row');
      const key = html('span', 'chart-tooltip-key');
      key.style.background = item.color;
      row.append(key, html('strong', '', item.value.toLocaleString()), html('span', '', item.series.name));
      return row;
    });
    tooltip.replaceChildren(heading, ...rows);
    tooltip.classList.remove('hidden');
    const anchorX = pointerX ?? slot.position;
    const anchorY = pointerY ?? margin.top + 8;
    const frameWidth = frame.clientWidth || width;
    const tooltipWidth = tooltip.offsetWidth || 180;
    const leftPosition = anchorX + 14 + tooltipWidth > frameWidth ? anchorX - 14 - tooltipWidth : anchorX + 14;
    tooltip.style.left = `${Math.max(0, leftPosition)}px`;
    tooltip.style.top = `${Math.max(0, Math.min(anchorY, height - (tooltip.offsetHeight || 60)))}px`;
    live.textContent = `${slot.label}: ${slot.values.map(item => `${item.series.name} ${item.value.toLocaleString()}`).join(', ')}`;
  };
  const hide = () => {
    active = -1;
    crosshair.classList.add('hidden');
    focusDots.replaceChildren();
    tooltip.classList.add('hidden');
    markGroups.forEach(group => group.classList.remove('chart-slot-active'));
  };
  const nearest = (event: PointerEvent): number => {
    const bounds = chart.getBoundingClientRect();
    const scale = width / Math.max(1, bounds.width);
    const position = ((horizontal ? event.clientY - bounds.top : event.clientX - bounds.left)) * scale;
    let best = -1;
    let distance = Infinity;
    slots.forEach((slot, index) => {
      const gap = Math.abs(slot.position - position);
      if (gap < distance) {
        distance = gap;
        best = index;
      }
    });
    // Scatter points need the pointer within 24px of their x.
    return model.form === 'scatter' && distance > 24 ? -1 : best;
  };
  frame.addEventListener('pointermove', event => {
    const index = nearest(event);
    if (index < 0) return hide();
    const bounds = frame.getBoundingClientRect();
    show(index, event.clientX - bounds.left, event.clientY - bounds.top);
  });
  frame.addEventListener('pointerleave', hide);
  frame.addEventListener('blur', hide);
  frame.addEventListener('keydown', event => {
    const step = event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? -1 : 0;
    if (event.key === 'Escape') return hide();
    if (!step && event.key !== 'Home' && event.key !== 'End') return;
    event.preventDefault();
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? slots.length - 1 : Math.max(0, Math.min(slots.length - 1, (active < 0 ? (step > 0 ? -1 : slots.length) : active) + step));
    show(next);
  });

  if (model.notes.length) root.append(html('p', 'chart-notes', model.notes.join(' ')));
}

function chartDescription(model: ChartModel): string {
  const kind = model.form === 'line' ? 'Line chart' : model.form === 'area' ? 'Area chart' : model.form === 'column' ? 'Column chart'
    : model.form === 'bar' ? 'Bar chart' : 'Scatter chart';
  const series = model.series.length === 1 ? model.series[0]!.name : `${model.series.length} series: ${model.series.map(item => item.name).join(', ')}`;
  return `${kind} of ${series} by ${model.xTitle}`;
}

function logTicks(min: number, max: number): number[] {
  const ticks: number[] = [];
  for (let power = Math.floor(Math.log10(Math.max(min, 1e-12))); power <= Math.ceil(Math.log10(Math.max(max, 1))); power++) ticks.push(10 ** power);
  return ticks.length > 1 ? ticks : [1, 10];
}

/**
 * barPath draws a bar square at its baseline with a rounded data end;
 * gap trims the data end so stacked segments part by the surface.
 */
function barPath(horizontal: boolean, center: number, thickness: number, from: number, to: number, radius: number, gap: number): string {
  const direction = Math.sign(to - from) || 1;
  const end = to - direction * gap;
  const length = Math.abs(end - from);
  const r = Math.min(radius, thickness / 2, length);
  if (horizontal) {
    const top = center;
    const bottom = center + thickness;
    const tip = end;
    const back = tip - direction * r;
    return `M${from},${top}L${back},${top}Q${tip},${top} ${tip},${top + r}L${tip},${bottom - r}Q${tip},${bottom} ${back},${bottom}L${from},${bottom}Z`;
  }
  const leftEdge = center;
  const rightEdge = center + thickness;
  const tip = end;
  const back = tip - direction * r;
  return `M${leftEdge},${from}L${leftEdge},${back}Q${leftEdge},${tip} ${leftEdge + r},${tip}L${rightEdge - r},${tip}Q${rightEdge},${tip} ${rightEdge},${back}L${rightEdge},${from}Z`;
}
