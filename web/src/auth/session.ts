import createClient from 'openapi-fetch';
import type { components, paths } from '../api/schema';
import { localStore, type KeyValueStore } from '../lib/storage';

/**
 * Session of the website (FR-AC-1, conventions §7).
 *
 * - The access token (15 min) lives in memory only. The refresh token (7 days, rotating: the old one is revoked
 *   on use) is the `HttpOnly` cookie `yt_rt` (CI-O-012 (2)): the page never sees it. Every call to
 *   `/api/v1/auth/` sends `X-YT-Client: web` (cookie mode) with same-origin credentials; refresh and logout send
 *   an empty `refresh_token`, and the one in answers is ignored. Nothing secret is written to web storage.
 * - Local storage keeps only `yt.session_user`, the id of the signed-in user. It tells a reload whether to call
 *   refresh (a guest sends no request) and lets other tabs follow a sign-in, a logout or an account switch.
 * - `fetch` is the fetch the API client uses. It adds `Authorization`, refreshes once and retries once when the
 *   server answers 401 `UNAUTHENTICATED`, and reports 401 `LOGIN_REQUIRED` so the page opens the login prompt.
 * - Refresh is single-flight in the tab and, where the browser has Web Locks, across tabs. Two parallel refreshes
 *   with the same cookie: the loser gets 401. Without Web Locks a refused refresh is tried once more, because the
 *   winner's answer has usually replaced the cookie by then.
 * - Only a missing token means guest (CI-044): a remembered session is refreshed before any request goes out.
 */
export type UserMe = components['schemas']['UserMe'];
export type TokenPair = components['schemas']['TokenPair'];

/**
 * Where versions before CI-O-012 (2) kept the refresh token. Read once at start to remove a leftover one; nothing
 * writes it any more.
 */
export const LEGACY_REFRESH_TOKEN_KEY = 'yt.refresh_token';
/** Id of the signed-in user (not secret): says the cookie should hold a session; lets tabs follow each other. */
export const SESSION_USER_KEY = 'yt.session_user';
/** Header that selects cookie mode for the refresh token (CI-O-012 (2)). */
export const CLIENT_HEADER = 'X-YT-Client';
const REFRESH_LOCK = 'yt.auth.refresh';
/** Refresh this long before the access token expires, so a request does not fly with a dying token. */
const EXPIRY_SKEW_MS = 30_000;

export type SessionState =
  | { status: 'loading'; user: null }
  | { status: 'guest'; user: null }
  | { status: 'user'; user: UserMe };

export type SessionEvent =
  | { type: 'login-required' }
  | { type: 'signed-out'; reason: 'logout' | 'expired' | 'banned' | 'other-tab' };

export interface SessionDeps {
  storage?: KeyValueStore;
  baseUrl?: string;
  now?: () => number;
  /** Web Locks; `null` disables them (tests). Defaults to `navigator.locks` when present. */
  locks?: Pick<LockManager, 'request'> | null;
}

// Anchored: the admin API has its own `/admin/api/v1/auth/…`, which must never get the website's header.
const AUTH_PUBLIC = /^\/api\/v1\/auth\/(login|register|refresh)$/;
const AUTH_PATH = /^\/api\/v1\/auth\//;

/**
 * A call to `/api/v1/auth/` selects cookie mode and carries cookies. The cookie is `SameSite=Strict` and the API is
 * on the site's own origin (Nginx; the Vite proxy in dev), so `same-origin` is enough and no cookie ever goes to
 * another origin. Other calls are left as they are.
 */
