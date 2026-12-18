import { defineConfig, devices } from '@playwright/test';

/**
 * End-to-end tests (phase 2+). Runs against the Vite preview build by default, or against
 * E2E_BASE_URL (e.g. https://localhost through Nginx after `make up`).
 * Browsers are installed with `npx playwright install chromium` (not part of `npm ci`).
 */
export default defineConfig({
  testDir: 'e2e',
  fullyParallel: true,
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
