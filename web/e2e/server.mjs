// Starts a v2 server on a small prepared deployment for the browser tests.
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { execFileSync, spawn } from 'node:child_process';

const port = process.argv[2] || '18091';
const directory = mkdtempSync(join(tmpdir(), 'striem-v2-browser-'));
const dataDir = join(directory, 'data');
mkdirSync(dataDir);
const records = [
  { ts: '2024-01-01T00:00:00Z', host: 'alpha', score: 3, user: null, details: { action: 'login', nested: { ok: true } }, tags: ['a', 'b'] },
  { ts: '2024-01-01T00:10:00Z', host: 'beta', score: 1, user: 'alice', details: { action: 'logout' }, tags: ['b'] },
  { ts: '2024-01-01T00:20:00Z', host: 'gamma', score: 2, user: 'bob', details: { action: '<img src=x onerror="window.injected=1">' }, tags: [] },
];
writeFileSync(join(directory, 'events.ndjson'), records.map(r => JSON.stringify(r)).join('\n'));
writeFileSync(join(directory, 'config.yaml'), `challengeName: Browser test
flag: flag{v2_browser}
submissionCooldown: 200ms
questions:
  - id: host
    title: Identify the first host
    prompt: Which host has score 3?
    acceptedAnswers: [alpha]
  - id: user
    title: Identify the user
    prompt: Which user logged out?
    acceptedAnswers: [alice]
datasets:
  - name: Telemetry
    table: Telemetry
    path: events.ndjson
    source: browser
    timestampPath: ts
`);
const binary = join(directory, 'striem');
execFileSync('go', ['build', '-o', binary, './cmd/striem'], { cwd: new URL('../..', import.meta.url).pathname, stdio: 'inherit', env: { ...process.env, CGO_ENABLED: '0' } });
const server = spawn(binary, {
  stdio: 'inherit',
  env: { ...process.env, STRIEM_CONFIG: join(directory, 'config.yaml'), STRIEM_DATA_DIR: dataDir, STRIEM_ADDR: `127.0.0.1:${port}` },
});
const stop = () => {
  server.kill('SIGTERM');
  rmSync(directory, { recursive: true, force: true });
};
process.on('SIGINT', () => { stop(); process.exit(0); });
process.on('SIGTERM', () => { stop(); process.exit(0); });
server.on('exit', code => { rmSync(directory, { recursive: true, force: true }); process.exit(code ?? 0); });
