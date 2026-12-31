import { defineConfig, devices } from '@playwright/test';

/**
 * End-to-end tests (phase 2+). Runs against the Vite preview build by default, or against
 * E2E_BASE_URL (e.g. https://localhost through Nginx after `make up`).
 * Browsers are installed with `npx playwright install chromium` (not part of `npm ci`).
 */
const backend = Boolean(process.env.E2E_BASE_URL);

export default defineConfig({
  testDir: 'e2e',
  // Only the browser specs: `e2e/*.test.ts` are Vitest unit tests of the helpers (`npm test`).
  testMatch: '**/*.spec.ts',
  fullyParallel: true,
  // Against the whole system every test user comes from one address: login and register share the Nginx zone
  // yt_login (10 a minute, burst 5) and refresh is under the guest zone (CI-O-013). Parallel workers would all meet it at once and back off together, so
  // those runs take one worker. The helpers in e2e/support.ts wait on a 429: a register for its `Retry-After`, which
  // Nginx always sets to 60 s (up to 4 × 60 s per user), a reload 7 s (up to 4 × 7 s); 10 minutes cover two users.
  workers: backend ? 1 : undefined,
  timeout: backend ? 600_000 : 30_000,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? 'github' : 'list',
  use: {
    baseURL: process.env.E2E_BASE_URL ?? 'http://localhost:4173',
    ignoreHTTPSErrors: true,
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: process.env.E2E_BASE_URL
    ? undefined
    : { command: 'npm run build && npm run preview -- --port 4173', port: 4173, reuseExistingServer: true },
});
