import type { Page } from '@playwright/test';
import { describe, expect, it, vi } from 'vitest';
import { describePage, expectOnPage, pathShape, watchPage } from './support';

/**
 * The parts of the failure description that need no browser (owner brief 2027-01-01, item 1). The browser parts run
 * on the host with the specs.
 */
describe('e2e page description', () => {
  it('pathShape replaces ULIDs and numbers and drops the query', () => {
    expect(pathShape('https://localhost:8443/api/v1/bounties/01JF000000000000000000000A/ratings?x=1')).toBe(
      '/api/v1/bounties/:id/ratings',
    );
    expect(pathShape('https://localhost:8443/claims/01JF000000000000000000000B')).toBe('/claims/:id');
    expect(pathShape('https://localhost:8443/?q=some+keyword')).toBe('/');
    expect(pathShape('https://localhost:8443/api/v1/notifications/42')).toBe('/api/v1/notifications/:n');
    expect(pathShape('about:blank')).toBe('blank');
    expect(pathShape('not a url')).toBe('(not a URL)');
  });

  // A page whose every probe fails (closed, crashed): the description says so and never throws.
  const broken = (() => {
    const fail = () => Promise.reject(new Error('Target page, context or browser has been closed'));
    const locator = {
      first: () => locator,
      nth: () => locator,
      isVisible: fail,
      count: fail,
      innerText: fail,
    };
    return {
      url: () => 'https://localhost:8443/bounties/01JF000000000000000000000A?tab=x',
      getByTestId: () => locator,
      context: () => ({ cookies: fail }),
      evaluate: fail,
    } as unknown as Page;
  })();

  it('describePage of a page that cannot be read says what it could not read', async () => {
    const d = await describePage(broken);
    expect(d).toContain('url /bounties/:id');
    expect(d).not.toContain('tab=x');
    expect(d).toContain('page not readable (Target page, context or browser has been closed)');
    expect(d).toContain('failed requests: not watched');
    expect(d).toContain('yt_rt cookie unknown');
  });

  it('expectOnPage keeps the assertion message and adds what the page showed', async () => {
    const original = new Error('expect(locator).toHaveText(expected) failed');
    const err = await expectOnPage(broken, () => Promise.reject(original)).catch((e: unknown) => e);
    // The same error object, so Playwright still reports the spec line and the matcher's details.
    expect(err).toBe(original);
    expect(original.message.startsWith('expect(locator).toHaveText(expected) failed')).toBe(true);
    expect(original.message).toContain('What the page showed: url /bounties/:id');
    // The stack's head carries the description before the first frame; the frames stay.
    const stack = original.stack ?? '';
    expect(stack.indexOf('What the page showed')).toBeGreaterThan(-1);
    expect(stack.indexOf('What the page showed')).toBeLessThan(stack.indexOf('\n    at '));
  });

  it('watchPage lists a script chunk that answered 429 and an API error with its code', async () => {
    const handlers = new Map<string, ((x: unknown) => void)[]>();
    const page = {
      ...(broken as unknown as Record<string, unknown>),
      on: (event: string, fn: (x: unknown) => void) => {
        handlers.set(event, [...(handlers.get(event) ?? []), fn]);
      },
    } as unknown as Page;
    const fire = (event: string, x: unknown) => handlers.get(event)?.forEach((fn) => fn(x));
    const request = (method: string, type: string, url: string, error?: string) => ({
      method: () => method,
      resourceType: () => type,
      url: () => url,
      failure: () => (error ? { errorText: error } : null),
    });
    const response = (status: number, type: string, url: string, body: unknown) => ({
      status: () => status,
      url: () => url,
      request: () => request('GET', type, url),
      json: () => Promise.resolve(body),
    });
    const base = 'https://localhost:8443';
    watchPage(page);
    fire('response', response(200, 'script', `${base}/assets/ok-AbC.js`, null));
    fire('response', response(429, 'script', `${base}/assets/useBreakpoint-C4HYjN9b.js`, null));
    fire(
      'response',
      response(503, 'fetch', `${base}/api/v1/claims/01JF000000000000000000000A/ai-summary`, {
        code: 'SERVICE_UNAVAILABLE',
        message: 'x',
      }),
    );
    // A load cancels the old document's open requests: an asset cancelled that way is not a failure, an API call is.
    fire('requestfailed', request('GET', 'stylesheet', `${base}/assets/old.css`, 'net::ERR_ABORTED'));
    fire('requestfailed', request('POST', 'fetch', `${base}/api/v1/auth/refresh`, 'net::ERR_ABORTED'));
    fire('requestfailed', request('GET', 'stylesheet', `${base}/assets/a.css`, 'net::ERR_CONNECTION_RESET'));
    fire('requestfailed', request('GET', 'image', 'data:image/png;base64,AAAA', 'net::ERR_FAILED'));
    await new Promise((r) => setTimeout(r, 0));
    const d = await describePage(page);
    expect(d).toContain(
      'failed requests: [GET /assets/useBreakpoint-C4HYjN9b.js 429 (script), ' +
        'GET /api/v1/claims/:id/ai-summary 503 SERVICE_UNAVAILABLE, ' +
        'POST /api/v1/auth/refresh failed(net::ERR_ABORTED), ' +
        'GET /assets/a.css failed(net::ERR_CONNECTION_RESET) (stylesheet)]',
    );
    expect(d).not.toContain('ok-AbC');
    expect(d).not.toContain('old.css');
    expect(d).not.toContain('base64');
  });

  it('describePage lists the requests still open, longest first, with how long they have run', async () => {
    const handlers = new Map<string, ((x: unknown) => void)[]>();
    const page = {
      ...(broken as unknown as Record<string, unknown>),
      on: (event: string, fn: (x: unknown) => void) => {
        handlers.set(event, [...(handlers.get(event) ?? []), fn]);
      },
    } as unknown as Page;
    const fire = (event: string, x: unknown) => handlers.get(event)?.forEach((fn) => fn(x));
    const request = (method: string, type: string, url: string) => ({
      method: () => method,
      resourceType: () => type,
      url: () => url,
      failure: () => ({ errorText: 'net::ERR_ABORTED' }),
    });
    const base = 'https://localhost:8443';
    const now = vi.spyOn(Date, 'now');
    try {
      watchPage(page);
      const vote = request('POST', 'fetch', `${base}/api/v1/claims/01JF000000000000000000000A/votes`);
      const detail = request('GET', 'fetch', `${base}/api/v1/claims/01JF000000000000000000000A`);
      const done = request('GET', 'fetch', `${base}/api/v1/me`);
      const cut = request('GET', 'fetch', `${base}/api/v1/notifications`);
      const chunk = request('GET', 'script', `${base}/assets/VotePanel-x1.js?v=1`);
      now.mockReturnValue(1_000);
      fire('request', vote);
      fire('request', request('GET', 'image', 'data:image/png;base64,AAAA'));
      now.mockReturnValue(2_000);
      fire('request', done);
      fire('request', cut);
      fire('request', chunk);
      now.mockReturnValue(3_500);
      fire('request', detail);
      fire('response', { status: () => 200, url: () => detail.url(), request: () => detail });
      fire('requestfinished', done);
      fire('requestfailed', cut);
      now.mockReturnValue(7_250);
      const d = await describePage(page);
      expect(d).toContain(
        'requests still open: [POST /api/v1/claims/:id/votes for 6.3 s, ' +
          'GET /assets/VotePanel-x1.js (script) for 5.3 s, ' +
          'GET /api/v1/claims/:id for 3.8 s, headers received (200), body not finished]',
      );
      expect(d).not.toContain('/api/v1/me');
      expect(d).not.toContain('base64');
      expect(d).not.toContain('v=1');
    } finally {
      now.mockRestore();
    }
  });

  it('a redirect hop that finished leaves only the next hop open; a closed page has none open', async () => {
    const handlers = new Map<string, ((x: unknown) => void)[]>();
    const page = {
      ...(broken as unknown as Record<string, unknown>),
      on: (event: string, fn: (x: unknown) => void) => {
        handlers.set(event, [...(handlers.get(event) ?? []), fn]);
      },
    } as unknown as Page;
    const fire = (event: string, x: unknown) => handlers.get(event)?.forEach((fn) => fn(x));
    const request = (url: string) => ({
      method: () => 'GET',
      resourceType: () => 'fetch',
      url: () => url,
      failure: () => null,
    });
    watchPage(page);
    // Playwright: the redirected request gets `response` and `requestfinished`, the next hop is a new request.
    const first = request('https://localhost:8443/api/v1/old');
    const next = request('https://localhost:8443/api/v1/new');
    fire('request', first);
    fire('response', { status: () => 302, url: () => first.url(), request: () => first });
    fire('requestfinished', first);
    fire('request', next);
    let d = await describePage(page);
    expect(d).toMatch(/requests still open: \[GET \/api\/v1\/new for \d+\.\d s\]/);
    expect(d).not.toContain('/api/v1/old');
    fire('close', undefined);
    d = await describePage(page);
    expect(d).toContain('requests still open: [none]');
  });

  it('describePage of a page nobody watched says its open requests were not watched', async () => {
    expect(await describePage(broken)).toContain('requests still open: not watched');
  });

  it('expectOnPage passes through when the check holds', async () => {
    await expect(expectOnPage(broken, () => Promise.resolve())).resolves.toBeUndefined();
  });
});
