import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fieldFilterTarget, jsonFields, jsonPreview } from '../src/features/json-fields.ts';

test('rows flatten into column paths with KQL expressions for nested values', () => {
  const row = { host: 'alpha', score: 3, details: { action: 'login', nested: { ok: true }, 'user name': 'a"b' }, tags: ['a', 'b'], empty: null };
  const fields = jsonFields(row);
  assert.deepEqual(fields.map(field => [field.path, field.expression, field.nested]), [
    ['host', 'host', false],
    ['score', 'score', false],
    ['details.action', 'details.action', true],
    ['details.nested.ok', 'details.nested.ok', true],
    ['details.user name', 'details["user name"]', true],
    ['tags[0]', 'tags[0]', true],
    ['tags[1]', 'tags[1]', true],
    ['empty', 'empty', false],
  ]);
});

test('a dynamic cell flattens below its column name', () => {
  const fields = jsonFields({ action: 'logout', 'odd.key': 1 }, 'details');
  assert.deepEqual(fields.map(field => field.expression), ['details.action', 'details["odd.key"]']);
  assert.ok(fields.every(field => field.nested));
  assert.deepEqual(jsonFields(['x'], 'tags').map(field => field.expression), ['tags[0]']);
  assert.deepEqual(jsonFields({ 'Account Name': 'x' }).map(field => field.expression), ['["Account Name"]']);
});

test('pivots compare nested values as text and keep top-level columns typed', () => {
  assert.deepEqual(fieldFilterTarget({ path: 'score', expression: 'score', value: 3, nested: false }), { expression: 'score', value: 3 });
  assert.deepEqual(fieldFilterTarget({ path: 'd.ok', expression: 'd.ok', value: true, nested: true }), { expression: 'tostring(d.ok)', value: 'true' });
  assert.deepEqual(fieldFilterTarget({ path: 'd.n', expression: 'd.n', value: 7, nested: true }), { expression: 'tostring(d.n)', value: '7' });
  assert.deepEqual(fieldFilterTarget({ path: 'd.s', expression: 'd.s', value: 'x', nested: true }), { expression: 'tostring(d.s)', value: 'x' });
  assert.deepEqual(fieldFilterTarget({ path: 'd.z', expression: 'd.z', value: null, nested: true }), { expression: 'd.z', value: null });
});

test('previews are one line and bounded', () => {
  assert.equal(jsonPreview({ action: 'login' }), '{"action":"login"}');
  const long = jsonPreview({ text: 'x'.repeat(200) }, 20);
  assert.equal(long.length, 20);
  assert.ok(long.endsWith('…'));
  assert.equal(jsonPreview([1, 2]), '[1,2]');
});