export function asWebClient(req: Request): Request {
  if (!AUTH_PATH.test(new URL(req.url).pathname)) return req;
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

export class Session {
  private state: SessionState = { status: 'loading', user: null };
  private accessToken: string | null = null;
  private accessExpiresAt = 0;
  private refreshing: Promise<boolean> | null = null;
  private readonly listeners = new Set<() => void>();
  private readonly eventListeners = new Set<(e: SessionEvent) => void>();
  private readonly storage: KeyValueStore;
  private readonly now: () => number;
  private readonly locks: Pick<LockManager, 'request'> | null;
  /** Client for refresh and logout: plain fetch, so a refresh never recurses into `this.fetch`. */
  private readonly raw;

  constructor(deps: SessionDeps = {}) {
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
      fetch: (req: Request) => globalThis.fetch(asWebClient(req)),
    });
  }

  // ---- state for React (useSyncExternalStore) ----

  getState = (): SessionState => this.state;

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  onEvent(fn: (e: SessionEvent) => void): () => void {
    this.eventListeners.add(fn);
    return () => this.eventListeners.delete(fn);
  }

  private set(next: SessionState) {
    this.state = next;
    this.listeners.forEach((l) => l());
  }

  private emit(e: SessionEvent) {
    this.eventListeners.forEach((l) => l(e));
  }

  // ---- lifecycle ----

  private initializing: Promise<void> | null = null;

  /**
   * On page load (once): a remembered session is restored from the cookie; otherwise the visitor is a guest and
   * no request is sent.
   *
   * A refresh token left in local storage by an older version signs the user out: it is removed and no request
   * is sent. It cannot be moved to the cookie, because a body-mode refresh answers in the body again ("a new token
   * goes back the way the old one came", conventions §7), so keeping the session would mean storing a token again.
   */
  init(): Promise<void> {
    this.initializing ??= (async () => {
      if (this.storage.getItem(LEGACY_REFRESH_TOKEN_KEY) !== null) {
        this.storage.removeItem(LEGACY_REFRESH_TOKEN_KEY);
        const hadUser = this.storage.getItem(SESSION_USER_KEY) !== null;
        this.storage.removeItem(SESSION_USER_KEY);
        this.set({ status: 'guest', user: null });
        // Say why the user is a guest now (AuthBridge listens before it calls init).
        if (hadUser) this.emit({ type: 'signed-out', reason: 'expired' });
        return;
      }
      if (!this.storage.getItem(SESSION_USER_KEY)) {
        this.set({ status: 'guest', user: null });
        return;
      }
      await this.refresh();
    })();
    return this.initializing;
  }

  /** Tests only: forget everything in memory and go back to `loading`. */
  resetForTests(): void {
    this.accessToken = null;
    this.accessExpiresAt = 0;
    this.refreshing = null;
    this.initializing = null;
    this.state = { status: 'loading', user: null };
  }

  /**
   * Signs the user in with the answer of login, register or refresh. The refresh token of the answer is ignored:
   * in cookie mode it is the empty string, and no token is written to web storage whatever the server sends.
   */
  signIn(pair: TokenPair): void {
    this.accessToken = pair.access_token;
    this.accessExpiresAt = this.now() + pair.expires_in * 1000;
    // Same value on a plain rotation, so other tabs get no storage event; a new id is a sign-in or a switch.
    this.storage.setItem(SESSION_USER_KEY, pair.user.id);
    this.set({ status: 'user', user: pair.user });
  }

  /**
   * Logout revokes the access token and the cookie's refresh token on the server (best effort) and always clears
   * the local session, whatever the answer (also the 401 a server before CI-B-033 gives when the cookie is gone).
   */
  async logout(): Promise<void> {
    this.loggingOut = true;
    try {
      if (this.accessToken || this.storage.getItem(SESSION_USER_KEY)) {
        // A valid access token first: the endpoint needs one. Getting it may rotate the cookie; the server revokes
        // whichever cookie comes with the logout, so the rotated one is the one revoked.
        const token = await this.validAccessToken();
        if (token) {
          await this.raw.POST('/api/v1/auth/logout', {
            headers: { Authorization: `Bearer ${token}` },
            body: { refresh_token: '' },
          });
        }
      }
    } catch {
      // network down: the local session is cleared anyway; the server tokens expire on their own
    } finally {
      this.loggingOut = false;
      this.clear('logout');
    }
  }

  /**
   * Another tab changed `yt.session_user` (`storage` event; a `null` key means the whole storage was cleared).
   * - Marker removed: the other tab logged out (and the server revoked the shared cookie); sign out here too.
   * - This tab is a guest: the other tab signed in; refresh once to follow it (the cookie is shared).
   * - This tab is signed in: refresh only if the marker names another user (account switch). A plain rotation by
   *   the other tab writes the same id, which fires no event and needs nothing: this tab's access token is still
   *   valid and its next refresh sends the newest cookie. Refreshing on every rotation made two signed-in tabs
   *   rotate each other forever (PR #46).
   */
  syncFromStorage(key: string | null): void {
    if (key !== null && key !== SESSION_USER_KEY) return;
    const marked = this.storage.getItem(SESSION_USER_KEY);
    if (!marked) {
      if (this.state.status === 'user') this.clear('other-tab');
      return;
    }
    if (this.state.status === 'user' && marked === this.state.user.id) return;
    void this.refresh();
  }

  private loggingOut = false;

  private clear(reason: Extract<SessionEvent, { type: 'signed-out' }>['reason'] | null) {
    // A refresh that fails during logout must not show 「登录已过期」 (review finding 6).
    if (this.loggingOut && reason === 'expired') reason = 'logout';
    const wasUser = this.state.status === 'user';
    this.accessToken = null;
    this.accessExpiresAt = 0;
    if (reason !== 'other-tab') this.storage.removeItem(SESSION_USER_KEY);
    this.set({ status: 'guest', user: null });
    if (reason && (wasUser || reason === 'banned')) this.emit({ type: 'signed-out', reason });
  }

  // ---- refresh ----

  /** Single-flight refresh. Resolves true when a fresh access token is in memory. */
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
    // Without Web Locks two tabs can refresh with the same cookie at once and the loser gets 401: try once more,
    // the winner's answer has usually replaced the cookie by then. With Web Locks (all current browsers) refreshes
    // across tabs are serialised and a 401 is final.
    const tries = this.locks ? 1 : 2;
    for (let attempt = 0; attempt < tries; attempt++) {
      if (!this.storage.getItem(SESSION_USER_KEY)) {
        // Another tab logged out while this one waited (for the Web Lock, say): say so, not 「登录已过期」.
        this.clear(this.state.status === 'user' ? 'other-tab' : null);
        return false;
      }
      const res = await this.raw
        .POST('/api/v1/auth/refresh', { body: { refresh_token: '' } })
        .catch(() => null);
      if (!res) {
        // network: keep the marker for the next try; without a user the page shows the guest view
        if (this.state.status === 'loading') this.set({ status: 'guest', user: null });
        return false;
      }
      if (res.data) {
        this.signIn(res.data);
        return true;
      }
      const status = res.response.status;
      if (status === 401) continue;
      if (status === 403) {
        this.clear('banned');
        return false;
      }
      // 429 / 503 / 5xx: transient; the server keeps the cookie, so keep the marker for the next try
      if (this.state.status === 'loading') this.set({ status: 'guest', user: null });
      return false;
    }
    this.clear(this.state.status === 'user' ? 'expired' : null);
    return false;
  }

  private async validAccessToken(): Promise<string | null> {
    if (this.refreshing) await this.refreshing;
    if (this.accessToken && this.now() < this.accessExpiresAt - EXPIRY_SKEW_MS) return this.accessToken;
    if (!this.storage.getItem(SESSION_USER_KEY)) return this.accessToken; // no session to refresh
    await this.refresh();
    return this.accessToken;
  }

  // ---- fetch for the API client ----

  fetch = async (request: Request): Promise<Response> => {
    const isAuthPublic = AUTH_PUBLIC.test(new URL(request.url).pathname);
    const retry = request.clone();
    const token = isAuthPublic ? null : await this.validAccessToken();
    const res = await globalThis.fetch(asWebClient(withToken(request, token)));
    if (res.status !== 401 || isAuthPublic) return res;

    const code = await codeOf(res);
    if (code === 'LOGIN_REQUIRED') {
      this.emit({ type: 'login-required' });
      return res;
    }
    if (code === 'UNAUTHENTICATED' && token) {
      // The token was rejected (expired early, revoked). Refresh once and retry once. If a parallel request
      // already refreshed, the token in memory is newer than the rejected one: retry with it, do not rotate again.
      // If another request is refreshing right now, wait for it (single-flight).
      if (this.accessToken === token) {
        this.accessToken = null;
        await this.refresh();
      } else if (this.refreshing) {
        await this.refreshing;
      }
      if (this.accessToken) return globalThis.fetch(asWebClient(withToken(retry, this.accessToken)));
    }
    return res;
  };
}

function withToken(req: Request, token: string | null): Request {
  if (!token) return req;
  const headers = new Headers(req.headers);
  headers.set('Authorization', `Bearer ${token}`);
  return new Request(req, { headers });
}
