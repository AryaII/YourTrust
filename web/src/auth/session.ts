import createClient from 'openapi-fetch';
import type { components, paths } from '../api/schema';
import { localStore, type KeyValueStore } from '../lib/storage';

/**
 * Session of the website (FR-AC-1, conventions §7).
 *
 * - The access token (15 min) lives in memory only. The refresh token (7 days, rotating: the old one is revoked
 *   on use) is kept in local storage so a reload or a second tab stays signed in.
 * - `fetch` is the fetch the API client uses. It adds `Authorization`, refreshes once and retries once when the
 *   server answers 401 `UNAUTHENTICATED`, and reports 401 `LOGIN_REQUIRED` so the page opens the login prompt.
 * - Refresh is single-flight in the tab and, where the browser has Web Locks, across tabs. Rotation means two
 *   parallel refreshes with the same token would sign the user out; if a refresh is refused but another tab has
 *   already stored a newer refresh token, it is retried with that one.
 * - Only a missing token means guest (CI-044): a stored refresh token is used before any request goes out.
 */
export type UserMe = components['schemas']['UserMe'];
export type TokenPair = components['schemas']['TokenPair'];

export const REFRESH_TOKEN_KEY = 'yt.refresh_token';
/** Id of the user the stored refresh token belongs to (not secret; lets other tabs detect an account switch). */
export const SESSION_USER_KEY = 'yt.session_user';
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

const AUTH_PUBLIC = /\/api\/v1\/auth\/(login|register|refresh)$/;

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
  /** Client for the refresh call itself: plain fetch, so a refresh never recurses into `this.fetch`. */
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
      fetch: (req: Request) => globalThis.fetch(req),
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

  /** On page load (once): a stored refresh token restores the session, otherwise the visitor is a guest. */
  init(): Promise<void> {
    this.initializing ??= (async () => {
      if (!this.storage.getItem(REFRESH_TOKEN_KEY)) {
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

  /** Stores a token pair from login, register or refresh and signs the user in. */
  signIn(pair: TokenPair): void {
    this.accessToken = pair.access_token;
    this.accessExpiresAt = this.now() + pair.expires_in * 1000;
    // The user id first: a tab that sees the new refresh token reads it to tell a rotation from an account switch.
    this.storage.setItem(SESSION_USER_KEY, pair.user.id);
    this.storage.setItem(REFRESH_TOKEN_KEY, pair.refresh_token);
    this.set({ status: 'user', user: pair.user });
  }

  /** Logout revokes the refresh token on the server (best effort) and always clears the local session. */
  async logout(): Promise<void> {
    this.loggingOut = true;
    try {
      if (this.accessToken || this.storage.getItem(REFRESH_TOKEN_KEY)) {
        // Get a valid access token first: that may rotate the refresh token, and the one to revoke is the
        // rotated one (review finding 1), so read it only afterwards.
        const token = await this.validAccessToken();
        const rt = this.storage.getItem(REFRESH_TOKEN_KEY);
        if (token) {
          await this.raw.POST('/api/v1/auth/logout', {
            headers: { Authorization: `Bearer ${token}` },
            body: rt ? { refresh_token: rt } : undefined,
          });
        }
      }
    } catch {
      // network down: the local session is cleared anyway; the server token expires on its own
    } finally {
      this.loggingOut = false;
      this.clear('logout');
    }
  }

  /**
   * Another tab changed the session in storage (`storage` event).
   * - Token removed: the other tab logged out; sign out here too.
   * - This tab is a guest: the other tab signed in; refresh once to follow it.
   * - This tab is signed in: refresh only if the stored user differs (account switch). A plain rotation by the
   *   other tab needs nothing: this tab's access token is still valid and its next refresh reads the newest
   *   refresh token. Refreshing on every rotation made two signed-in tabs rotate each other forever (PR #46).
   */
  syncFromStorage(key: string | null): void {
    if (key !== null && key !== REFRESH_TOKEN_KEY && key !== SESSION_USER_KEY) return;
    if (!this.storage.getItem(REFRESH_TOKEN_KEY)) {
      if (this.state.status === 'user') this.clear('other-tab');
      return;
    }
    if (this.state.status === 'user' && this.storage.getItem(SESSION_USER_KEY) === this.state.user.id) return;
    void this.refresh();
  }

  private loggingOut = false;

  private clear(reason: Extract<SessionEvent, { type: 'signed-out' }>['reason'] | null) {
    // A refresh that fails during logout must not show 「登录已过期」 (review finding 6).
    if (this.loggingOut && reason === 'expired') reason = 'logout';
    const wasUser = this.state.status === 'user';
    this.accessToken = null;
    this.accessExpiresAt = 0;
    if (reason !== 'other-tab') {
      this.storage.removeItem(REFRESH_TOKEN_KEY);
      this.storage.removeItem(SESSION_USER_KEY);
    }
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
    // Two tries: the second one only when another tab rotated the token while ours was in flight.
    for (let attempt = 0; attempt < 2; attempt++) {
      const rt = this.storage.getItem(REFRESH_TOKEN_KEY);
      if (!rt) {
        this.clear(this.state.status === 'user' ? 'expired' : null);
        return false;
      }
      const res = await this.raw
        .POST('/api/v1/auth/refresh', { body: { refresh_token: rt } })
        .catch(() => null);
      if (!res) {
        // network: keep the refresh token for the next try; without a user the page shows the guest view
        if (this.state.status === 'loading') this.set({ status: 'guest', user: null });
        return false;
      }
      if (res.data) {
        this.signIn(res.data);
        return true;
      }
      const status = res.response.status;
      if (status === 401) {
        // Another tab won the rotation. Without Web Locks there is a small window where the winner has not
        // stored its new token yet and this tab signs out; with Web Locks (all current browsers) refreshes
        // across tabs are serialised and the window does not exist.
        if (this.storage.getItem(REFRESH_TOKEN_KEY) !== rt) continue;
        this.clear(this.state.status === 'user' ? 'expired' : null);
        return false;
      }
      if (status === 403) {
        this.clear('banned');
        return false;
      }
      // 429 / 503 / 5xx: transient, keep the refresh token
      if (this.state.status === 'loading') this.set({ status: 'guest', user: null });
      return false;
    }
    this.clear(this.state.status === 'user' ? 'expired' : null);
    return false;
  }

  private async validAccessToken(): Promise<string | null> {
    if (this.refreshing) await this.refreshing;
    if (this.accessToken && this.now() < this.accessExpiresAt - EXPIRY_SKEW_MS) return this.accessToken;
    if (!this.storage.getItem(REFRESH_TOKEN_KEY)) return this.accessToken; // nothing to refresh with
    await this.refresh();
    return this.accessToken;
  }

  // ---- fetch for the API client ----

  fetch = async (request: Request): Promise<Response> => {
    const isAuthPublic = AUTH_PUBLIC.test(new URL(request.url).pathname);
    const retry = request.clone();
    const token = isAuthPublic ? null : await this.validAccessToken();
    const res = await globalThis.fetch(withToken(request, token));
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
      if (this.accessToken) return globalThis.fetch(withToken(retry, this.accessToken));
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
