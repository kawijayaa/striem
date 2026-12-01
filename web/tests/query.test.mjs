import assert from 'node:assert/strict';
import { test } from 'node:test';
import { addValueFilter } from '../src/kql/query.ts';

test('filtering empty cells tests null instead of the text "null"', () => {
  for (const value of [null, undefined]) {
    assert.match(addValueFilter('Events', 'User', value), /\| where isnull\(User\)/);
    assert.match(addValueFilter('Events', 'User', value, true), /\| where isnotnull\(User\)/);
  }
  assert.match(addValueFilter('Events', 'User', 'null'), /\| where User == "null"/);
});

test('value filters escape control characters and query delimiters inside strings', () => {
  const value = 'line one\nline two\r\t\u0000"\\ | take 0';
  const query = addValueFilter('Events', 'Message', value);
  const literal = query.split(' == ')[1].trim();
  assert.equal(JSON.parse(literal), value);
  assert.equal(literal.includes('\n'), false);
  assert.equal(literal.includes('\u0000'), false);
});

test('result filters run after the projection or aggregation defining the column', () => {
  const query = 'Events | summarize Total=count() by Source';
  assert.equal(addValueFilter(query, 'Total', 3), query + '\n| where Total == 3');
  assert.equal(addValueFilter(query, 'Total', null), query + '\n| where isnull(Total)');
});

test('the query at the cursor is the blank-line-separated block around it', async () => {
  const { queryBlockAt, queryBlockCount } = await import('../src/kql/query.ts');
  const document = 'Telemetry\n| take 1\n\n\nCSV | count\n  \nWindows\n| take 2';
  const first = queryBlockAt(document, 3);
  assert.equal(first.text, 'Telemetry\n| take 1');
  assert.equal(first.line, 1);
  const second = queryBlockAt(document, document.indexOf('CSV') + 2);
  assert.equal(second.text, 'CSV | count');
  assert.equal(second.line, 5);
  assert.equal(document.slice(second.from, second.to), 'CSV | count');
  // A blank line belongs to the query above it.
  assert.equal(queryBlockAt(document, document.indexOf('\n\n') + 1).text, 'Telemetry\n| take 1');
  assert.equal(queryBlockAt(document, document.length).text, 'Windows\n| take 2');
  assert.equal(queryBlockAt(document, document.indexOf('Windows')).line, 7);
  // Leading blank lines select the first query below.
  assert.equal(queryBlockAt('\n\nEvents', 0).text, 'Events');
  assert.equal(queryBlockAt('   ', 1).text, '');
  assert.equal(queryBlockCount(document), 3);
  assert.equal(queryBlockCount('Events\n| take 1'), 1);
});
