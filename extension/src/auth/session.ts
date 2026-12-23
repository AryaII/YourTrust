import { makeApi, type FetchFn, type UiError } from '../api/http';
import type { TokenPair, UserMe } from '../api/types';
import type { KeyValueStore } from '../lib/storage';

/**
 * Session of the side panel (FR-AC-1, conventions §7), the same rules as the website's `web/src/auth/session.ts`:
 *
 * - The access token (15 min) lives in memory only. The rotating refresh token (7 days) is kept in
 *   `chrome.storage.local`, which web pages cannot read, so closing and reopening the panel stays signed in.
 * - `fetch` adds `Authorization`, refreshes once and retries once on 401 `UNAUTHENTICATED`, and reports 401
 *   `LOGIN_REQUIRED` so the panel opens the login prompt.
 * - Refresh is single-flight in the panel and, with Web Locks, across the panels of several windows. If a refresh is
 *   refused but another panel already stored a newer refresh token, it is retried with that one.
 * - Only a missing token means guest (CI-044).
 */
export const REFRESH_TOKEN_KEY = 'yt.refresh_token';
/** The user id of the stored refresh token (not a secret; written and removed together with the token). */
export const REFRESH_TOKEN_USER_KEY = 'yt.refresh_token.user';
const REFRESH_LOCK = 'yt.auth.refresh';
const EXPIRY_SKEW_MS = 30_000;

export type SessionState =
  | { status: 'loading'; user: null }
  | { status: 'guest'; user: null }
  | { status: 'user'; user: UserMe };

export interface SessionDeps {
  store: KeyValueStore;
  baseUrl: string;
  fetchFn?: FetchFn;
  now?: () => number;
  /** Web Locks; `null` disables them (tests). */
  locks?: Pick<LockManager, 'request'> | null;
}

const AUTH_PUBLIC = /\/api\/v1\/auth\/(login|register|refresh)$/;

async function codeOf(res: Response): Promise<string | undefined> {
  try {
    const body: unknown = await res.clone().json();
    const code = (body as { code?: unknown } | null)?.code;
    return typeof code === 'string' ? code : undefined;
  } catch {
    return undefined;
  }
}

export class ExtSession {
  private state: SessionState = { status: 'loading', user: null };
  private accessToken: string | null = null;
  private accessExpiresAt = 0;
  private refreshing: Promise<boolean> | null = null;
  private initializing: Promise<void> | null = null;
  private readonly listeners = new Set<() => void>();
  private readonly loginRequired = new Set<() => void>();
  private readonly store: KeyValueStore;
  private readonly now: () => number;
  private readonly locks: Pick<LockManager, 'request'> | null;
  private readonly rawFetch: FetchFn;
  /** Client for login and refresh themselves: plain fetch, so they never recurse into `this.fetch`. */
  private readonly raw;

  constructor(deps: SessionDeps) {
    this.store = deps.store;
    this.now = deps.now ?? Date.now;
    this.rawFetch = deps.fetchFn ?? ((r) => globalThis.fetch(r));
    this.locks =
      deps.locks !== undefined
        ? deps.locks
        : typeof navigator !== 'undefined' && navigator.locks
          ? navigator.locks
          : null;
    this.raw = makeApi(deps.baseUrl, this.rawFetch);
    deps.store.onChange?.((key) => {
      if (key === REFRESH_TOKEN_KEY) void this.syncFromStore();
    });
  }

  getState = (): SessionState => this.state;

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  /** 401 `LOGIN_REQUIRED` from any call: the panel opens the login prompt. */
  onLoginRequired(fn: () => void): () => void {
    this.loginRequired.add(fn);
    return () => this.loginRequired.delete(fn);
  }

  private set(next: SessionState) {
    this.state = next;
    this.listeners.forEach((l) => l());
  }

  /** Once per panel: a stored refresh token restores the session, otherwise the user is a guest. */
  init(): Promise<void> {
    this.initializing ??= (async () => {
      if (!(await this.store.get(REFRESH_TOKEN_KEY))) {
        this.set({ status: 'guest', user: null });
        return;
      }
      await this.refresh();
    })();
    return this.initializing;
  }

  async signIn(pair: TokenPair): Promise<void> {
    this.accessToken = pair.access_token;
    this.accessExpiresAt = this.now() + pair.expires_in * 1000;
    await this.store.set(REFRESH_TOKEN_KEY, pair.refresh_token);
    await this.store.set(REFRESH_TOKEN_USER_KEY, pair.user.id);
    this.set({ status: 'user', user: pair.user });
  }

