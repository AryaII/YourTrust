import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { vi } from 'vitest';
import createClient from 'openapi-fetch';
import type { paths } from '../api/schema';
import { memoryStore, type KeyValueStore } from '../lib/storage';
import { apiError, json, mockFetch, tokenPair, USER } from '../test/fetchMock';
import { REFRESH_TOKEN_KEY, Session, type SessionEvent } from './session';

const BASE = 'http://yt.test';

function setup(opts: { now?: () => number; storage?: KeyValueStore } = {}) {
  const storage = opts.storage ?? memoryStore();
  const s = new Session({ storage, baseUrl: BASE, locks: null, now: opts.now });
  const events: SessionEvent[] = [];
  s.onEvent((e) => events.push(e));
  const client = createClient<paths>({ baseUrl: BASE, fetch: s.fetch });
  return { s, storage, events, client };
}

afterEach(() => vi.unstubAllGlobals());

describe('FR-AC-1 session: tokens, refresh, logout', () => {
  let t = 0;
  beforeEach(() => {
    t = 1_000_000;
  });

  it('keeps the access token in memory and only the refresh token in storage', async () => {
    const m = mockFetch({ 'GET /api/v1/me': () => json(200, USER) });
    const { s, storage, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBe('refresh-1');
    expect(JSON.stringify([storage.getItem('access_token')])).not.toContain('access-1');
    expect(s.getState()).toMatchObject({ status: 'user', user: { nickname: '小明' } });
    await client.GET('/api/v1/me');
    expect(m.to('GET', '/api/v1/me')[0]!.auth).toBe('Bearer access-1');
  });

  it('never sends a bearer token to login, register or refresh', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/login': () => json(200, tokenPair(2)) });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await client.POST('/api/v1/auth/login', { body: { account: 'a@b.cn', password: 'abc12345' } }); // gitleaks:allow
    expect(m.to('POST', '/api/v1/auth/login')[0]!.auth).toBeNull();
  });

  it('on 401 UNAUTHENTICATED refreshes once and retries the request with the new token', async () => {
    const m = mockFetch({
      'GET /api/v1/me': [
        () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
        (c) => (c.auth === 'Bearer access-2' ? json(200, USER) : apiError(401, 'UNAUTHENTICATED', 'x')),
      ],
      'POST /api/v1/auth/refresh': (c) =>
        (c.body as { refresh_token: string }).refresh_token === 'refresh-1'
          ? json(200, tokenPair(2))
          : apiError(401, 'UNAUTHENTICATED', 'x'),
    });
    const { s, storage, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    const { data } = await client.GET('/api/v1/me');
    expect(data?.nickname).toBe('小明');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBe('refresh-2');
  });

  it('concurrent 401s share one refresh (rotation would otherwise sign the user out)', async () => {
    let refreshes = 0;
    const m = mockFetch({
      'GET /api/v1/me': (c) =>
        c.auth === 'Bearer access-2' ? json(200, USER) : apiError(401, 'UNAUTHENTICATED', 'x'),
      'POST /api/v1/auth/refresh': async (c) => {
        refreshes++;
        await new Promise((r) => setTimeout(r, 5));
        return (c.body as { refresh_token: string }).refresh_token === 'refresh-1'
          ? json(200, tokenPair(2))
          : apiError(401, 'UNAUTHENTICATED', '令牌已失效');
      },
    });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    const results = await Promise.all(Array.from({ length: 12 }, () => client.GET('/api/v1/me')));
    expect(results.every((r) => r.data?.nickname === '小明')).toBe(true);
    expect(refreshes).toBe(1);
    expect(m.to('GET', '/api/v1/me').filter((c) => c.auth === 'Bearer access-2')).toHaveLength(12);
    expect(s.getState().status).toBe('user');
  });

  it('refreshes before sending when the access token is about to expire (server clock not needed)', async () => {
    const m = mockFetch({
      'GET /api/v1/me': () => json(200, USER),
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    t += 880_000; // 14 min 40 s of 15 min
    await client.GET('/api/v1/me');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
    expect(m.to('GET', '/api/v1/me')[0]!.auth).toBe('Bearer access-2');
  });

  it('a refused refresh signs the user out and clears the stored token', async () => {
    mockFetch({
      'GET /api/v1/me': () => apiError(401, 'UNAUTHENTICATED', 'x'),
      'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', '令牌已失效'),
    });
    const { s, storage, events, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    const { error } = await client.GET('/api/v1/me');
    expect(error).toMatchObject({ code: 'UNAUTHENTICATED' });
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'expired' });
  });

  it('retries the refresh with the newer token when another tab rotated it meanwhile', async () => {
    const storage = memoryStore();
    const m = mockFetch({
      'POST /api/v1/auth/refresh': (c) => {
        const rt = (c.body as { refresh_token: string }).refresh_token;
        if (rt === 'refresh-1') {
          storage.setItem(REFRESH_TOKEN_KEY, 'refresh-9'); // the other tab won the rotation
          return apiError(401, 'UNAUTHENTICATED', '令牌已失效');
        }
        return rt === 'refresh-9' ? json(200, tokenPair(10)) : apiError(401, 'UNAUTHENTICATED', 'x');
      },
    });
    storage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const { s } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('user');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(2);
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBe('refresh-10');
  });

  it('init restores the user from a stored refresh token, and is a guest without one (no request)', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    const a = setup({ now: () => t });
    await a.s.init();
    expect(a.s.getState().status).toBe('guest');
    expect(m.calls).toHaveLength(0);

    const storage = memoryStore();
    storage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const b = setup({ now: () => t, storage });
    await b.s.init();
    expect(b.s.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
  });

  it('E41 a banned account is signed out on refresh', async () => {
    mockFetch({ 'POST /api/v1/auth/refresh': () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    const storage = memoryStore();
    storage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const { s, events } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'banned' });
  });

  it('a network error on refresh keeps the stored token (no sign-out on a flaky connection)', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch');
      }),
    );
    const storage = memoryStore();
    storage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const { s } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBe('refresh-1');
  });

  it('logout revokes the refresh token on the server and clears the session', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/logout': () => json(200, { ok: true }) });
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await s.logout();
    const call = m.to('POST', '/api/v1/auth/logout')[0]!;
    expect(call.auth).toBe('Bearer access-1');
    expect(call.body).toEqual({ refresh_token: 'refresh-1' });
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'logout' });
  });

  it('logout clears the local session even when the server cannot be reached', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch');
      }),
    );
    const { s, storage } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await s.logout();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBeNull();
  });

  it('logout after the access token expired revokes the rotated refresh token, not the old one', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
    });
    const { s, storage } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    t += 16 * 60_000; // idle for 16 min
    await s.logout();
    const call = m.to('POST', '/api/v1/auth/logout')[0]!;
    expect(call.auth).toBe('Bearer access-2');
    expect(call.body).toEqual({ refresh_token: 'refresh-2' });
    expect(storage.getItem(REFRESH_TOKEN_KEY)).toBeNull();
  });

  it('logout whose refresh is refused says logout, not 登录已过期', async () => {
    mockFetch({ 'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', 'x') });
    const { s, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    t += 16 * 60_000;
    await s.logout();
    expect(s.getState().status).toBe('guest');
    expect(events).toEqual([{ type: 'signed-out', reason: 'logout' }]);
  });

  it('a guest tab follows a sign-in in another tab', async () => {
    mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(3)) });
    const { s, storage } = setup({ now: () => t });
    await s.init();
    expect(s.getState().status).toBe('guest');
    storage.setItem(REFRESH_TOKEN_KEY, 'refresh-2');
    s.syncFromStorage(REFRESH_TOKEN_KEY);
    await s.refresh();
    expect(s.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
  });

  it('follows a logout in another tab', () => {
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    storage.removeItem(REFRESH_TOKEN_KEY);
    s.syncFromStorage(REFRESH_TOKEN_KEY);
    expect(s.getState().status).toBe('guest');
    expect(events).toContainEqual({ type: 'signed-out', reason: 'other-tab' });
  });
});

describe('FR-AC-8 session: guests', () => {
  it('E14 a guest request goes without a token and LOGIN_REQUIRED raises the login prompt event', async () => {
    const m = mockFetch({
      'GET /api/v1/wallet': () => apiError(401, 'LOGIN_REQUIRED', '完整功能请登录'),
    });
    const { s, events, client } = setup();
    await s.init();
    const { error } = await client.GET('/api/v1/wallet');
    expect(error).toMatchObject({ code: 'LOGIN_REQUIRED' });
    expect(m.calls[0]!.auth).toBeNull();
    expect(events).toEqual([{ type: 'login-required' }]);
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(0);
  });
});
