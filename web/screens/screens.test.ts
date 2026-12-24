import { afterEach, describe, expect, it } from 'vitest';
import { CASES, routesOf } from './cases';
import { installChromeStub } from './chromeStub';
import { answer, DEFAULT_ROUTES, findRoute, isApiPath, type Routes } from './router';

/**
 * The parts of the screenshot script that run without a browser: the fetch mock's router, the `chrome.*` stub and
 * the case list. The screenshots themselves need a Playwright Chromium (`npm run screens`).
 */
describe('screens: router', () => {
  const routes: Routes = {
    'GET /api/v1/claims/hot': { body: 'hot' },
    'GET /api/v1/claims/{id}': { body: 'one' },
    'GET /api/v1/claims/{id}/evidences': (r) => ({ body: `ev ${r.query.get('page')}` }),
  };
  const req = (method: string, path: string, q = '') => ({
    method,
    path,
    query: new URLSearchParams(q),
    body: undefined,
  });

  it('an exact key wins over a pattern that also matches', () => {
    expect(answer(routes, req('GET', '/api/v1/claims/hot')).reply.body).toBe('hot');
    expect(answer(routes, req('GET', '/api/v1/claims/01HX')).reply.body).toBe('one');
  });

  it('a {name} segment matches exactly one segment, and the method must match', () => {
    expect(answer(routes, req('GET', '/api/v1/claims/01HX/evidences', 'page=2')).reply.body).toBe('ev 2');
    expect(findRoute(routes, 'GET', '/api/v1/claims/a/b/evidences')).toBeUndefined();
    expect(findRoute(routes, 'POST', '/api/v1/claims/hot')).toBeUndefined();
  });

  it('an unmatched call answers 404 NOT_FOUND and is reported as unmatched', () => {
    const { reply, matched } = answer(routes, req('GET', '/api/v1/wallet'));
    expect(matched).toBe(false);
    expect(reply.status).toBe(404);
    expect(reply.body).toMatchObject({ code: 'NOT_FOUND' });
  });

  it('a reply without a status is 200; telemetry is answered by default', () => {
    expect(answer(routes, req('GET', '/api/v1/claims/hot')).reply.status).toBe(200);
    expect(answer(DEFAULT_ROUTES, req('POST', '/api/v1/events')).reply.status).toBe(202);
  });

  it('only API paths are answered; page routes reach the preview server', () => {
    expect(isApiPath('/api/v1/claims')).toBe(true);
    expect(isApiPath('/admin/api/v1/tickets')).toBe(true);
    expect(isApiPath('/claims/01HX')).toBe(false);
    expect(isApiPath('/admin/tickets')).toBe(false);
    expect(isApiPath('/assets/index.js')).toBe(false);
  });
});

interface Area {
  get(k?: unknown): Promise<Record<string, unknown>>;
  set(items: Record<string, unknown>): Promise<void>;
  remove(k: unknown): Promise<void>;
}
type Listener = (changes: Record<string, unknown>, area: string) => void;
/** The part of `chrome.*` the stub provides (the website has no @types/chrome). */
interface StubChrome {
  storage: {
    local: Area;
    session: Area;
    onChanged: { addListener(l: Listener): void; removeListener(l: Listener): void };
  };
  tabs: { query(q: unknown): Promise<unknown[]>; sendMessage(id: number, msg: unknown): Promise<unknown> };
  scripting: { executeScript(o: unknown): Promise<unknown[]> };
}

