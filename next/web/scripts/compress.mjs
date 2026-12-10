// Replaces built scripts and styles with gzip files, which the server sends
// as they are, keeping the binary small.
import { readdirSync, readFileSync, unlinkSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { constants, gzipSync } from 'node:zlib';

const dir = new URL('../dist/assets/', import.meta.url).pathname;
for (const name of readdirSync(dir)) {
  if (!/\.(js|css)$/.test(name)) continue;
  const path = join(dir, name);
  const data = readFileSync(path);
  writeFileSync(path + '.gz', gzipSync(data, { level: constants.Z_BEST_COMPRESSION }));
  unlinkSync(path);
  console.log(`${name}: ${data.length} bytes, ${gzipSync(data, { level: 9 }).length} gzipped`);
}
