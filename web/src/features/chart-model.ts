import type { EventRow, QueryVisualization } from '../types';
import { isDatetimeText } from './time-format.ts';

/** How a render visualization is drawn. */
export type ChartForm = 'line' | 'area' | 'column' | 'bar' | 'scatter' | 'card';

export interface ChartPoint {
  /** Milliseconds for time axes, the number for numeric axes, the index for categories. */
  x: number;
  y: number;
}

export interface ChartSeries {
  name: string;
  points: ChartPoint[];
  /** Folded series beyond the palette are drawn in the neutral "Other" ink. */
  other?: boolean;
}

export interface ChartModel {
  form: ChartForm;
  xAxis: 'time' | 'number' | 'category';
  /** Category labels, indexed by x, for category axes. */
  categories: string[];
  series: ChartSeries[];
  stacked: 'none' | 'stacked' | 'stacked100';
  title?: string;
  xTitle: string;
  yTitle: string;
  yMin?: number;
  yMax?: number;
  xLog: boolean;
  yLog: boolean;
  legend: boolean;
  /** A short explanation shown under the chart, such as folded series. */
  notes: string[];
  /** For a card: the value and its column. */
  card?: { label: string; value: unknown };
}

export type ChartBuild = { model: ChartModel } | { unsupported: string };

/** The categorical palette holds eight hues; scatter charts validate only three. */
export const maxSeries = 8;
export const maxScatterSeries = 3;

const forms: Record<string, ChartForm> = {
  timechart: 'line', linechart: 'line', anomalychart: 'line',
  areachart: 'area', stackedareachart: 'area',
  columnchart: 'column', barchart: 'bar', piechart: 'bar',
  scatterchart: 'scatter', card: 'card',
};

function numberValue(value: unknown): number | null {
  if (typeof value === 'number') return Number.isFinite(value) ? value : null;
  if (typeof value === 'boolean') return value ? 1 : 0;
  // Integers beyond 2^53 arrive as decimal strings.
  if (typeof value === 'string' && /^-?\d+(\.\d+)?$/.test(value)) return Number(value);
  return null;
}

function isNumeric(rows: EventRow[], column: string): boolean {
  let seen = false;
  for (const row of rows) {
    const value = row[column];
    if (value === null || value === undefined) continue;
    if (typeof value !== 'number' && !(typeof value === 'string' && /^-?\d{16,}$/.test(value))) return false;
    seen = true;
  }
  return seen;
}

function isTime(rows: EventRow[], column: string): boolean {
  let seen = false;
  for (const row of rows) {
    const value = row[column];
    if (value === null || value === undefined) continue;
    if (!isDatetimeText(value)) return false;
    seen = true;
  }
  return seen;
}

