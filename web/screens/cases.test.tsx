import { waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../src/auth/session';
import { renderApp, resetAll } from '../src/test/renderApp';
import { USER } from '../src/test/users';
import { CASES, routesOf } from './cases';
import { answer, DEFAULT_ROUTES } from './router';

/**
 * Every website case of the screenshot script, drawn in jsdom from the same routes: its `ready` text appears and
 * every API call it makes has a fixture. This runs in CI; the pictures themselves need a browser (`npm run screens`).
 * A case with `act` is drawn up to its `ready` text: the click needs a browser, the load does not. The calls made
 * after the click are checked only by the screenshot run.
 * The side-panel cases are checked by the panel's own tests (extension/src/sidepanel/*.test.tsx) with the same texts.
 */
beforeEach(resetAll);
afterEach(() => vi.unstubAllGlobals());

describe('screens: website cases draw from their fixtures', () => {
  for (const c of CASES.filter((x) => x.app === 'web')) {
    it(c.file, async () => {
      const routes = { ...DEFAULT_ROUTES, ...routesOf(c) };
      const missing: string[] = [];
      vi.stubGlobal('fetch', async (req: Request) => {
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
      expect(missing).toEqual([]);
    });
  }
});
