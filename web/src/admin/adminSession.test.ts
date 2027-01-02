import { beforeEach, describe, expect, it, vi } from 'vitest';
import { makeClient } from '../api/client';
import { memoryStore } from '../lib/storage';
import { ADMIN, adminTokenPair } from '../test/admins';
import { apiError, json, mockFetch } from '../test/fetchMock';
import { ADMIN_SESSION_KEY, AdminSession, asAdminWebClient } from './adminSession';
import { safeAdminRedirect } from './menu';

const BASE = 'http://localhost';

function setup() {
  const storage = memoryStore();
  const s = new AdminSession({ storage, baseUrl: BASE, locks: null });
  const api = makeClient(BASE, s.fetch);
  return { storage, s, api };
}

beforeEach(() => vi.unstubAllGlobals());

describe('NFR-SEC admin session (CI-A-035 (2))', () => {
  it('no marker: init sends nothing and the state is guest', async () => {
    const m = mockFetch({});
    const { s } = setup();
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(m.calls).toHaveLength(0);
  });

  it('401 UNAUTHENTICATED on an admin call: one refresh (single-flight for parallel calls), one retry each', async () => {
    let refreshes = 0;
    const m = mockFetch({
      'POST /admin/api/v1/auth/refresh': () => json(200, adminTokenPair(++refreshes + 1)),
      'GET /admin/api/v1/me': (c) =>
        c.auth === 'Bearer admin-access-1'
          ? apiError(401, 'UNAUTHENTICATED', '请重新登录')
          : json(200, ADMIN),
    });
    const { s, api, storage } = setup();
    s.signIn(adminTokenPair(1));
    expect(storage.getItem(ADMIN_SESSION_KEY)).toBe(ADMIN.id);
    const [a, b] = await Promise.all([api.GET('/admin/api/v1/me'), api.GET('/admin/api/v1/me')]);
    expect(a.data).toEqual(ADMIN);
    expect(b.data).toEqual(ADMIN);
    expect(m.to('POST', '/admin/api/v1/auth/refresh')).toHaveLength(1);
    expect(m.to('GET', '/admin/api/v1/me').map((c) => c.auth)).toEqual([
      'Bearer admin-access-1',
      'Bearer admin-access-1',
      'Bearer admin-access-2',
      'Bearer admin-access-2',
    ]);
  });

  it.each([
    [401, 'UNAUTHENTICATED', 'expired'],
    [403, 'FORBIDDEN', 'forbidden'],
    [403, 'ACCOUNT_BANNED', 'banned'],
  ])('a refresh refused with %i %s signs out (%s) and removes the marker', async (status, code, reason) => {
    mockFetch({ 'POST /admin/api/v1/auth/refresh': () => apiError(status, code, 'x') });
    const { s, storage } = setup();
    storage.setItem(ADMIN_SESSION_KEY, ADMIN.id);
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(s.signOutReason()).toBe(reason);
    expect(storage.getItem(ADMIN_SESSION_KEY)).toBeNull();
  });

  it('without Web Locks a refused refresh (another tab won the race) is tried once more', async () => {
    const m = mockFetch({
      'POST /admin/api/v1/auth/refresh': [
        () => apiError(401, 'UNAUTHENTICATED', 'x'),
        () => json(200, adminTokenPair(2)),
      ],
    });
    const { s, storage } = setup();
    storage.setItem(ADMIN_SESSION_KEY, ADMIN.id);
    await s.init();
    expect(s.getState().status).toBe('admin');
    expect(m.to('POST', '/admin/api/v1/auth/refresh')).toHaveLength(2);
  });

  it('with Web Locks a 401 on refresh is final (one request)', async () => {
    const m = mockFetch({ 'POST /admin/api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', 'x') });
    const storage = memoryStore();
    const locks = { request: (_: string, fn: () => Promise<boolean>) => fn() } as unknown as Pick<
      LockManager,
      'request'
    >;
    const s = new AdminSession({ storage, baseUrl: BASE, locks });
    storage.setItem(ADMIN_SESSION_KEY, ADMIN.id);
    await s.init();
    expect(s.signOutReason()).toBe('expired');
    expect(m.to('POST', '/admin/api/v1/auth/refresh')).toHaveLength(1);
  });

  it('a transient refresh failure (503) keeps the marker for the next try', async () => {
    mockFetch({ 'POST /admin/api/v1/auth/refresh': () => apiError(503, 'SERVICE_UNAVAILABLE', 'x') });
    const { s, storage } = setup();
    storage.setItem(ADMIN_SESSION_KEY, ADMIN.id);
    await s.init();
    expect(s.getState().status).toBe('guest');
    expect(storage.getItem(ADMIN_SESSION_KEY)).toBe(ADMIN.id);
  });

  it('another tab logged out: this tab follows without a request', async () => {
    const m = mockFetch({});
    const { s, storage } = setup();
    s.signIn(adminTokenPair(1));
    storage.removeItem(ADMIN_SESSION_KEY);
    s.syncFromStorage(ADMIN_SESSION_KEY);
    expect(s.getState().status).toBe('guest');
    expect(s.signOutReason()).toBe('other-tab');
    expect(m.calls).toHaveLength(0);
  });

  it('cookie mode only for /admin/api/v1/auth/: the website auth paths and other admin paths are left alone', () => {
    const h = (p: string) => asAdminWebClient(new Request(`${BASE}${p}`)).headers.get('X-YT-Client');
    expect(h('/admin/api/v1/auth/refresh')).toBe('web');
    expect(h('/admin/api/v1/me')).toBeNull();
    expect(h('/api/v1/auth/refresh')).toBeNull();
  });

  it('the redirect after sign-in is a console page only', () => {
    expect(safeAdminRedirect('/admin/tickets/01H?x=1')).toBe('/admin/tickets/01H?x=1');
    expect(safeAdminRedirect('/admin')).toBe('/admin');
    expect(safeAdminRedirect('/admin/login')).toBe('/admin');
    expect(safeAdminRedirect('/settings')).toBe('/admin');
    expect(safeAdminRedirect('https://evil.example/admin')).toBe('/admin');
    expect(safeAdminRedirect('/admin\\@evil')).toBe('/admin');
    expect(safeAdminRedirect(null)).toBe('/admin');
  });
});
