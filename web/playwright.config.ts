import { defineConfig, devices } from '@playwright/test';

/**
 * End-to-end tests (phase 2+). Runs against the Vite preview build by default, or against
 * E2E_BASE_URL (e.g. https://localhost through Nginx after `make up`).
 * Browsers are installed with `npx playwright install chromium` (not part of `npm ci`).
 */
const backend = Boolean(process.env.E2E_BASE_URL);

export default defineConfig({
  testDir: 'e2e',
  fullyParallel: true,
  // Against the whole system every test user comes from one address, and login, register and refresh share the
  // Nginx zone yt_login (10 a minute, burst 5). Parallel workers would all meet it at once and back off together, so
  // those runs take one worker; the helpers in e2e/support.ts wait 7 s on a 429, so a test needs more than 30 s.
  workers: backend ? 1 : undefined,
  timeout: backend ? 180_000 : 30_000,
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
