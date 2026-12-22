import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: './e2e',
  fullyParallel: false,
  workers: 1,
  timeout: 30000,
  reporter: 'list',
  use: {
    baseURL: 'http://127.0.0.1:18091',
    viewport: { width: 1440, height: 900 },
    screenshot: 'only-on-failure',
    trace: 'retain-on-failure',
  },
  webServer: [
    { command: 'node e2e/server.mjs 18091', url: 'http://127.0.0.1:18091/api/ready', timeout: 120000 },
    // The same deployment behind an access key, for access.spec.ts.
    {
      command: 'node e2e/server.mjs 18092', url: 'http://127.0.0.1:18092/api/ready', timeout: 120000,
      env: { STRIEM_ACCESS_KEY: 'browser-test-access-key' },
    },
  ],
});