describe('screens: chrome stub', () => {
  afterEach(() => {
    delete (globalThis as { chrome?: unknown }).chrome;
  });

  const install = () => {
    installChromeStub({
      local: { 'yt.anon_id': 'a' },
      tab: { id: 7, url: 'https://www.example.com/x', title: 't' },
      page: { url: 'https://www.example.com/x', title: 't', snippet: 's' },
    });
    return (globalThis as unknown as { chrome: StubChrome }).chrome;
  };

  it('storage.local starts with the given values; get by key, by list and everything', async () => {
    const c = install();
    await c.storage.local.set({ b: '2' });
    expect(await c.storage.local.get('a')).toEqual({});
    expect(await c.storage.local.get('yt.anon_id')).toEqual({ 'yt.anon_id': 'a' });
    expect(await c.storage.local.get(['yt.anon_id', 'b', 'x'])).toEqual({ 'yt.anon_id': 'a', b: '2' });
    expect(await c.storage.local.get(null)).toEqual({ 'yt.anon_id': 'a', b: '2' });
    expect(await c.storage.session.get(null)).toEqual({});
  });

  it('set and remove tell the listeners which area changed', async () => {
    const c = install();
    const seen: string[] = [];
    const l = (ch: Record<string, unknown>, area: string) =>
      seen.push(`${area}:${Object.keys(ch).join(',')}`);
    c.storage.onChanged.addListener(l);
    await c.storage.session.set({ k: 'v' });
    await c.storage.local.remove('yt.anon_id');
    await c.storage.local.remove('missing');
    c.storage.onChanged.removeListener(l);
    await c.storage.local.set({ z: '1' });
    expect(seen).toEqual(['session:k', 'local:yt.anon_id']);
    expect(await c.storage.local.get('yt.anon_id')).toEqual({});
  });

  it('the active tab and the page the content script reads are the fixed ones', async () => {
    const c = install();
    expect(await c.tabs.query({ active: true, currentWindow: true })).toEqual([
      { id: 7, url: 'https://www.example.com/x', title: 't' },
    ]);
    await expect(
      c.scripting.executeScript({ target: { tabId: 7 }, files: ['content-script.js'] }),
    ).resolves.toEqual([]);
    expect(await c.tabs.sendMessage(7, { type: 'yt.readPage' })).toMatchObject({ snippet: 's' });
  });

  it('the stub uses nothing outside its own body, so it survives serialisation by addInitScript', () => {
    // Playwright sends the function's source text to the page; a closure over a module value would be undefined there.
    const fresh = new Function(`return (${installChromeStub.toString()})`)() as typeof installChromeStub;
    fresh({
      local: {},
      tab: { id: 1, url: 'chrome://newtab/', title: '' },
      page: { url: '', title: '', snippet: '' },
    });
    expect((globalThis as { chrome?: unknown }).chrome).toBeDefined();
  });
});

describe('screens: cases', () => {
  it('file names are unique, prefixed by the app, and safe as file names', () => {
    const files = CASES.map((c) => c.file);
    expect(new Set(files).size).toBe(files.length);
    for (const c of CASES) {
      expect(c.file).toMatch(/^(web|ext)-[a-z0-9-]+$/);
      expect(c.file.startsWith(`${c.app}-`)).toBe(true);
    }
  });

  it('a signed-in case restores its session: the refresh answer is present, and a case route can override it', () => {
    for (const c of CASES.filter((x) => x.signedIn)) {
      expect(findRoute(routesOf(c), 'POST', '/api/v1/auth/refresh')).toBeDefined();
    }
    const guest = CASES.find((x) => !x.signedIn)!;
    expect(findRoute(routesOf(guest), 'POST', '/api/v1/auth/refresh')).toBeUndefined();
  });

  it('every prototype screen that is built has at least one picture', () => {
    const files = CASES.map((c) => c.file);
    // Main (side panel), Home, Claim, Plaza (bounty hall), Bounty (publish), Detail / DetailTaker, Login, TopUp
    for (const prefix of [
      'ext-exact',
      'ext-none',
      'ext-unverifiable',
      'ext-settings',
      'web-home',
      'web-claim',
      'web-bounties',
      'web-bounty-new',
      'web-bounty-poster',
      'web-bounty-taker',
      'web-login',
      'web-topup',
    ]) {
      expect(
        files.some((f) => f.startsWith(prefix)),
        prefix,
      ).toBe(true);
    }
  });
});
