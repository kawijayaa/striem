// Fails when the built interface exceeds its size budgets: initial
// JavaScript 120 KiB gzipped and fonts 80 KiB. The CSS size is reported only.
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { gunzipSync } from 'node:zlib';

const dist = new URL('../dist/', import.meta.url).pathname;
const html = readFileSync(dist + 'index.html', 'utf8');
const sum = files => files.reduce((n, f) => n + statSync(f).size, 0);
const assets = readdirSync(dist + 'assets');
// Scripts the page loads at start; lazily imported chunks such as vim are not counted.
const initial = [...html.matchAll(/(?:src|href)="\/assets\/([^"]+\.js)"/g)].map(m => `${dist}assets/${m[1]}.gz`);
const css = assets.filter(a => a.endsWith('.css.gz')).reduce((n, a) => n + gunzipSync(readFileSync(`${dist}assets/${a}`)).length, 0);
const fonts = sum(readdirSync(dist + 'fonts').map(f => `${dist}fonts/${f}`));
const js = sum(initial);
const checks = [['initial JavaScript, gzipped', js, 120 * 1024], ['fonts', fonts, 80 * 1024]];
console.log(`CSS, minified: ${css} bytes`);
let failed = false;
for (const [name, size, budget] of checks) {
  console.log(`${name}: ${size} bytes (budget ${budget})`);
  if (size > budget || (name.startsWith('initial') && !initial.length)) failed = true;
}
process.exit(failed ? 1 : 0);
