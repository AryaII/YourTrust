import { mkdirSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, test, type Page } from '@playwright/test';
import { USER } from '../src/test/users';
import { CASES, NOW, routesOf, type ScreenCase } from './cases';
import { installChromeStub, type ChromeStubInit } from './chromeStub';
import { answer, DEFAULT_ROUTES, isApiPath } from './router';

/**
 * One PNG per page and state into docs/screens/ (fixed names, overwritten each run). Run with `npm run screens` in
 * web/ or `make screens`; see playwright.screens.config.ts for the servers and the viewports.
 */
const OUT = resolve(dirname(fileURLToPath(import.meta.url)), '../../docs/screens');
const WEB = 'http://127.0.0.1:4183';
const EXT = 'http://127.0.0.1:4184';

/** The fixed guest id of the tests (src/test/anon.ts): the header shows 「访客 fedcba」 in every picture. */
const ANON_ID = 'fedcba00-0000-4000-8000-000000000000';
const REFRESH_TOKEN = 'refresh-1'; // gitleaks:allow
const PAGE_INFO = {
  url: 'https://www.example.com/news/2026/coffee-bones',
  title: '研究称：每天喝咖啡或影响骨骼健康',
  snippet: '一项新研究称，长期大量饮用咖啡可能与骨密度下降有关……',
};

mkdirSync(OUT, { recursive: true });

/** Answers every API call from the case's routes; collects the calls that had no route (missing fixtures). */
async function mockApi(page: Page, c: ScreenCase, missing: string[]) {
  const routes = { ...DEFAULT_ROUTES, ...routesOf(c) };
  await page.route(
    (url) => isApiPath(url.pathname),
    async (route) => {
      const req = route.request();
      const url = new URL(req.url());
      const origin = (await req.headerValue('origin')) ?? '*';
      // The side panel calls its API origin (VITE_API_BASE_URL, cross-origin), so the answers carry CORS headers.
      const cors = {
        'Access-Control-Allow-Origin': origin,
        'Access-Control-Allow-Credentials': 'true',
        'Access-Control-Allow-Headers': '*',
        'Access-Control-Allow-Methods': 'GET, POST, PUT, PATCH, DELETE, OPTIONS',
        'Access-Control-Expose-Headers': 'Retry-After',
      };
      // Playwright answers the CORS preflight of a routed page itself; this is only a fallback.
      if (req.method() === 'OPTIONS') return route.fulfill({ status: 204, headers: cors });
      let body: unknown;
      try {
        body = req.postDataJSON();
      } catch {
        body = req.postData();
      }
      const { reply, matched } = answer(routes, {
        method: req.method(),
        path: url.pathname,
        query: url.searchParams,
        body,
      });
      if (!matched) missing.push(`${req.method()} ${url.pathname}`);
      return route.fulfill({
        status: reply.status,
        headers: {
          ...cors,
          ...reply.headers,
          ...(reply.body === undefined ? {} : { 'Content-Type': 'application/json' }),
        },
        body: reply.body === undefined ? '' : JSON.stringify(reply.body),
      });
    },
  );
}

async function prepare(page: Page, c: ScreenCase) {
  await page.clock.setFixedTime(NOW);
  if (c.app === 'web') {
    await page.addInitScript(
      ({ anon, user }) => {
        localStorage.setItem('yt.anon_id', anon);
        // The website keeps only who is signed in; the refresh token is a cookie, played by the mocked refresh.
        if (user) localStorage.setItem('yt.session_user', user);
      },
      { anon: ANON_ID, user: c.signedIn ? USER.id : null },
    );
    return;
  }
  const init: ChromeStubInit = {
    tab: c.chrome?.tab ?? { id: 7, url: PAGE_INFO.url, title: PAGE_INFO.title },
    page: c.chrome?.page ?? PAGE_INFO,
    local: {
      'yt.anon_id': ANON_ID,
      ...(c.signedIn ? { 'yt.refresh_token': REFRESH_TOKEN, 'yt.refresh_token.user': USER.id } : {}),
      ...c.chrome?.local,
    },
  };
  await page.addInitScript(installChromeStub, init);
}

for (const c of CASES) {
  test(c.file, async ({ page }) => {
    const missing: string[] = [];
    await prepare(page, c);
    await mockApi(page, c, missing);
    await page.goto(`${c.app === 'web' ? WEB : EXT}${c.path}`);
    await expect(page.getByText(c.ready).first()).toBeVisible();
    if (c.act) await c.act(page);
    if (c.afterReady) await expect(page.getByText(c.afterReady).first()).toBeVisible();
    await page.waitForLoadState('networkidle');
    await page.evaluate(() => document.fonts.ready);
    // A call without a fixture is drawn as 「内容不存在」: name it, and keep the last good picture.
    expect(missing, `API calls without a fixture in ${c.file}`).toEqual([]);
    await page.screenshot({
      path: resolve(OUT, `${c.file}.png`),
      fullPage: true,
      animations: 'disabled',
      caret: 'hide',
    });
  });
}
