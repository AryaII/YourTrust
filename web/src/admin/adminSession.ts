import createClient from 'openapi-fetch';
import type { components, paths } from '../api/schema';
import { localStore, type KeyValueStore } from '../lib/storage';
import { CLIENT_HEADER } from '../auth/session';

/**
 * Session of the admin console (CI-A-035 (2), docs/conventions.md §7), separate from the website's session.
 *
 * - The admin access token (aud=admin, 15 min) lives in memory only. The admin refresh token is the `HttpOnly`
 *   cookie `yt_admin_rt` and the trusted-device token the cookie `yt_admin_device` (both `Path=/admin/api/v1/auth`):
 *   every call under `/admin/api/v1/auth/` sends `X-YT-Client: web` with same-origin credentials, so the page never
 *   sees either token. Refresh and logout send an empty `refresh_token`; tokens in answers are ignored.
 * - Local storage keeps only `yt.admin_session`, the id of the signed-in admin (not secret): a reload calls refresh
 *   only when it is there, and other tabs follow a sign-in or a logout.
 * - `fetch` adds the admin access token, refreshes once and retries once on 401 `UNAUTHENTICATED`. A refresh that is
 *   refused (the 8 hours are over, no admin role left, banned) signs the admin out; the console shows its login page.
 */
export type AdminMe = components['schemas']['AdminMe'];
export type AdminTokenPair = components['schemas']['AdminTokenPair'];

export const ADMIN_SESSION_KEY = 'yt.admin_session';
const REFRESH_LOCK = 'yt.admin.refresh';
const EXPIRY_SKEW_MS = 30_000;

export type AdminSessionState =
  | { status: 'loading'; admin: null }
  | { status: 'guest'; admin: null }
  | { status: 'admin'; admin: AdminMe };

/** Why the admin was signed out, for the login page's notice. */
export type AdminSignOutReason = 'logout' | 'expired' | 'forbidden' | 'banned' | 'other-tab';

export interface AdminSessionDeps {
  storage?: KeyValueStore;
  baseUrl?: string;
  now?: () => number;
  locks?: Pick<LockManager, 'request'> | null;
}

const ADMIN_API = /^\/admin\/api\/v1\//;
const ADMIN_AUTH = /^\/admin\/api\/v1\/auth\//;
/** Operations that take no access token (the contract's `security: []`). */
const ADMIN_PUBLIC = /^\/admin\/api\/v1\/auth\/(login|verify-2fa|refresh)$/;

/** Cookie mode for the admin auth calls; every other request is left as it is. */
export function asAdminWebClient(req: Request): Request {
  if (!ADMIN_AUTH.test(new URL(req.url).pathname)) return req;
  const headers = new Headers(req.headers);
  headers.set(CLIENT_HEADER, 'web');
  return new Request(req, { headers, credentials: 'same-origin' });
}

async function codeOf(res: Response): Promise<string | undefined> {
  try {
    const body: unknown = await res.clone().json();
    if (typeof body === 'object' && body !== null && typeof (body as { code?: unknown }).code === 'string') {
      return (body as { code: string }).code;
    }
  } catch {
    // not JSON
  }
  return undefined;
}

export class AdminSession {
  private state: AdminSessionState = { status: 'loading', admin: null };
  private accessToken: string | null = null;
  private accessExpiresAt = 0;
  private refreshing: Promise<boolean> | null = null;
  private initializing: Promise<void> | null = null;
  private lastReason: AdminSignOutReason | null = null;
  private readonly listeners = new Set<() => void>();
  private readonly storage: KeyValueStore;
  private readonly now: () => number;
  private readonly locks: Pick<LockManager, 'request'> | null;
  private readonly raw;

  constructor(deps: AdminSessionDeps = {}) {
    this.storage = deps.storage ?? localStore();
    this.now = deps.now ?? Date.now;
    this.locks =
      deps.locks !== undefined
        ? deps.locks
        : typeof navigator !== 'undefined' && navigator.locks
          ? navigator.locks
          : null;
    this.raw = createClient<paths>({
      baseUrl: deps.baseUrl ?? '',
      fetch: (req: Request) => globalThis.fetch(asAdminWebClient(req)),
    });
  }

  getState = (): AdminSessionState => this.state;

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  /** The reason of the last sign-out, for the login page; cleared by the next sign-in. */
  signOutReason(): AdminSignOutReason | null {
    return this.lastReason;
  }

  private set(next: AdminSessionState) {
    this.state = next;
    this.listeners.forEach((l) => l());
  }

  /** Once per page load: a remembered admin is restored from the cookie; otherwise no request is sent. */
  init(): Promise<void> {
    this.initializing ??= (async () => {
      if (!this.storage.getItem(ADMIN_SESSION_KEY)) {
        this.set({ status: 'guest', admin: null });
        return;
      }
      await this.refresh();
    })();
    return this.initializing;
  }

  /** Tests only. */
  resetForTests(): void {
    this.accessToken = null;
    this.accessExpiresAt = 0;
    this.refreshing = null;
    this.initializing = null;
    this.lastReason = null;
    this.state = { status: 'loading', admin: null };
  }

