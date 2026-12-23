import { describe, expect, it } from 'vitest';
import { makeApi } from '../api/http';
import { ExtSession, REFRESH_TOKEN_KEY } from '../auth/session';
import { memoryStore } from '../lib/storage';
import { BASE, err, json, mockFetch, tokenPair, type Handler } from '../test/fakeApi';
import {
  DEFAULT_SETTINGS,
  MSG_SAVE_FAILED,
  PrivacySettingsStore,
  SETTINGS_KEY,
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
}) {
  const m = mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...opts.routes });
  const store = memoryStore({
    ...(opts.signedIn ? { [REFRESH_TOKEN_KEY]: 'rt1' } : {}),
    ...opts.local,
  });
  const session = new ExtSession({ store, baseUrl: BASE, fetchFn: m.fetchFn, locks: null });
  const settings = new PrivacySettingsStore({ store, session, api: makeApi(BASE, session.fetch) });
  return { ...m, store, settings, session };
}

const stored = async (store: ReturnType<typeof memoryStore>) =>
  JSON.parse((await store.get(SETTINGS_KEY)) ?? 'null') as unknown;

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
    expect(await stored(t.store)).toEqual(t.settings.getState());
    expect(t.calls.filter((c) => c.path === SETTINGS)).toHaveLength(0);
  });

  it('a stored list is cleaned when read: bad entries dropped, at most 200', async () => {
    const many = Array.from({ length: 250 }, (_, i) => `site${i}.example`);
    const t = make({
      local: {
        [SETTINGS_KEY]: JSON.stringify({ full_url_lookup: 'no', skip_domains: ['bad host', ...many] }),
      },
    });
    const s = (await t.settings.resolve())!;
    expect(s.full_url_lookup).toBe(true); // not a boolean: the default
    expect(s.skip_domains).toHaveLength(SKIP_MAX);
    expect(s.skip_domains[0]).toBe('site0.example');
  });

  it('signed in: the account settings replace the local copy (login: the account wins)', async () => {
    const t = make({
      signedIn: true,
      local: { [SETTINGS_KEY]: JSON.stringify({ ...DEFAULT_SETTINGS, skip_domains: ['local.example'] }) },
      routes: { [`GET ${SETTINGS}`]: () => json(200, ACCOUNT) },
    });
    const s = await t.settings.resolve();
    expect(s).toEqual({ full_url_lookup: false, auto_hint: false, skip_domains: ['bank.example'] });
    expect(await stored(t.store)).toEqual(s);
    const get = t.calls.find((c) => c.path === SETTINGS)!;
    expect(get.auth).toBe('Bearer at2');
    await t.settings.resolve(); // read once per user and panel
    expect(t.calls.filter((c) => c.path === SETTINGS)).toHaveLength(1);
  });

  it('signed in, the account settings cannot be read in time: the local copy is used', async () => {
    const local = { ...DEFAULT_SETTINGS, full_url_lookup: false };
    const t = make({
      signedIn: true,
      local: { [SETTINGS_KEY]: JSON.stringify(local) },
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
    expect(await stored(t.store)).toEqual(t.settings.getState());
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
    expect(await stored(t.store)).toEqual(before);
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
