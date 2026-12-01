import { formatInstant } from './time-format.ts';
import type { TimeZoneMode } from './time-format.ts';

/** A range every table in the query is limited to: start inclusive, end exclusive. */
export interface QueryTimeRange {
  start: Date;
  end: Date;
  /** Which choice produced it, so the label stays short. */
  preset: 'custom' | '1h' | '24h' | '7d';
}

const presetDurations = { '1h': 3_600_000, '24h': 86_400_000, '7d': 604_800_000 } as const;
const presetLabels = { custom: 'Custom', '1h': 'Last hour of data', '24h': 'Last 24 hours of data', '7d': 'Last 7 days of data' } as const;

/**
 * presetRange ends a preset just after the latest event: CTF data is
 * usually far from now, so ranges relative to the clock would be empty.
 */
export function presetRange(preset: '1h' | '24h' | '7d', latestEvent: string): QueryTimeRange | null {
  const latest = Date.parse(latestEvent);
  if (Number.isNaN(latest)) return null;
  const end = latest + 1;
  return { start: new Date(end - presetDurations[preset]), end: new Date(end), preset };
}

/** parseLocalInput reads a datetime-local value in the display time zone. */
export function parseLocalInput(value: string, mode: TimeZoneMode): Date | null {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d{1,3})?)?$/.test(value)) return null;
  const date = new Date(mode === 'utc' ? `${value}Z` : value);
  return Number.isNaN(date.getTime()) ? null : date;
}

/** toLocalInput writes a datetime-local value in the display time zone. */
export function toLocalInput(date: Date, mode: TimeZoneMode): string {
  const shifted = mode === 'utc' ? date : new Date(date.getTime() - date.getTimezoneOffset() * 60_000);
  return shifted.toISOString().slice(0, 19);
}

export function timeRangeLabel(range: QueryTimeRange | null): string {
  return range ? presetLabels[range.preset] : 'Set in query';
}

export function timeRangeDescription(range: QueryTimeRange, mode: TimeZoneMode): string {
  return `${formatInstant(range.start, mode)} to ${formatInstant(range.end, mode)}`;
}

/** The request field the query API takes. */
export function timeRangeRequest(range: QueryTimeRange | null): { start: string; end: string } | undefined {
  return range ? { start: range.start.toISOString(), end: range.end.toISOString() } : undefined;
}

/** parseStoredRange restores a range saved in local storage or a link. */
export function parseStoredRange(value: unknown): QueryTimeRange | null {
  if (!value || typeof value !== 'object') return null;
  const record = value as Record<string, unknown>;
  const start = typeof record.start === 'string' ? new Date(record.start) : null;
  const end = typeof record.end === 'string' ? new Date(record.end) : null;
  const preset = record.preset === '1h' || record.preset === '24h' || record.preset === '7d' ? record.preset : 'custom';
  if (!start || !end || Number.isNaN(start.getTime()) || Number.isNaN(end.getTime()) || start >= end) return null;
  return { start, end, preset };
}
