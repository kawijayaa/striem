import assert from 'node:assert/strict';
import { test } from 'node:test';
import { parseLocalInput, parseStoredRange, presetRange, timeRangeLabel, timeRangeRequest, toLocalInput } from '../src/features/time-range.ts';

test('presets end just after the latest event rather than at the current time', () => {
  const range = presetRange('1h', '2024-01-01T12:00:00.000000000Z');
  assert.equal(range.end.toISOString(), '2024-01-01T12:00:00.001Z');
  assert.equal(range.start.toISOString(), '2024-01-01T11:00:00.001Z');
  assert.equal(timeRangeLabel(range), 'Last hour of data');
  assert.equal(presetRange('24h', 'garbage'), null);
  assert.deepEqual(timeRangeRequest(range), { start: '2024-01-01T11:00:00.001Z', end: '2024-01-01T12:00:00.001Z' });
  assert.equal(timeRangeRequest(null), undefined);
  assert.equal(timeRangeLabel(null), 'Set in query');
});

test('custom inputs read and write in the display time zone', () => {
  assert.equal(parseLocalInput('2024-01-01T10:20:30', 'utc').toISOString(), '2024-01-01T10:20:30.000Z');
  assert.equal(parseLocalInput('2024-01-01T10:20', 'utc').toISOString(), '2024-01-01T10:20:00.000Z');
  assert.equal(parseLocalInput('yesterday', 'utc'), null);
  assert.equal(toLocalInput(new Date('2024-01-01T10:20:30Z'), 'utc'), '2024-01-01T10:20:30');
  const previous = process.env.TZ;
  process.env.TZ = 'Asia/Jakarta';
  try {
    assert.equal(parseLocalInput('2024-01-01T17:20:30', 'local').toISOString(), '2024-01-01T10:20:30.000Z');
    assert.equal(toLocalInput(new Date('2024-01-01T10:20:30Z'), 'local'), '2024-01-01T17:20:30');
  } finally {
    if (previous === undefined) delete process.env.TZ;
    else process.env.TZ = previous;
  }
});

test('stored ranges are validated before use', () => {
  const range = parseStoredRange({ start: '2024-01-01T00:00:00Z', end: '2024-01-02T00:00:00Z', preset: '24h' });
  assert.equal(range.preset, '24h');
  assert.equal(parseStoredRange({ start: '2024-01-02T00:00:00Z', end: '2024-01-01T00:00:00Z' }), null);
  assert.equal(parseStoredRange({ start: 'x', end: 'y' }), null);
  assert.equal(parseStoredRange(null), null);
  assert.equal(parseStoredRange({ start: '2024-01-01T00:00:00Z', end: '2024-01-02T00:00:00Z', preset: 'evil' }).preset, 'custom');
});
