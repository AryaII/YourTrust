import { waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../src/auth/session';
import { renderApp, resetAll } from '../src/test/renderApp';
import { USER } from '../src/test/users';
import { CASES, NOW, routesOf } from './cases';
import { answer, DEFAULT_ROUTES } from './router';

/**
 * Every website case of the screenshot script, drawn in jsdom from the same routes: its `ready` text appears and
 * every API call it makes has a fixture. This runs in CI; the pictures themselves need a browser (`npm run screens`).
 * A case with `act` is drawn up to its `ready` text: the click needs a browser, the load does not. The calls made
 * after the click are checked only by the screenshot run.
 * The side-panel cases are checked by the panel's own tests (extension/src/sidepanel/*.test.tsx) with the same texts.
 */
beforeEach(() => {
  resetAll();
  // The screenshot run fixes the clock at NOW (`page.clock.setFixedTime`); here only Date is faked, timers stay real.
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(NOW);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('screens: website cases draw from their fixtures', () => {
  for (const c of CASES.filter((x) => x.app === 'web')) {
    it(c.file, async () => {
      const routes = { ...DEFAULT_ROUTES, ...routesOf(c) };
      const missing: string[] = [];
      let calls = 0;
      let pending = 0;
      vi.stubGlobal('fetch', async (req: Request) => {
        calls += 1;
        pending += 1;
        // decremented on the next macrotask, after the caller has read the answer
        setTimeout(() => (pending -= 1), 0);
        const url = new URL(req.url);
        const text = req.method === 'GET' ? '' : await req.text();
        const { reply, matched } = answer(routes, {
          method: req.method,
          path: url.pathname,
          query: url.searchParams,
          body: text ? (JSON.parse(text) as unknown) : undefined,
        });
        if (!matched) missing.push(`${req.method} ${url.pathname}`);
        return new Response(reply.body === undefined ? null : JSON.stringify(reply.body), {
          status: reply.status,
          headers: { 'Content-Type': 'application/json', ...reply.headers },
        });
      });
      if (c.signedIn) {
        localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
        localStorage.setItem(SESSION_USER_KEY, USER.id);
      }
      renderApp(c.path);
      await waitFor(() => expect(document.body.textContent).toMatch(c.ready), { timeout: 10_000 });
      // the signed-in pages show the user's nickname, the guest pages do not
      await waitFor(() =>
        c.signedIn
          ? expect(document.body.textContent).toContain(USER.nickname)
          : expect(document.body.textContent).not.toContain(USER.nickname),
      );
      // Like Playwright's networkidle: a query enabled by another one's answer starts after the ready text.
      // Wait until no call is in flight and none started in the last 50 ms (bounded: a poll is minutes apart).
      for (let round = 0; round < 20; round += 1) {
        const before = calls;
        await waitFor(() => expect(pending).toBe(0));
        await new Promise((r) => setTimeout(r, 50));
        if (calls === before && pending === 0) break;
      }
      expect(missing).toEqual([]);
    });
  }
});
