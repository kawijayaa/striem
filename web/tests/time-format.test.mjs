import assert from 'node:assert/strict';
import { test } from 'node:test';
import { formatDatetime, formatInstant, isDatetimeText } from '../src/features/time-format.ts';

test('API datetimes are recognized and other text is not', () => {
  assert.equal(isDatetimeText('2026-08-05T05:49:00.000000000Z'), true);
  assert.equal(isDatetimeText('2026-08-05T05:49:00Z'), true);
  assert.equal(isDatetimeText('2026-08-05T05:49:00+07:00'), true);
  for (const value of ['2026-08-05', '05:49:00', 'host-2026-08-05T05:49:00Z', 42, null, '2026-13-45T99:99:99Z']) {
    assert.equal(isDatetimeText(value), false, String(value));
  }
});

test('UTC display keeps the stored precision without trailing zeros', () => {
  assert.equal(formatDatetime('2026-08-05T05:49:00.000000000Z', 'utc'), '2026-08-05 05:49:00 UTC');
  assert.equal(formatDatetime('2026-08-05T05:49:00.120000000Z', 'utc'), '2026-08-05 05:49:00.12 UTC');
  assert.equal(formatDatetime('2026-08-05T05:49:00.123456789Z', 'utc'), '2026-08-05 05:49:00.123456789 UTC');
  assert.equal(formatDatetime('2026-08-05T07:49:00+02:00', 'utc'), '2026-08-05 05:49:00 UTC');
  assert.equal(formatDatetime('not a time', 'utc'), 'not a time');
  assert.equal(formatInstant(new Date(Date.UTC(2024, 0, 1, 0, 0, 1, 500)), 'utc'), '2024-01-01 00:00:01.5 UTC');
});

test('local display converts the zone, names its offset and keeps sub-millisecond digits', () => {
  const previous = process.env.TZ;
  process.env.TZ = 'Asia/Jakarta';
  try {
    assert.equal(formatDatetime('2026-08-05T05:49:00.123456789Z', 'local'), '2026-08-05 12:49:00.123456789 UTC+07:00');
    assert.equal(formatDatetime('2026-08-05T23:00:00Z', 'local'), '2026-08-06 06:00:00 UTC+07:00');
  } finally {
    if (previous === undefined) delete process.env.TZ;
    else process.env.TZ = previous;
  }
});
