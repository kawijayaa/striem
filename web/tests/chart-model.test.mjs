import assert from 'node:assert/strict';
import { test } from 'node:test';
import { buildChart, compactNumber, niceTicks } from '../src/features/chart-model.ts';

const times = ['2024-01-01T00:00:00.000000000Z', '2024-01-01T01:00:00.000000000Z'];

test('time charts plot numeric columns over the first datetime column', () => {
  const rows = [{ TimeGenerated: times[1], count_: 3 }, { TimeGenerated: times[0], count_: 5 }];
  const { model } = buildChart(['TimeGenerated', 'count_'], rows, { type: 'timechart' });
  assert.equal(model.form, 'line');
  assert.equal(model.xAxis, 'time');
  assert.deepEqual(model.series.map(series => series.name), ['count_']);
  assert.deepEqual(model.series[0].points.map(point => point.y), [5, 3]);
  assert.equal(model.legend, false);
  assert.equal(model.yTitle, 'count_');
});

test('text columns split series, and ycolumns, series and titles are honored', () => {
  const rows = [
    { TimeGenerated: times[0], host: 'a', n: 1, m: 9 }, { TimeGenerated: times[0], host: 'b', n: 2, m: 9 },
    { TimeGenerated: times[1], host: 'a', n: 3, m: 9 },
  ];
  const { model } = buildChart(['TimeGenerated', 'host', 'n', 'm'], rows, { type: 'timechart', properties: { ycolumns: ['n'], title: 'Logons', ytitle: 'Count' } });
  assert.deepEqual(model.series.map(series => [series.name, series.points.length]), [['a', 2], ['b', 1]]);
  assert.equal(model.title, 'Logons');
  assert.equal(model.yTitle, 'Count');
  assert.equal(model.legend, true);
  assert.equal(buildChart(['TimeGenerated', 'host', 'n'], rows, { type: 'timechart', properties: { legend: 'hidden' } }).model.legend, false);
});

test('column and pie charts use categories; pies become sorted bars', () => {
  const rows = [{ host: 'a', n: 1 }, { host: 'b', n: 5 }, { host: 'c', n: 3 }];
  const column = buildChart(['host', 'n'], rows, { type: 'columnchart', properties: { kind: 'stacked' } }).model;
  assert.equal(column.form, 'column');
  assert.equal(column.stacked, 'stacked');
  assert.deepEqual(column.categories, ['a', 'b', 'c']);
  const pie = buildChart(['host', 'n'], rows, { type: 'piechart' }).model;
  assert.equal(pie.form, 'bar');
  assert.deepEqual(pie.categories, ['b', 'c', 'a']);
  assert.match(pie.notes[0], /drawn as bars/);
});

test('series beyond the palette fold into a neutral Other series', () => {
  const rows = Array.from({ length: 12 }, (_, index) => ({ TimeGenerated: times[0], host: `h${index}`, n: index + 1 }));
  const { model } = buildChart(['TimeGenerated', 'host', 'n'], rows, { type: 'timechart' });
  assert.equal(model.series.length, 8);
  const other = model.series.at(-1);
  assert.equal(other.other, true);
  assert.equal(other.name, 'Other (5)');
  assert.equal(other.points[0].y, 1 + 2 + 3 + 4 + 5);
  const scatter = buildChart(['x', 'host', 'n'], rows.map((row, index) => ({ x: index, host: row.host, n: row.n })), { type: 'scatterchart' }).model;
  assert.equal(scatter.series.length, 3);
});

test('accumulate, cards and unchartable results', () => {
  const rows = [{ TimeGenerated: times[0], n: 2 }, { TimeGenerated: times[1], n: 3 }];
  assert.deepEqual(buildChart(['TimeGenerated', 'n'], rows, { type: 'timechart', properties: { accumulate: true } }).model.series[0].points.map(point => point.y), [2, 5]);
  assert.deepEqual(buildChart(['Total'], [{ Total: 42 }], { type: 'card' }).model.card, { label: 'Total', value: 42 });
  assert.match(buildChart(['host'], [{ host: 'a' }], { type: 'columnchart' }).unsupported, /numeric/);
  assert.match(buildChart(['host', 'n'], [{ host: 'a', n: 1 }], { type: 'timechart' }).unsupported, /datetime/);
  assert.match(buildChart(['a'], [{ a: 1 }], { type: 'treemap' }).unsupported, /table/);
  assert.match(buildChart(['a'], [], { type: 'timechart' }).unsupported, /no rows/);
});

test('axis ticks are round and compact past ten thousand', () => {
  assert.deepEqual(niceTicks(0, 9), [0, 2, 4, 6, 8, 10]);
  assert.deepEqual(niceTicks(0, 1000, 4), [0, 250, 500, 750, 1000]);
  assert.deepEqual(niceTicks(5, 5).length > 1, true);
  assert.equal(compactNumber(9999), '9,999');
  assert.equal(compactNumber(25000), '25K');
  assert.equal(compactNumber(1500000), '1.5M');
});
