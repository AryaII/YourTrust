import { describe, expect, it, vi } from 'vitest';
import { makeApi } from '../api/http';
import { memoryStore } from '../lib/storage';
import { BASE, err, json, lookup, mockFetch, tokenPair } from '../test/fakeApi';
import { ExtSession, REFRESH_TOKEN_KEY } from './session';

const LOOKUP = 'POST /api/v1/claims/lookup';

function make(routes: Parameters<typeof mockFetch>[0], stored: string | null = 'rt1', now = () => 0) {
  const m = mockFetch(routes);
  const store = memoryStore(stored ? { [REFRESH_TOKEN_KEY]: stored } : {});
  const session = new ExtSession({ store, baseUrl: BASE, fetchFn: m.fetchFn, locks: null, now });
  return { ...m, store, session, api: makeApi(BASE, session.fetch) };
}

describe('FR-AC-1', () => {
  it('no stored refresh token: a guest, and requests go out without a token', async () => {
    const t = make({ [LOOKUP]: () => json(200, lookup({})) }, null);
    await t.api.POST('/api/v1/claims/lookup', { body: { domain_hash: '0123456789abcdef' } });
    expect(t.session.getState().status).toBe('guest');
    expect(t.calls.map((c) => [c.path, c.auth])).toEqual([['/api/v1/claims/lookup', null]]);
  });

  it('a stored refresh token is used before the first request (CI-044)', async () => {
    const t = make({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      [LOOKUP]: () => json(200, lookup({})),
    });
    await t.api.POST('/api/v1/claims/lookup', { body: { domain_hash: '0123456789abcdef' } });
    expect(t.calls.map((c) => c.path)).toEqual(['/api/v1/auth/refresh', '/api/v1/claims/lookup']);
    expect(t.calls[0]!.body).toEqual({ refresh_token: 'rt1' });
    expect(t.calls[1]!.auth).toBe('Bearer at2');
    expect(await t.store.get(REFRESH_TOKEN_KEY)).toBe('rt2'); // rotated
  });

  it('401 UNAUTHENTICATED: refreshes once and retries the request once, with its body', async () => {
    let n = 0;
    let refreshes = 0;
    const t = make({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(++refreshes + 1)),
      [LOOKUP]: () => (++n === 1 ? err(401, 'UNAUTHENTICATED') : json(200, lookup({}))),
    });
    const r = await t.api.POST('/api/v1/claims/lookup', { body: { domain_hash: '0123456789abcdef' } });
    expect(r.data).toBeDefined();
    const lookups = t.calls.filter((c) => c.path === '/api/v1/claims/lookup');
    expect(lookups.map((c) => c.auth)).toEqual(['Bearer at2', 'Bearer at3']);
    expect(lookups[1]!.body).toEqual({ domain_hash: '0123456789abcdef' });
  });

  it('a refused refresh signs out and clears the stored token', async () => {
    const t = make({ 'POST /api/v1/auth/refresh': () => err(401, 'UNAUTHENTICATED') });
    await t.session.init();
    expect(t.session.getState().status).toBe('guest');
    expect(await t.store.get(REFRESH_TOKEN_KEY)).toBeNull();
  });

  it('network down during refresh keeps the refresh token for the next try', async () => {
    const t = make({ 'POST /api/v1/auth/refresh': () => Promise.reject(new TypeError('offline')) });
    await t.session.init();
    expect(t.session.getState().status).toBe('guest');
    expect(await t.store.get(REFRESH_TOKEN_KEY)).toBe('rt1');
  });

  it('another window rotated the token meanwhile: the refusal is retried with the newer token', async () => {
    const t = make({
      'POST /api/v1/auth/refresh': async (c) => {
        if ((c.body as { refresh_token: string }).refresh_token === 'rt1') {
          await t.store.set(REFRESH_TOKEN_KEY, 'rt9'); // the other panel won the rotation
          return err(401, 'UNAUTHENTICATED');
        }
        return json(200, tokenPair(10));
      },
    });
    await t.session.init();
    expect(t.session.getState().status).toBe('user');
    expect(t.calls.map((c) => (c.body as { refresh_token: string }).refresh_token)).toEqual(['rt1', 'rt9']);
  });

  it('parallel requests share one refresh', async () => {
    const t = make({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      [LOOKUP]: () => json(200, lookup({})),
    });
    await Promise.all(
      [1, 2, 3].map(() => t.api.POST('/api/v1/claims/lookup', { body: { domain_hash: '0123456789abcdef' } })),
    );
    expect(t.calls.filter((c) => c.path === '/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('401 LOGIN_REQUIRED tells the panel to open the login prompt', async () => {
    const t = make({ 'POST /api/v1/claims/{id}/sources': () => err(401, 'LOGIN_REQUIRED') }, null);
    const fn = vi.fn();
    t.session.onLoginRequired(fn);
    await t.api.POST('/api/v1/claims/{claim_id}/sources', {
      path: { claim_id: 'X' },
      body: { url: 'https://e.com', via: 'manual' },
    });
    expect(fn).toHaveBeenCalledTimes(1);
  });

  it('login stores only the refresh token; the password is not kept anywhere', async () => {
    const t = make({ 'POST /api/v1/auth/login': () => json(200, tokenPair(4)) }, null);
    expect(await t.session.login(' a@b.cn ', 'pw-secret-1')).toBeNull(); // gitleaks:allow
    expect(t.session.getState()).toMatchObject({ status: 'user', user: { nickname: '小明' } });
    expect(await t.store.get(REFRESH_TOKEN_KEY)).toBe('rt4');
    expect(JSON.stringify(t.session)).not.toContain('pw-secret-1'); // gitleaks:allow
  });

  it('logout revokes the refresh token on the server and clears it locally, even when the server fails', async () => {
    const t = make(
      {
        'POST /api/v1/auth/login': () => json(200, tokenPair(4)),
        'POST /api/v1/auth/logout': () => Promise.reject(new TypeError('offline')),
      },
      null,
    );
    await t.session.login('a@b.cn', 'pw');
    await t.session.logout();
    const out = t.calls.find((c) => c.path === '/api/v1/auth/logout')!;
    expect(out.auth).toBe('Bearer at4');
    expect(out.body).toEqual({ refresh_token: 'rt4' });
    expect(t.session.getState().status).toBe('guest');
    expect(await t.store.get(REFRESH_TOKEN_KEY)).toBeNull();
  });

  it('an access token close to expiry is refreshed before the request', async () => {
    let now = 0;
    const t = make(
      {
        'POST /api/v1/auth/login': () => json(200, tokenPair(4)),
        'POST /api/v1/auth/refresh': () => json(200, tokenPair(5)),
        [LOOKUP]: () => json(200, lookup({})),
      },
      null,
      () => now,
    );
    await t.session.login('a@b.cn', 'pw');
    now = 900_000 - 10_000;
    await t.api.POST('/api/v1/claims/lookup', { body: { domain_hash: '0123456789abcdef' } });
    expect(t.calls.find((c) => c.path === '/api/v1/claims/lookup')!.auth).toBe('Bearer at5');
  });
});
