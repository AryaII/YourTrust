import { defineConfig, devices } from '@playwright/test';

/**
 * Screenshots for the owner's comparison with the design prototype (docs/prototype): `npm run screens` here, or
 * `make screens` at the root. Builds the website and the side panel, serves both with `vite preview`, answers the API
 * from screens/cases.ts and writes docs/screens/<case>.png. Needs a Playwright Chromium
 * (`npx playwright install --with-deps chromium`); not part of CI yet.
 *
 * Viewports: the website at 1280 px (the prototype's page width), the side panel at 400 px (`Main.dc.html`).
 * Pictures are full-page, so the height grows with the content.
 */
const shared = {
  ...devices['Desktop Chrome'],
  deviceScaleFactor: 1,
  locale: 'zh-CN',
  timezoneId: 'Asia/Shanghai',
  colorScheme: 'light' as const,
};

export default defineConfig({
  testDir: 'screens',
  testMatch: '**/screens.spec.ts',
  fullyParallel: true,
  retries: 0,
  reporter: 'list',
  timeout: 30_000,
  use: { trace: 'off' },
  projects: [
    { name: 'web', grep: /\bweb-/, use: { ...shared, viewport: { width: 1280, height: 800 } } },
    { name: 'ext', grep: /\bext-/, use: { ...shared, viewport: { width: 400, height: 800 } } },
  ],
  webServer: [
    {
      command: 'npm run build && npm run preview -- --host 127.0.0.1 --port 4183 --strictPort',
      url: 'http://127.0.0.1:4183/',
      reuseExistingServer: false,
      timeout: 180_000,
    },
    {
      command: 'npm run build && npx vite preview --host 127.0.0.1 --port 4184 --strictPort',
      cwd: '../extension',
      url: 'http://127.0.0.1:4184/sidepanel.html',
      reuseExistingServer: false,
      timeout: 180_000,
    },
  ],
});
