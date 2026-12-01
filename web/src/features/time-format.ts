/** Whether result times show in UTC, as stored, or the browser's time zone. */
export type TimeZoneMode = 'utc' | 'local';

const isoDatetime = /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:?\d{2})$/;

/** isDatetimeText reports whether value is an ISO 8601 datetime, as the API sends datetimes. */
export function isDatetimeText(value: unknown): value is string {
  return typeof value === 'string' && isoDatetime.test(value) && !Number.isNaN(Date.parse(value));
}

/**
 * formatDatetime shows an API datetime as "2026-08-05 05:49:00.123 UTC",
 * trimming fractional zeros but keeping sub-millisecond digits. Local mode
 * converts to the browser's zone and names its offset.
 */
export function formatDatetime(value: string, mode: TimeZoneMode): string {
  const match = isoDatetime.exec(value);
  if (!match) return value;
  const fraction = (match[3] ?? '').replace(/0+$/, '');
  if (mode === 'utc' && match[4] === 'Z') {
    return `${match[1]} ${match[2]}${fraction ? `.${fraction}` : ''} UTC`;
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  // Zone offsets are whole minutes, so digits past the millisecond carry over.
  const extra = (match[3] ?? '').slice(3).replace(/0+$/, '');
  const milliseconds = date.getMilliseconds();
  const fractionText = milliseconds || extra
    ? `.${String(milliseconds).padStart(3, '0')}${extra}`.replace(/0+$/, '') : '';
  const pad = (number: number) => String(number).padStart(2, '0');
  if (mode === 'utc') {
    return `${date.getUTCFullYear()}-${pad(date.getUTCMonth() + 1)}-${pad(date.getUTCDate())} `
      + `${pad(date.getUTCHours())}:${pad(date.getUTCMinutes())}:${pad(date.getUTCSeconds())}${fractionText} UTC`;
  }
  const offset = -date.getTimezoneOffset();
  const zone = `UTC${offset >= 0 ? '+' : '-'}${pad(Math.floor(Math.abs(offset) / 60))}:${pad(Math.abs(offset) % 60)}`;
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} `
    + `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}${fractionText} ${zone}`;
}

/** formatInstant formats a Date, such as a timeline boundary, in mode. */
export function formatInstant(date: Date, mode: TimeZoneMode): string {
  return formatDatetime(date.toISOString(), mode);
}
