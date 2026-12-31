import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { vi } from 'vitest';
import createClient from 'openapi-fetch';
import type { paths } from '../api/schema';
import { memoryStore, type KeyValueStore } from '../lib/storage';
import { apiError, json, mockFetch, tokenPair, USER, type Call, type Handler } from '../test/fetchMock';
import { LEGACY_REFRESH_TOKEN_KEY, SESSION_USER_KEY, Session, type SessionEvent } from './session';

const BASE = 'http://yt.test';

/** A storage that records every write, to prove that no code path writes a refresh token (CI-O-012 (2)). */
function recordingStore() {
  const inner = memoryStore();
  const writes: string[] = [];
  const storage: KeyValueStore = {
    getItem: (k) => inner.getItem(k),
    setItem: (k, v) => {
      writes.push(`${k}=${v}`);
      inner.setItem(k, v);
    },
    removeItem: (k) => inner.removeItem(k),
  };
  return { storage, writes };
}

function setup(
  opts: { now?: () => number; storage?: KeyValueStore; locks?: Pick<LockManager, 'request'> } = {},
) {
  const storage = opts.storage ?? memoryStore();
  const s = new Session({ storage, baseUrl: BASE, locks: opts.locks ?? null, now: opts.now });
  const events: SessionEvent[] = [];
  s.onEvent((e) => events.push(e));
  const client = createClient<paths>({ baseUrl: BASE, fetch: s.fetch });
  return { s, storage, events, client };
}

/** Cookie mode as the server sees it: the header and an empty body token, else 401 (conventions §7). */
const isCookieMode = (c: Call) =>
  c.headers.get('X-YT-Client') === 'web' &&
  (c.body as { refresh_token?: string } | undefined)?.refresh_token === '';

/** The refresh endpoint in cookie mode; answers `pair` (whose body token the page must ignore). */
function cookieRefresh(pair: () => ReturnType<typeof tokenPair>): Handler {
  return (c) => (isCookieMode(c) ? json(200, pair()) : apiError(401, 'UNAUTHENTICATED', '无刷新凭证'));
}

/** Web Locks that run the callbacks one after another, as a browser does across tabs. */
function serialLocks(): Pick<LockManager, 'request'> {
  let tail: Promise<unknown> = Promise.resolve();
  return {
    request: ((_name: string, cb: () => Promise<unknown>) => {
      const run = tail.then(cb);
      tail = run.catch(() => undefined);
      return run;
    }) as LockManager['request'],
  };
}

afterEach(() => vi.unstubAllGlobals());

