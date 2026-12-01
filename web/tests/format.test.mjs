import assert from 'node:assert/strict';
import { test } from 'node:test';
import { formatQuery } from '../src/kql/format.ts';

test('pipelines put each operator on its own line', () => {
  assert.equal(formatQuery('Telemetry | where host == "a" |project host,   score|take 5'),
    'Telemetry\n| where host == "a"\n| project host, score\n| take 5');
});

test('strings, verbatim strings and comments are kept exactly', () => {
  assert.equal(formatQuery('T | where msg == "a | b;  c" | where p == @"C:\\x|y" // keep | this\n| take 1'),
    'T\n| where msg == "a | b;  c"\n| where p == @"C:\\x|y" // keep | this\n| take 1');
  assert.equal(formatQuery("T | where s has 'x|y'"), "T\n| where s has 'x|y'");
  assert.equal(formatQuery('T | extend v = ```multi\n| line```'), 'T\n| extend v = ```multi\n| line```');
});

test('subqueries indent their pipes and let statements end their lines', () => {
  assert.equal(formatQuery('let x = 5; let t = T | where n > x; t | join (U | project k) on k'),
    'let x = 5;\nlet t = T\n| where n > x;\nt\n| join (U\n    | project k) on k');
});

test('queries separated by blank lines stay separate', () => {
  assert.equal(formatQuery('A | take 1\n\n\nB|count'), 'A\n| take 1\n\nB\n| count');
  assert.equal(formatQuery('   '), '');
});