  /** Signs in with the answer of `adminVerify2fa` or `adminRefresh`. `refresh_token` and `device_token` are ignored. */
  signIn(pair: AdminTokenPair): void {
    this.accessToken = pair.access_token;
    this.accessExpiresAt = this.now() + pair.expires_in * 1000;
    this.storage.setItem(ADMIN_SESSION_KEY, pair.admin.id);
    this.lastReason = null;
    this.set({ status: 'admin', admin: pair.admin });
  }

  /** `adminMe` was read again: roles and menus follow the database (CI-A-035 (3)). */
  updateAdmin(admin: AdminMe): void {
    if (this.state.status !== 'admin' || this.state.admin.id !== admin.id) return;
    this.set({ status: 'admin', admin });
  }

  /** `adminMe` answered 403 (no admin role left) or 401 after a refresh: sign out. */
  signOut(reason: AdminSignOutReason): void {
    this.clear(reason);
  }

  /** Revokes the tokens on the server (best effort) and always clears the local session. The device stays trusted. */
  async logout(): Promise<void> {
    try {
      const token = await this.validAccessToken();
      if (token) {
        await this.raw.POST('/admin/api/v1/auth/logout', {
          headers: { Authorization: `Bearer ${token}` },
          body: { refresh_token: '' },
        });
      }
    } catch {
      // network down: cleared anyway; the server tokens expire on their own
    } finally {
      this.clear('logout');
    }
  }

  /** Another tab changed `yt.admin_session`. */
  syncFromStorage(key: string | null): void {
    if (key !== null && key !== ADMIN_SESSION_KEY) return;
    const marked = this.storage.getItem(ADMIN_SESSION_KEY);
    if (!marked) {
      if (this.state.status === 'admin') this.clear('other-tab');
      return;
    }
    if (this.state.status === 'admin' && marked === this.state.admin.id) return;
    void this.refresh();
  }

  private clear(reason: AdminSignOutReason) {
    this.accessToken = null;
    this.accessExpiresAt = 0;
    if (reason !== 'other-tab') this.storage.removeItem(ADMIN_SESSION_KEY);
    this.lastReason = reason;
    this.set({ status: 'guest', admin: null });
  }

  refresh(): Promise<boolean> {
    if (!this.refreshing) {
      const run = () => this.doRefresh();
      const p = this.locks ? this.locks.request(REFRESH_LOCK, run) : run();
      this.refreshing = p.finally(() => {
        this.refreshing = null;
      });
    }
    return this.refreshing;
  }

  private async doRefresh(): Promise<boolean> {
    // Without Web Locks two tabs can refresh with the same cookie at once and the loser gets 401: try once more, the
    // winner's answer has usually replaced the cookie by then (as the website's session does). With Web Locks
    // refreshes across tabs are serialised and a 401 is final.
    const tries = this.locks ? 1 : 2;
    for (let attempt = 0; attempt < tries; attempt++) {
      if (!this.storage.getItem(ADMIN_SESSION_KEY)) {
        this.clear('other-tab');
        return false;
      }
      const res = await this.raw
        .POST('/admin/api/v1/auth/refresh', { body: { refresh_token: '' } })
        .catch(() => null);
      if (res?.data) {
        this.signIn(res.data);
        return true;
      }
      const status = res?.response.status;
      if (status === 401) continue;
      if (status === 403) {
        const code = (res?.error as { code?: unknown } | undefined)?.code;
        this.clear(code === 'ACCOUNT_BANNED' ? 'banned' : 'forbidden');
        return false;
      }
      // network, 429, 5xx: transient, the cookie is kept; without an admin in memory the login page is shown
      if (this.state.status === 'loading') this.set({ status: 'guest', admin: null });
      return false;
    }
    this.clear('expired');
    return false;
  }

  private async validAccessToken(): Promise<string | null> {
    if (this.refreshing) await this.refreshing;
    if (this.accessToken && this.now() < this.accessExpiresAt - EXPIRY_SKEW_MS) return this.accessToken;
    if (!this.storage.getItem(ADMIN_SESSION_KEY)) return this.accessToken;
    await this.refresh();
    return this.accessToken;
  }

  /** The fetch of the admin API client. */
  fetch = async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    if (!ADMIN_API.test(path) || ADMIN_PUBLIC.test(path)) return globalThis.fetch(asAdminWebClient(request));
    const retry = request.clone();
    const token = await this.validAccessToken();
    const res = await globalThis.fetch(asAdminWebClient(withToken(request, token)));
    if (res.status !== 401 || !token) return res;
    if ((await codeOf(res)) !== 'UNAUTHENTICATED') return res;
    if (this.accessToken === token) {
      this.accessToken = null;
      await this.refresh();
    } else if (this.refreshing) {
      await this.refreshing;
    }
    if (this.accessToken) return globalThis.fetch(asAdminWebClient(withToken(retry, this.accessToken)));
    return res;
  };
}

function withToken(req: Request, token: string | null): Request {
  if (!token) return req;
  const headers = new Headers(req.headers);
  headers.set('Authorization', `Bearer ${token}`);
  return new Request(req, { headers });
}