describe('FR-AC-1 session: tokens, refresh, logout', () => {
  let t = 0;
  beforeEach(() => {
    t = 1_000_000;
  });

  it('CI-O-012 keeps the access token in memory and writes only the user id to storage', async () => {
    const m = mockFetch({ 'GET /api/v1/me': () => json(200, USER) });
    const { storage, writes } = recordingStore();
    const { s, client } = setup({ now: () => t, storage });
    s.signIn(tokenPair(1)); // a body token in the answer is ignored
    expect(writes).toEqual([`${SESSION_USER_KEY}=${USER.id}`]);
    expect(s.getState()).toMatchObject({ status: 'user', user: { nickname: '小明' } });
    await client.GET('/api/v1/me');
    expect(m.to('GET', '/api/v1/me')[0]!.auth).toBe('Bearer access-1');
  });

  it('CI-O-012 no path writes a refresh token: login, refresh, reload, logout', async () => {
    let n = 2;
    mockFetch({
      'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(n++)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
    });
    const { storage, writes } = recordingStore();
    const tab = setup({ now: () => t, storage });
    tab.s.signIn(tokenPair(1));
    await tab.s.refresh();
    const reloaded = setup({ now: () => t, storage });
    await reloaded.s.init();
    expect(reloaded.s.getState().status).toBe('user');
    await reloaded.s.logout();
    expect(writes.length).toBeGreaterThan(0);
    expect(writes.join('\n')).not.toMatch(/refresh-|yt\.refresh_token/);
    expect(writes.every((w) => w === `${SESSION_USER_KEY}=${USER.id}`)).toBe(true);
  });

  it('CI-O-012 calls to /api/v1/auth/ send X-YT-Client: web with same-origin credentials; others do not', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/login': () => json(200, tokenPair(2)),
      'GET /api/v1/me': () => json(200, USER),
    });
    const { client } = setup({ now: () => t });
    await client.POST('/api/v1/auth/login', { body: { account: 'a@b.cn', password: 'abc12345' } }); // gitleaks:allow
    await client.GET('/api/v1/me');
    const login = m.to('POST', '/api/v1/auth/login')[0]!;
    expect(login.headers.get('X-YT-Client')).toBe('web');
    expect(login.credentials).toBe('same-origin');
    expect(m.to('GET', '/api/v1/me')[0]!.headers.get('X-YT-Client')).toBeNull();
  });

  it('never sends a bearer token to login, register or refresh', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/login': () => json(200, tokenPair(2)) });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await client.POST('/api/v1/auth/login', { body: { account: 'a@b.cn', password: 'abc12345' } }); // gitleaks:allow
    expect(m.to('POST', '/api/v1/auth/login')[0]!.auth).toBeNull();
  });

  it('on 401 UNAUTHENTICATED refreshes once from the cookie and retries the request with the new token', async () => {
    const m = mockFetch({
      'GET /api/v1/me': [
        () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
        (c) => (c.auth === 'Bearer access-2' ? json(200, USER) : apiError(401, 'UNAUTHENTICATED', 'x')),
      ],
      'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)),
    });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    const { data } = await client.GET('/api/v1/me');
    expect(data?.nickname).toBe('小明');
    const refreshes = m.to('POST', '/api/v1/auth/refresh');
    expect(refreshes).toHaveLength(1);
    expect(refreshes[0]!.auth).toBeNull();
    expect(refreshes[0]!.credentials).toBe('same-origin');
  });

  it('concurrent 401s share one refresh (rotation would otherwise sign the user out)', async () => {
    let refreshes = 0;
    const m = mockFetch({
      'GET /api/v1/me': (c) =>
        c.auth === 'Bearer access-2' ? json(200, USER) : apiError(401, 'UNAUTHENTICATED', 'x'),
      'POST /api/v1/auth/refresh': async (c) => {
        refreshes++;
        await new Promise((r) => setTimeout(r, 5));
        // the cookie rotates: only the first refresh finds it valid
        return refreshes === 1 && isCookieMode(c)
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
      'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)),
    });
    const { s, client } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    t += 880_000; // 14 min 40 s of 15 min
    await client.GET('/api/v1/me');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
    expect(m.to('GET', '/api/v1/me')[0]!.auth).toBe('Bearer access-2');
  });

  it('a refused refresh signs the user out and clears the marker (with Web Locks: one try)', async () => {
    const m = mockFetch({
      'GET /api/v1/me': () => apiError(401, 'UNAUTHENTICATED', 'x'),
      'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', '令牌已失效'),
    });
    const { s, storage, events, client } = setup({ now: () => t, locks: serialLocks() });
    s.signIn(tokenPair(1));
    const { error } = await client.GET('/api/v1/me');
    expect(error).toMatchObject({ code: 'UNAUTHENTICATED' });
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'expired' });
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('without Web Locks a refresh that lost the rotation to another tab is tried once more', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/refresh': [
        () => apiError(401, 'UNAUTHENTICATED', '令牌已失效'), // the other tab spent the cookie first
        cookieRefresh(() => tokenPair(10)), // its answer set the new cookie
      ],
    });
    const storage = memoryStore();
    storage.setItem(SESSION_USER_KEY, USER.id);
    const { s } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('user');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(2);
  });

  it('without Web Locks a cookie refused twice signs out after exactly two tries', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', 'x') });
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    expect(await s.refresh()).toBe(false);
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(2);
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toEqual([{ type: 'signed-out', reason: 'expired' }]);
  });

  it('init restores the user when the marker is there, and is a guest without one (no request)', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)) });
    const a = setup({ now: () => t });
    await a.s.init();
    expect(a.s.getState().status).toBe('guest');
    expect(m.calls).toHaveLength(0);

    const storage = memoryStore();
    storage.setItem(SESSION_USER_KEY, USER.id);
    const b = setup({ now: () => t, storage });
    await b.s.init();
    expect(b.s.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('CI-O-012 a refresh token left by an older version is removed and signs out, without a request', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)) });
    const storage = memoryStore();
    storage.setItem(LEGACY_REFRESH_TOKEN_KEY, 'refresh-old'); // gitleaks:allow
    storage.setItem(SESSION_USER_KEY, USER.id);
    const { s, events } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(LEGACY_REFRESH_TOKEN_KEY)).toBeNull();
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toEqual([{ type: 'signed-out', reason: 'expired' }]);
    expect(m.calls).toHaveLength(0);
  });

  it('CI-O-012 a lone leftover token (no user marker) is removed quietly', async () => {
    mockFetch({});
    const storage = memoryStore();
    storage.setItem(LEGACY_REFRESH_TOKEN_KEY, 'refresh-old'); // gitleaks:allow
    const { s, events } = setup({ now: () => t, storage });
    await s.init();
    expect(storage.getItem(LEGACY_REFRESH_TOKEN_KEY)).toBeNull();
    expect(s.getState().status).toBe('guest');
    expect(events).toEqual([]);
  });

  it('E41 a banned account is signed out on refresh', async () => {
    mockFetch({ 'POST /api/v1/auth/refresh': () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    const storage = memoryStore();
    storage.setItem(SESSION_USER_KEY, USER.id);
    const { s, events } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'banned' });
  });

  it('a network error or a 503 on refresh keeps the marker (no sign-out on a flaky connection)', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch');
      }),
    );
    const storage = memoryStore();
    storage.setItem(SESSION_USER_KEY, USER.id);
    const { s } = setup({ now: () => t, storage });
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(SESSION_USER_KEY)).toBe(USER.id);

    mockFetch({ 'POST /api/v1/auth/refresh': () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂不可用') });
    const again = setup({ now: () => t, storage });
    await again.s.init();
    expect(storage.getItem(SESSION_USER_KEY)).toBe(USER.id);
  });

  it('logout revokes on the server in cookie mode and clears the session', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/logout': () => json(200, { ok: true }) });
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await s.logout();
    const call = m.to('POST', '/api/v1/auth/logout')[0]!;
    expect(call.auth).toBe('Bearer access-1');
    expect(call.body).toEqual({ refresh_token: '' });
    expect(call.headers.get('X-YT-Client')).toBe('web');
    expect(call.credentials).toBe('same-origin');
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toContainEqual({ type: 'signed-out', reason: 'logout' });
  });

  it('CI-B-033 logout clears the local session also when the server answers 401 (cookie already gone)', async () => {
    mockFetch({ 'POST /api/v1/auth/logout': () => apiError(401, 'UNAUTHENTICATED', '无刷新凭证') });
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    await s.logout();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(events).toEqual([{ type: 'signed-out', reason: 'logout' }]);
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
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
  });

  it('logout after the access token expired refreshes first and logs out with the new access token', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
    });
    const { s, storage } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    t += 16 * 60_000; // idle for 16 min
    await s.logout();
    const call = m.to('POST', '/api/v1/auth/logout')[0]!;
    expect(call.auth).toBe('Bearer access-2');
    expect(call.body).toEqual({ refresh_token: '' });
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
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
    mockFetch({ 'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(3)) });
    const { s, storage } = setup({ now: () => t });
    await s.init();
    expect(s.getState().status).toBe('guest');
    storage.setItem(SESSION_USER_KEY, USER.id);
    s.syncFromStorage(SESSION_USER_KEY);
    await s.refresh();
    expect(s.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
  });

  it('follows a logout in another tab, and a cleared storage', () => {
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    storage.removeItem(SESSION_USER_KEY);
    s.syncFromStorage(SESSION_USER_KEY);
    expect(s.getState().status).toBe('guest');
    expect(events).toContainEqual({ type: 'signed-out', reason: 'other-tab' });

    const b = setup({ now: () => t });
    b.s.signIn(tokenPair(1));
    b.storage.removeItem(SESSION_USER_KEY);
    b.s.syncFromStorage(null); // localStorage.clear() in another tab
    expect(b.s.getState().status).toBe('guest');
  });

  it('ignores a leftover yt.refresh_token written by an old tab (no refresh, no sign-out)', () => {
    const m = mockFetch({});
    const { s, storage } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    storage.setItem(LEGACY_REFRESH_TOKEN_KEY, 'refresh-9'); // gitleaks:allow
    s.syncFromStorage(LEGACY_REFRESH_TOKEN_KEY);
    expect(s.getState().status).toBe('user');
    expect(m.calls).toHaveLength(0);
  });

  it('a refresh that finds the marker gone (logout in another tab while it waited) says other-tab', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(2)) });
    const { s, storage, events } = setup({ now: () => t });
    s.signIn(tokenPair(1));
    storage.removeItem(SESSION_USER_KEY); // the storage event has not arrived yet
    expect(await s.refresh()).toBe(false);
    expect(s.getState().status).toBe('guest');
    expect(events).toEqual([{ type: 'signed-out', reason: 'other-tab' }]);
    expect(m.calls).toHaveLength(0);
  });

  it('the admin API auth routes never get the website header', async () => {
    const m = mockFetch({ 'POST /admin/api/v1/auth/login': () => json(200, {}) });
    const { client } = setup({ now: () => t });
    await client.POST('/admin/api/v1/auth/login', {
      body: { account: 'admin', password: 'abc12345' } as never, // gitleaks:allow
    });
    expect(m.calls[0]!.headers.get('X-YT-Client')).toBeNull();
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

/**
 * Two tabs: two Session instances on one storage (and, implicitly, one cookie jar). A write by one tab reaches the
 * other as a `storage` event, delivered later as in a browser (never to the writing tab itself).
 */
function twoTabs() {
  const data = memoryStore();
  const tabs: Session[] = [];
  const view = (me: number): KeyValueStore => ({
    getItem: (k) => data.getItem(k),
    setItem: (k, v) => {
      data.setItem(k, v);
      tabs.forEach((s, i) => i !== me && setTimeout(() => s.syncFromStorage(k), 0));
    },
    removeItem: (k) => {
      data.removeItem(k);
      tabs.forEach((s, i) => i !== me && setTimeout(() => s.syncFromStorage(k), 0));
    },
  });
  tabs.push(new Session({ storage: view(0), baseUrl: BASE, locks: null }));
  tabs.push(new Session({ storage: view(1), baseUrl: BASE, locks: null }));
  return { a: tabs[0]!, b: tabs[1]! };
}

/** Refresh server: every cookie-mode call rotates and answers for `who.user`. */
function rotatingServer(who: { user: typeof USER }) {
  let n = 100;
  return mockFetch({ 'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(n++, who.user)) });
}

/** Lets queued storage events and the refreshes they cause run for a while. */
const settle = () => new Promise((r) => setTimeout(r, 100));

const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };

describe('FR-AC-1 session: two tabs do not refresh each other forever', () => {
  it('a rotation in one signed-in tab does not make the other refresh', async () => {
    const who = { user: USER };
    const m = rotatingServer(who);
    const { a, b } = twoTabs();
    a.signIn(tokenPair(1));
    b.signIn(tokenPair(1));
    await settle();
    m.calls.length = 0;
    await a.refresh();
    await settle();
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
    expect(b.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
  });

  it('a sign-in in one tab: the guest tab follows with exactly one refresh, then both stay quiet', async () => {
    const m = rotatingServer({ user: USER });
    const { a, b } = twoTabs();
    await a.init();
    await b.init();
    a.signIn(tokenPair(1));
    await settle();
    expect(b.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('an account switch in one tab makes the other refresh once and show the new account', async () => {
    const who = { user: USER };
    const m = rotatingServer(who);
    const { a, b } = twoTabs();
    a.signIn(tokenPair(1));
    b.signIn(tokenPair(1));
    await settle();
    who.user = OTHER;
    a.signIn(tokenPair(2, OTHER));
    await settle();
    expect(b.getState()).toMatchObject({ status: 'user', user: { id: OTHER.id } });
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('a logout in one tab signs the other out without any refresh', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/refresh': cookieRefresh(() => tokenPair(9)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
    });
    const { a, b } = twoTabs();
    a.signIn(tokenPair(1));
    b.signIn(tokenPair(1));
    await a.logout();
    await settle();
    expect(b.getState().status).toBe('guest');
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(0);
    expect(m.to('POST', '/api/v1/auth/logout')).toHaveLength(1);
  });
});

/**
 * The refresh token rotates: the server revokes the old one when it answers, and the browser stores the new cookie
 * only when the answer arrives. `jar` is the cookie the browser holds, `live` the one the server accepts. With
 * `pageGone` the server rotates but the answer never reaches the page (a reload cut the request off).
 */
function rotatingCookieServer() {
  const st = { jar: 1, live: 1, pageGone: false };
  const m = mockFetch({
    'POST /api/v1/auth/refresh': (c) => {
      if (!isCookieMode(c) || st.jar !== st.live) return apiError(401, 'UNAUTHENTICATED', '刷新凭证无效');
      st.live += 1;
      if (st.pageGone) return new Promise<Response>(() => undefined);
      st.jar = st.live;
      return json(200, tokenPair(st.live));
    },
    'GET /api/v1/claims': () => json(200, { items: [], next_cursor: null }),
  });
  return { st, m };
}

describe('FR-AC-1 session: a reload that cuts off a refresh (e2e signIn race, 2026-12-31)', () => {
  it('marker written into a loaded guest page: its next request refreshes; a reload mid-flight leaves a spent cookie and signs out', async () => {
    const { st, m } = rotatingCookieServer();
    const storage = memoryStore();
    const guest = setup({ storage });
    await guest.s.init();
    expect(guest.s.getState().status).toBe('guest');
    // What the old e2e helper did: write the marker into the already loaded guest page, then reload.
    storage.setItem(SESSION_USER_KEY, USER.id);
    st.pageGone = true; // the reload comes before the answer
    void guest.client.GET('/api/v1/claims');
    await settle();
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
    expect(st.live).not.toBe(st.jar); // the server spent the cookie the browser still holds

    st.pageGone = false;
    // A browser has Web Locks (one try, a 401 is final); the cut-off page's lock went away with it.
    const reloaded = setup({ storage, locks: serialLocks() });
    await reloaded.s.init();
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(2);
    expect(reloaded.s.getState().status).toBe('guest');
    // The host run's message: marker missing, cookie still there (the server keeps it on that 401).
    expect(storage.getItem(SESSION_USER_KEY)).toBeNull();
  });

  it('marker present before the first script runs: that load is the one that refreshes, once, and is signed in', async () => {
    const { m } = rotatingCookieServer();
    const storage = memoryStore();
    storage.setItem(SESSION_USER_KEY, USER.id); // what the e2e init script does now
    const page = setup({ storage });
    await page.s.init();
    await page.client.GET('/api/v1/claims');
    expect(page.s.getState()).toMatchObject({ status: 'user', user: { id: USER.id } });
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1);
  });
});