function label(value: unknown): string {
  if (value === null || value === undefined) return '(empty)';
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

function stringProperty(properties: Record<string, unknown>, name: string): string | undefined {
  const value = properties[name];
  return typeof value === 'string' ? value : undefined;
}

function columnsProperty(properties: Record<string, unknown>, name: string): string[] | undefined {
  const value = properties[name];
  return Array.isArray(value) && value.every(item => typeof item === 'string') ? value as string[] : undefined;
}

/**
 * buildChart decides how a result is drawn, following Kusto's render rules:
 * the x column is xcolumn, else the first datetime column for time charts or
 * the first column; y columns are ycolumns, else the numeric columns; series
 * come from the series property, else the remaining text columns.
 */
export function buildChart(columns: string[], rows: EventRow[], visualization: QueryVisualization): ChartBuild {
  const form = forms[visualization.type];
  if (!form) return { unsupported: `Striem draws ${visualization.type} results as a table.` };
  const properties = visualization.properties ?? {};
  const notes: string[] = [];
  if (!rows.length) return { unsupported: 'There are no rows to chart.' };

  const title = stringProperty(properties, 'title');
  if (form === 'card') {
    const column = columns.find(name => numberValue(rows[0]?.[name]) !== null) ?? columns[0];
    if (!column) return { unsupported: 'There is no value to show as a card.' };
    return { model: {
      form, xAxis: 'category', categories: [], series: [], stacked: 'none', ...(title ? { title } : {}), xTitle: '', yTitle: '',
      xLog: false, yLog: false, legend: false, notes, card: { label: column, value: rows[0]?.[column] },
    } };
  }

  const timeChart = visualization.type === 'timechart' || visualization.type === 'anomalychart';
  let xColumn = stringProperty(properties, 'xcolumn');
  if (!xColumn) {
    xColumn = timeChart ? columns.find(column => isTime(rows, column)) : columns[0];
    if (!xColumn) return { unsupported: 'A time chart needs a datetime column; this result has none.' };
  }
  const xIsTime = isTime(rows, xColumn);
  const xIsNumber = !xIsTime && isNumeric(rows, xColumn);
  const categorical = form === 'column' || form === 'bar' || (!xIsTime && !xIsNumber);
  const xAxis: ChartModel['xAxis'] = categorical ? 'category' : xIsTime ? 'time' : 'number';
  if (form === 'scatter' && xAxis === 'category') return { unsupported: 'A scatter chart needs a numeric or datetime x column.' };

  const yColumns = (columnsProperty(properties, 'ycolumns') ?? columns.filter(column => column !== xColumn && isNumeric(rows, column)))
    .filter(column => column !== xColumn);
  if (!yColumns.length) return { unsupported: 'There is no numeric column to chart.' };
  const seriesColumns = columnsProperty(properties, 'series')
    ?? columns.filter(column => column !== xColumn && !yColumns.includes(column) && !isNumeric(rows, column) && !isTime(rows, column)
      && rows.some(row => typeof row[column] === 'string'));

  const categories: string[] = [];
  const categoryIndex = new Map<string, number>();
  const xValue = (row: EventRow): number | null => {
    const value = row[xColumn!];
    if (xAxis === 'time') return isDatetimeText(value) ? Date.parse(value) : null;
    if (xAxis === 'number') return numberValue(value);
    const key = label(value);
    let index = categoryIndex.get(key);
    if (index === undefined) {
      index = categories.length;
      categories.push(key);
      categoryIndex.set(key, index);
    }
    return index;
  };

  // Points per series, keyed by series name, in first-seen order.
  const grouped = new Map<string, Map<number, number>>();
  for (const row of rows) {
    const x = xValue(row);
    if (x === null) continue;
    const prefix = seriesColumns.map(column => label(row[column])).join(', ');
    for (const column of yColumns) {
      const y = numberValue(row[column]);
      if (y === null) continue;
      const name = prefix ? (yColumns.length > 1 ? `${prefix}: ${column}` : prefix) : column;
      let points = grouped.get(name);
      if (!points) grouped.set(name, points = new Map());
      points.set(x, (points.get(x) ?? 0) + y);
    }
  }
  if (!grouped.size) return { unsupported: 'There are no numeric values to chart.' };

  let series: ChartSeries[] = Array.from(grouped, ([name, points]) => ({
    name, points: Array.from(points, ([x, y]) => ({ x, y })).sort((left, right) => left.x - right.x),
  }));
  if (visualization.type === 'piechart') {
    // Bars compare slices more accurately than angles do.
    notes.push('Pie charts are drawn as bars, which compare slices more accurately.');
    if (series.length === 1) {
      const order = series[0]!.points.slice().sort((left, right) => right.y - left.y);
      const sortedCategories = order.map(point => categories[point.x]!);
      categories.splice(0, categories.length, ...sortedCategories);
      series = [{ name: series[0]!.name, points: order.map((point, index) => ({ x: index, y: point.y })) }];
    }
  }

  // Series beyond the palette fold into one neutral "Other" series, so a
  // hue is never generated or reused.
  const limit = form === 'scatter' ? maxScatterSeries : maxSeries;
  if (series.length > limit) {
    const ranked = series.slice().sort((left, right) => total(right) - total(left));
    const kept = new Set(ranked.slice(0, limit - 1).map(item => item.name));
    const folded = series.filter(item => !kept.has(item.name));
    const other = new Map<number, number>();
    folded.forEach(item => item.points.forEach(point => other.set(point.x, (other.get(point.x) ?? 0) + point.y)));
    series = [...series.filter(item => kept.has(item.name)), {
      name: `Other (${folded.length})`, other: true,
      points: Array.from(other, ([x, y]) => ({ x, y })).sort((left, right) => left.x - right.x),
    }];
    notes.push(`${folded.length} smaller series are combined as Other; the table lists every value.`);
  }

  if (properties.accumulate === true) {
    series = series.map(item => {
      let sum = 0;
      return { ...item, points: item.points.map(point => ({ x: point.x, y: sum += point.y })) };
    });
  }

  const kind = stringProperty(properties, 'kind');
  const stacked = visualization.type === 'stackedareachart' ? 'stacked'
    : kind === 'stacked' || kind === 'stacked100' ? kind : 'none';
  const yMin = numberValue(properties.ymin);
  const yMax = numberValue(properties.ymax);
  const yLog = properties.yaxis === 'log';
  if (yLog && stacked !== 'none') notes.push('Stacked charts use a linear axis.');
  const model: ChartModel = {
    form, xAxis, categories, series, stacked,
    ...(title ? { title } : {}),
    xTitle: stringProperty(properties, 'xtitle') ?? xColumn,
    yTitle: stringProperty(properties, 'ytitle') ?? (yColumns.length === 1 ? yColumns[0]! : ''),
    ...(yMin === null ? {} : { yMin }),
    ...(yMax === null ? {} : { yMax }),
    xLog: properties.xaxis === 'log' && xAxis === 'number',
    yLog: yLog && stacked === 'none',
    legend: properties.legend !== 'hidden' && series.length > 1,
    notes,
  };
  return { model };
}

function total(series: ChartSeries): number {
  return series.points.reduce((sum, point) => sum + Math.abs(point.y), 0);
}

/** niceTicks returns about count round tick values covering min..max. */
export function niceTicks(min: number, max: number, count = 5): number[] {
  if (!Number.isFinite(min) || !Number.isFinite(max)) return [0];
  if (min === max) {
    const pad = Math.abs(min) || 1;
    min -= pad;
    max += pad;
  }
  const rough = (max - min) / Math.max(1, count);
  const magnitude = 10 ** Math.floor(Math.log10(rough));
  const step = [1, 2, 2.5, 5, 10].map(factor => factor * magnitude).find(candidate => candidate >= rough) ?? 10 * magnitude;
  const first = Math.floor(min / step) * step;
  const ticks: number[] = [];
  for (let value = first; value <= max + step * 1e-9; value += step) ticks.push(Number(value.toPrecision(12)));
  if (ticks[ticks.length - 1]! < max) ticks.push(Number((ticks[ticks.length - 1]! + step).toPrecision(12)));
  return ticks;
}

/** compactNumber writes axis values: in full under 10,000, compact above. */
export function compactNumber(value: number): string {
  const absolute = Math.abs(value);
  if (absolute < 10_000) return Number(value.toPrecision(6)).toLocaleString('en-US');
  for (const [size, suffix] of [[1e12, 'T'], [1e9, 'B'], [1e6, 'M'], [1e3, 'K']] as const) {
    if (absolute >= size) return `${Number((value / size).toPrecision(3))}${suffix}`;
  }
  return String(value);
}
