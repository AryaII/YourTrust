import { describe, expect, it, vi } from 'vitest';
import { makeApi } from '../api/http';
import { ExtSession, REFRESH_TOKEN_KEY, REFRESH_TOKEN_USER_KEY } from '../auth/session';
import { memoryStore, type KeyValueStore } from '../lib/storage';
import { BASE, USER, err, json, mockFetch, tokenPair, type Handler } from '../test/fakeApi';
import {
  ACCOUNT_SETTINGS_KEY,
  DEFAULT_SETTINGS,
  GUEST_SETTINGS_KEY,
  MSG_SAVE_FAILED,
  MSG_SETTINGS_LOCKED,
  PrivacySettingsStore,
  SKIP_MAX,
  isSkipped,
  normalizeSkipDomain,
} from './privacy';

const SETTINGS = '/api/v1/settings';
const ACCOUNT = {
  full_url_lookup: false,
  auto_hint: false,
  skip_domains: ['bank.example'],
  is_reviewer: false,
  is_arbitrator: false,
};

function make(opts: {
  signedIn?: boolean;
  routes?: Record<string, Handler>;
  local?: Record<string, string>;
  /** Wraps the store (another window's view, a slow read). */
  wrap?: (s: KeyValueStore) => KeyValueStore;
}) {
  const m = mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...opts.routes });
  const base = memoryStore({
    ...(opts.signedIn ? { [REFRESH_TOKEN_KEY]: 'rt1', [REFRESH_TOKEN_USER_KEY]: USER.id } : {}),
    ...opts.local,
  });
  const store = opts.wrap ? opts.wrap(base) : base;
  const session = new ExtSession({ store, baseUrl: BASE, fetchFn: m.fetchFn, locks: null });
  const settings = new PrivacySettingsStore({ store, session, api: makeApi(BASE, session.fetch) });
  return { ...m, store, settings, session };
}

const storedGuest = async (store: ReturnType<typeof memoryStore>) =>
  JSON.parse((await store.get(GUEST_SETTINGS_KEY)) ?? 'null') as unknown;
const storedAccount = async (store: ReturnType<typeof memoryStore>) =>
  JSON.parse((await store.get(ACCOUNT_SETTINGS_KEY)) ?? 'null') as unknown;
const accountCopy = (settings: unknown) => ({ user_id: USER.id, settings });