  /** Password login (FR-AC-1). Returns the error to show, or null. The password is never stored or logged. */
  async login(account: string, password: string): Promise<UiError | null> {
    const r = await this.raw.POST('/api/v1/auth/login', { body: { account, password } });
    if (r.error) return r.error;
    await this.signIn(r.data);
    return null;
  }

  /** Whether a refresh token is stored on this device: false only after logout or a refused refresh (CI-044). */
  async hasStoredLogin(): Promise<boolean> {
    return !!(await this.store.get(REFRESH_TOKEN_KEY));
  }

  /**
   * The id of the user the stored refresh token belongs to, or null (no token, or a token stored before the id was
   * kept). Lets the privacy settings tell whose account copy applies while the session is not restored yet.
   */
  async storedLoginUserId(): Promise<string | null> {
    const [rt, uid] = await Promise.all([
      this.store.get(REFRESH_TOKEN_KEY),
      this.store.get(REFRESH_TOKEN_USER_KEY),
    ]);
    return rt && uid ? uid : null;
  }

  /** Revokes the refresh token on the server (best effort) and always clears the local session. */
  async logout(): Promise<void> {
    try {
      const token = await this.validAccessToken();
      const rt = await this.store.get(REFRESH_TOKEN_KEY);
      if (token) {
        await this.raw.POST('/api/v1/auth/logout', {
          headers: { Authorization: `Bearer ${token}` },
          body: rt ? { refresh_token: rt } : undefined,
        });
      }
    } finally {
      await this.clear(true);
    }
  }

  private async clear(removeStored: boolean) {
    this.accessToken = null;
    this.accessExpiresAt = 0;
    if (removeStored) {
      await this.store.remove(REFRESH_TOKEN_KEY);
      await this.store.remove(REFRESH_TOKEN_USER_KEY);
    }
    this.set({ status: 'guest', user: null });
  }

  /** Another window's panel signed in or out. */
  private async syncFromStore() {
    const rt = await this.store.get(REFRESH_TOKEN_KEY);
    if (!rt) {
      if (this.state.status === 'user') await this.clear(false);
    } else if (this.state.status !== 'user') {
      await this.refresh();
    }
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
    for (let attempt = 0; attempt < 2; attempt++) {
      const rt = await this.store.get(REFRESH_TOKEN_KEY);
      if (!rt) {
        await this.clear(false);
        return false;
      }
      const r = await this.raw.POST('/api/v1/auth/refresh', { body: { refresh_token: rt } });
      if (r.data) {
        await this.signIn(r.data);
        return true;
      }
      if (r.error.code === 'NETWORK' || (r.error.status ?? 0) >= 500 || r.error.status === 429) {
        // keep the refresh token for the next try; without a user the panel shows the guest view
        if (this.state.status === 'loading') this.set({ status: 'guest', user: null });
        return false;
      }
      // Refused (401, 403 banned). Another panel may have rotated the token meanwhile: retry with the newer one.
      if (r.error.status === 401 && (await this.store.get(REFRESH_TOKEN_KEY)) !== rt) continue;
      await this.clear(true);
      return false;
    }
    await this.clear(true);
    return false;
  }

  private async validAccessToken(): Promise<string | null> {
    if (this.accessToken && this.now() < this.accessExpiresAt - EXPIRY_SKEW_MS) return this.accessToken;
    if (!this.accessToken && this.state.status !== 'user' && !(await this.store.get(REFRESH_TOKEN_KEY)))
      return null;
    return (await this.refresh()) ? this.accessToken : null;
  }

  /** The fetch the panel's API client uses. */
  fetch: FetchFn = async (req) => {
    if (AUTH_PUBLIC.test(new URL(req.url).pathname)) return this.rawFetch(req);
    await this.init();
    const retry = req.clone();
    const token = await this.validAccessToken();
    const res = await this.rawFetch(withToken(req, token));
    if (res.status !== 401) return res;
    const code = await codeOf(res);
    if (code === 'UNAUTHENTICATED' && token) {
      if (await this.refresh()) return this.rawFetch(withToken(retry, this.accessToken));
      return res;
    }
    if (code === 'LOGIN_REQUIRED') this.loginRequired.forEach((l) => l());
    return res;
  };
}

function withToken(req: Request, token: string | null): Request {
  if (!token) return req;
  const headers = new Headers(req.headers);
  headers.set('Authorization', `Bearer ${token}`);
  return new Request(req, { headers });
}