describe('FR-PL-4', () => {
  it('a skip-list entry is stored lower case, without www., scheme, port or path; IDN as punycode', () => {
    expect(normalizeSkipDomain('  WWW.Example.COM ')).toBe('example.com');
    expect(normalizeSkipDomain('https://www.example.com:8443/a/b?c=1#d')).toBe('example.com');
    expect(normalizeSkipDomain('*.news.example.com')).toBe('news.example.com');
    expect(normalizeSkipDomain('例子.中国')).toBe('xn--fsqu00a.xn--fiqs8s');
    expect(normalizeSkipDomain('127.0.0.1')).toBe('127.0.0.1');
    expect(normalizeSkipDomain('[::1]')).toBe('::1');
    expect(normalizeSkipDomain('example.com.')).toBe('example.com');
  });

  it('rejects what is not a host name: empty, other schemes, spaces, underscores', () => {
    for (const bad of [
      '',
      '   ',
      'ftp://example.com',
      'exa mple.com',
      'a_b.com',
      'javascript:alert(1)',
      'www.',
    ])
      expect(normalizeSkipDomain(bad)).toBeNull();
  });

  it('an entry covers the host and its subdomains, not a look-alike host', () => {
    const list = ['example.com'];
    expect(isSkipped('example.com', list)).toBe(true);
    expect(isSkipped('news.example.com', list)).toBe(true);
    expect(isSkipped('notexample.com', list)).toBe(false);
    expect(isSkipped('example.com.evil.net', list)).toBe(false);
    expect(isSkipped('anything.org', [])).toBe(false);
  });

  it('defaults are those of user_settings: full-URL lookup and hints on, empty skip list', async () => {
    const t = make({});
    expect(await t.settings.resolve()).toEqual(DEFAULT_SETTINGS);
  });

  it('a guest change is saved locally only; nothing is sent to the server', async () => {
    const t = make({});
    expect(await t.settings.update({ full_url_lookup: false })).toBeNull();
    expect(
      await t.settings.update({ skip_domains: ['WWW.Bank.example', 'bank.example', 'x.org'] }),
    ).toBeNull();
    expect(t.settings.getState()).toEqual({
      full_url_lookup: false,
      auto_hint: true,
      skip_domains: ['bank.example', 'x.org'],
    });
    expect(await storedGuest(t.store)).toEqual(t.settings.getState());
    expect(await storedAccount(t.store)).toBeNull();
    expect(t.calls.filter((c) => c.path === SETTINGS)).toHaveLength(0);
  });

  it('a stored list is cleaned when read: bad entries dropped, at most 200', async () => {
    const many = Array.from({ length: 250 }, (_, i) => `site${i}.example`);
    const t = make({
      local: {
        [GUEST_SETTINGS_KEY]: JSON.stringify({ full_url_lookup: 'no', skip_domains: ['bad host', ...many] }),
      },
    });
    const s = (await t.settings.resolve())!;
    expect(s.full_url_lookup).toBe(true); // not a boolean: the default
    expect(s.skip_domains).toHaveLength(SKIP_MAX);
    expect(s.skip_domains[0]).toBe('site0.example');
  });

  it('signed in: the account settings win over the guest copy, which stays untouched under its own key', async () => {
    const guest = { ...DEFAULT_SETTINGS, skip_domains: ['local.example'] };
    const t = make({
      signedIn: true,
      local: { [GUEST_SETTINGS_KEY]: JSON.stringify(guest) },
      routes: { [`GET ${SETTINGS}`]: () => json(200, ACCOUNT) },
    });
    const s = await t.settings.resolve();
    expect(s).toEqual({ full_url_lookup: false, auto_hint: false, skip_domains: ['bank.example'] });
    expect(await storedAccount(t.store)).toEqual(accountCopy(s));
    expect(await storedGuest(t.store)).toEqual(guest);
    const get = t.calls.find((c) => c.path === SETTINGS)!;
    expect(get.auth).toBe('Bearer at2');
    await t.settings.resolve(); // read once per user and panel
    expect(t.calls.filter((c) => c.path === SETTINGS)).toHaveLength(1);
  });

  it('signed in, the account settings cannot be read in time: the local copy is used', async () => {
    const local = { ...DEFAULT_SETTINGS, full_url_lookup: false };
    const t = make({
      signedIn: true,
      local: { [GUEST_SETTINGS_KEY]: JSON.stringify(local) },
      routes: { [`GET ${SETTINGS}`]: () => new Promise<Response>(() => undefined) },
    });
    const at = Date.now();
    expect(await t.settings.resolve(50)).toEqual(local);
    expect(Date.now() - at).toBeLessThan(1000);
  });

  it('E13 the local copy itself cannot be read in time: null, so the panel sends nothing rather than the defaults', async () => {
    const t = make({});
    t.store.get = () => new Promise<string | null>(() => undefined);
    expect(await t.settings.resolve(50)).toBeNull();
  });

  it('review 1: signing out, changing the settings as a guest and signing in again reads the account again', async () => {
    let account = { ...ACCOUNT };
    const t = make({
      signedIn: true,
      routes: {
        [`GET ${SETTINGS}`]: () => json(200, account),
        'POST /api/v1/auth/logout': () => json(204, undefined),
        'POST /api/v1/auth/login': () => json(200, tokenPair(3)),
      },
    });
    await t.settings.resolve();
    expect(t.settings.getState().skip_domains).toEqual(['bank.example']);
    await t.session.logout();
    await t.settings.update({ skip_domains: ['guest.example'] }); // a guest edit, local only
    account = { ...ACCOUNT, skip_domains: ['bank.example', 'clinic.example'] };
    await t.session.login('a@example.com', 'pw'); // gitleaks:allow
    await t.settings.pull();
    expect(t.calls.filter((c) => c.path === SETTINGS && c.method === 'GET')).toHaveLength(2);
    expect(t.settings.getState().skip_domains).toEqual(['bank.example', 'clinic.example']);
  });

  it('signed in: a change is sent as the changed fields only and saved from the answer', async () => {
    const t = make({
      signedIn: true,
      routes: {
        [`GET ${SETTINGS}`]: () => json(200, ACCOUNT),
        [`PUT ${SETTINGS}`]: (c) => json(200, { ...ACCOUNT, ...(c.body as object) }),
      },
    });
    expect(
      await t.settings.update({ skip_domains: [...ACCOUNT.skip_domains, 'Www.Two.example'] }),
    ).toBeNull();
    const put = t.calls.find((c) => c.method === 'PUT')!;
    expect(put.body).toEqual({ skip_domains: ['bank.example', 'two.example'] });
    expect(put.auth).toBe('Bearer at2');
    expect(t.settings.getState().skip_domains).toEqual(['bank.example', 'two.example']);
    expect(await storedAccount(t.store)).toEqual(accountCopy(t.settings.getState()));
    expect(await storedGuest(t.store)).toBeNull(); // an account change never touches the guest copy
  });

  it('signed in: a refused change returns the server message and changes nothing', async () => {
    const t = make({
      signedIn: true,
      routes: {
        [`GET ${SETTINGS}`]: () => json(200, ACCOUNT),
        [`PUT ${SETTINGS}`]: () => err(403, 'ACCOUNT_BANNED', '账号已被封禁'),
      },
    });
    await t.settings.resolve();
    const before = t.settings.getState();
    expect((await t.settings.update({ full_url_lookup: true }))?.message).toBe('账号已被封禁');
    expect(t.settings.getState()).toEqual(before);
    expect(await storedAccount(t.store)).toEqual(accountCopy(before));
  });

  it('CI-C-007 (4) logging out restores the guest copy and deletes the account copy from this device', async () => {
    const guest = { ...DEFAULT_SETTINGS, skip_domains: ['guest.example'] };
    const t = make({
      signedIn: true,
      local: { [GUEST_SETTINGS_KEY]: JSON.stringify(guest) },
      routes: {
        [`GET ${SETTINGS}`]: () => json(200, ACCOUNT),
        'POST /api/v1/auth/logout': () => json(204, undefined),
      },
    });
    await t.settings.resolve();
    expect(t.settings.getState().skip_domains).toEqual(['bank.example']);
    await t.session.logout();
    await vi.waitFor(async () => expect(await storedAccount(t.store)).toBeNull());
    expect(t.settings.getState()).toEqual(guest);
    expect(await t.settings.resolve()).toEqual(guest);
    expect(await storedGuest(t.store)).toEqual(guest);
  });

  it('CI-C-007 (4) a fresh panel without a refresh token ignores and deletes a leftover account copy', async () => {
    const t = make({
      local: {
        [ACCOUNT_SETTINGS_KEY]: JSON.stringify(accountCopy({ ...ACCOUNT, skip_domains: ['bank.example'] })),
      },
    });
    expect(await t.settings.resolve()).toEqual(DEFAULT_SETTINGS);
    expect(await storedAccount(t.store)).toBeNull();
  });

  it('CI-C-007 (4) signed in but the session cannot be restored (network): the account copy still applies; edits are refused', async () => {
    const t = make({
      signedIn: true,
      local: {
        [GUEST_SETTINGS_KEY]: JSON.stringify(DEFAULT_SETTINGS),
        [ACCOUNT_SETTINGS_KEY]: JSON.stringify(accountCopy(ACCOUNT)),
      },
      routes: { 'POST /api/v1/auth/refresh': () => err(503, 'SERVICE_UNAVAILABLE', '') },
    });
    expect(await t.settings.resolve()).toEqual({
      full_url_lookup: false,
      auto_hint: false,
      skip_domains: ['bank.example'],
    });
    expect(t.session.getState().status).toBe('guest');
    expect(t.settings.isLocked()).toBe(true);
    expect((await t.settings.update({ full_url_lookup: true }))?.message).toBe(MSG_SETTINGS_LOCKED);
    expect(await storedGuest(t.store)).toEqual(DEFAULT_SETTINGS);
    expect(await storedAccount(t.store)).toEqual(accountCopy(ACCOUNT));
  });

  it("PR review 1: a copy left by user A is not used while user B's stored session cannot be restored", async () => {
    const guest = { ...DEFAULT_SETTINGS, auto_hint: false };
    const t = make({
      local: {
        [REFRESH_TOKEN_KEY]: 'rt-b',
        [REFRESH_TOKEN_USER_KEY]: 'user-b',
        [GUEST_SETTINGS_KEY]: JSON.stringify(guest),
        [ACCOUNT_SETTINGS_KEY]: JSON.stringify(accountCopy(ACCOUNT)), // user A's
      },
      routes: { 'POST /api/v1/auth/refresh': () => err(503, 'SERVICE_UNAVAILABLE', '') },
    });
    expect(await t.settings.resolve()).toEqual(guest);
    expect(t.settings.isLocked()).toBe(false);
  });

  it('CI-C-007 (4) a refused refresh (401) removes the stored session and the account copy with it', async () => {
    const t = make({
      signedIn: true,
      local: { [ACCOUNT_SETTINGS_KEY]: JSON.stringify(accountCopy(ACCOUNT)) },
      routes: { 'POST /api/v1/auth/refresh': () => err(401, 'UNAUTHENTICATED', '登录已过期') },
    });
    expect(await t.settings.resolve()).toEqual(DEFAULT_SETTINGS);
    expect(await storedAccount(t.store)).toBeNull();
    expect(await t.store.get(REFRESH_TOKEN_USER_KEY)).toBeNull();
  });

  it('CI-C-007 (4) another window logs out while this panel is offline: the storage event switches to the guest copy', async () => {
    const listeners = new Set<(k: string) => void>();
    const t = make({
      signedIn: true,
      local: { [ACCOUNT_SETTINGS_KEY]: JSON.stringify(accountCopy(ACCOUNT)) },
      routes: { 'POST /api/v1/auth/refresh': () => err(503, 'SERVICE_UNAVAILABLE', '') },
      wrap: (s) => ({ ...s, onChange: (fn) => (listeners.add(fn), () => listeners.delete(fn)) }),
    });
    expect((await t.settings.resolve())!.skip_domains).toEqual(['bank.example']);
    // the other window removes the token only (its own settings store may be gone already)
    await t.store.remove(REFRESH_TOKEN_KEY);
    await t.store.remove(REFRESH_TOKEN_USER_KEY);
    listeners.forEach((l) => l(REFRESH_TOKEN_KEY));
    await vi.waitFor(() => expect(t.settings.getState()).toEqual(DEFAULT_SETTINGS));
    await vi.waitFor(async () => expect(await storedAccount(t.store)).toBeNull());
  });

  it('PR review 2: a read that overlaps the logout does not put the old account copy back', async () => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((r) => (release = r));
    let slow = false;
    const t = make({
      signedIn: true,
      routes: {
        [`GET ${SETTINGS}`]: () => json(200, ACCOUNT),
        'POST /api/v1/auth/logout': () => json(204, undefined),
      },
      wrap: (s) => ({
        ...s,
        get: async (k) => {
          const v = await s.get(k);
          if (slow && k === ACCOUNT_SETTINGS_KEY) {
            slow = false; // only this one read is held: it is made before logout and answered after it
            await gate;
          }
          return v;
        },
        onChange: () => () => undefined,
      }),
    });
    await t.settings.resolve();
    expect(t.settings.getState().skip_domains).toEqual(['bank.example']);
    slow = true;
    const reading = (t.settings as unknown as { readLocal(): Promise<void> }).readLocal();
    await t.session.logout();
    await vi.waitFor(async () => expect(await storedAccount(t.store)).toBeNull());
    expect(t.settings.getState()).toEqual(DEFAULT_SETTINGS);
    release();
    await reading;
    expect(t.settings.getState()).toEqual(DEFAULT_SETTINGS);
  });

  it('CI-C-007 (4) another user signs in: the previous account copy is not used before this account is read', async () => {
    const t = make({
      signedIn: true,
      local: {
        [ACCOUNT_SETTINGS_KEY]: JSON.stringify({ user_id: 'someone-else', settings: ACCOUNT }),
      },
      routes: { [`GET ${SETTINGS}`]: () => new Promise<Response>(() => undefined) },
    });
    expect(await t.settings.resolve(50)).toEqual(DEFAULT_SETTINGS);
  });

  it('signed in: no change is sent on top of a local copy that was never synced with the account', async () => {
    const t = make({
      signedIn: true,
      routes: { [`GET ${SETTINGS}`]: () => err(503, 'SERVICE_UNAVAILABLE', '') },
    });
    expect((await t.settings.update({ full_url_lookup: false }))?.message).toBe(MSG_SAVE_FAILED);
    expect(t.calls.filter((c) => c.method === 'PUT')).toHaveLength(0);
  });
});
