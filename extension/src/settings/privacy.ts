import type { Api, UiError } from '../api/http';
import type { Settings } from '../api/types';
import type { ExtSession } from '../auth/session';
import type { KeyValueStore } from '../lib/storage';

/**
 * Privacy settings of the side panel (FR-PL-4, spec 13.1): full-URL lookup, automatic hints, the skip list.
 *
 * Two copies on this device (`chrome.storage.local`), under two keys (CI-C-007 (4)):
 * - the guest copy (`GUEST_SETTINGS_KEY`): what a guest set; never sent to the server;
 * - the account copy (`ACCOUNT_SETTINGS_KEY`): the last settings read from or accepted by the account
 *   (`getSettings` / `updateSettings`, table `user_settings`), with the id of its user.
 *
 * Which copy applies:
 * - signed in: the account copy of that user. At sign-in the account is read again and wins (13.1 权限表
 *   「登录时以账号设置为准」). Until it has been read for this user, the guest copy applies.
 * - signed in, but the session cannot be restored right now (network, 5xx; the refresh token is still stored): the
 *   account copy, so a lookup never sends what the account turned off.
 * - signed out (no refresh token): the guest copy. Logging out deletes the account copy from this device, so the
 *   next guest neither sees nor obeys the previous user's list (CI-C-007 (4)).
 *
 * A change by a signed-in user takes effect only when the server accepted it, so the panel never shows a setting
 * that the account does not have. `auto_hint` is stored but has no effect in P0 (CI-C-007 (2)).
 */
export interface PrivacySettings {
  full_url_lookup: boolean;
  auto_hint: boolean;
  skip_domains: string[];
}

/** Defaults of `user_settings` (db/migrations/0001_init.up.sql). */
export const DEFAULT_SETTINGS: PrivacySettings = { full_url_lookup: true, auto_hint: true, skip_domains: [] };
export const GUEST_SETTINGS_KEY = 'yt.settings';
export const ACCOUNT_SETTINGS_KEY = 'yt.settings.account';
/** 13.1: at most 200 domains; `SettingsUpdate.skip_domains` items are at most 255 characters. */
export const SKIP_MAX = 200;
export const SKIP_DOMAIN_MAX_LENGTH = 255;
/** How long a lookup waits for the account settings before it uses the local copy. */
export const SETTINGS_WAIT_MS = 1000;

export const MSG_SKIP_FULL = '名单已满'; // 13.1 交互与限制
export const MSG_SKIP_INVALID = '请输入域名，例如 example.com';
export const MSG_SKIP_DUPLICATE = '已在名单中';
export const MSG_SAVE_FAILED = '设置保存失败，请稍后重试';

const HOST_RE =
  /^(?=.{1,253}$)([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$/;

/**
 * One skip-list entry as the user typed it (a domain or a pasted address) → the stored form: lower case, IDN as
 * punycode, no `www.`, no scheme, port, path or leading `*.` (13.1 「域名转小写并去掉 www.」). Null when it is not a
 * host name or an IP address.
 */
export function normalizeSkipDomain(input: string): string | null {
  let s = input.trim();
  if (!s) return null;
  s = s.replace(/^\*\./, '');
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(s)) s = `http://${s}`;
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    return null;
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return null;
  // the same host rule as normalizeUrl: lower case (WHATWG), punycode, no leading www., IPv6 without brackets
  const host = u.hostname
    .replace(/^(www\.)+/, '')
    .replace(/\.$/, '')
    .replace(/^\[|\]$/g, '');
  if (!host || host.length > SKIP_DOMAIN_MAX_LENGTH) return null;
  if (host.includes(':')) return host; // IPv6, already validated by URL
  return HOST_RE.test(host) ? host : null;
}

/**
 * Whether a page host (as `normalizeUrl` gives it) is on the skip list. An entry covers the host itself and its
 * subdomains: `example.com` also skips `news.example.com` (CI-C-007 (1), owner decision 2026-12-23).
 */
export function isSkipped(host: string, list: readonly string[]): boolean {
  const h = host.toLowerCase();
  return list.some((d) => h === d || (!d.includes(':') && h.endsWith(`.${d}`)));
}

/** Cleans a list read from storage or from the server: normalised, no duplicates, at most 200. */
function cleanList(list: unknown): string[] {
  if (!Array.isArray(list)) return [];
  const out: string[] = [];
  for (const x of list) {
    const d = typeof x === 'string' ? normalizeSkipDomain(x) : null;
    if (d && !out.includes(d)) out.push(d);
    if (out.length >= SKIP_MAX) break;
  }
  return out;
}

function clean(x: Partial<Settings> | null | undefined): PrivacySettings {
  return {
    full_url_lookup:
      typeof x?.full_url_lookup === 'boolean' ? x.full_url_lookup : DEFAULT_SETTINGS.full_url_lookup,
    auto_hint: typeof x?.auto_hint === 'boolean' ? x.auto_hint : DEFAULT_SETTINGS.auto_hint,
    skip_domains: cleanList(x?.skip_domains),
  };
}

export type SettingsPatch = Partial<PrivacySettings>;

interface AccountCopy {
  user_id: string;
  settings: PrivacySettings;
}

function parse(raw: string | null): unknown {
  try {
    return raw ? (JSON.parse(raw) as unknown) : null;
  } catch {
    return null;
  }
}

function cleanAccount(x: unknown): AccountCopy | null {
  const a = x as Partial<AccountCopy> | null;
  if (!a || typeof a.user_id !== 'string' || !a.user_id || !a.settings || typeof a.settings !== 'object')
    return null;
  return { user_id: a.user_id, settings: clean(a.settings) };
}

export class PrivacySettingsStore {
  private guest: PrivacySettings = DEFAULT_SETTINGS;
  private account: AccountCopy | null = null;
  /** The copy that applies now; the same object until it changes (`useSyncExternalStore`). */
  private state: PrivacySettings = DEFAULT_SETTINGS;
  private loaded: Promise<void> | null = null;
  /** The user whose account settings were read in this panel; another user (or none) reads again. */
  private pulledFor: string | null = null;
  private pulling: { uid: string; p: Promise<boolean> } | null = null;
  private localRead = false;
  private readonly listeners = new Set<() => void>();

  constructor(
    private readonly deps: {
      store: KeyValueStore;
      session: ExtSession;
      api: Api;
    },
  ) {
    deps.store.onChange?.((key) => {
      if (key === GUEST_SETTINGS_KEY || key === ACCOUNT_SETTINGS_KEY) void this.readLocal();
    });
    // Every sign-in reads the account again, even for the same user: a guest may have changed the guest copy in
    // between, and 13.1 says the account wins at sign-in (review 1). Signing out switches to the guest copy.
    deps.session.subscribe(() => {
      if (this.userId() !== this.pulledFor) this.pulledFor = null;
      this.recompute();
      if (deps.session.getState().status === 'guest') void this.dropAccountIfSignedOut();
    });
  }

  getState = (): PrivacySettings => this.state;

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  /** Picks the copy that applies (see the comment on `PrivacySettings`) and tells the listeners if it changed. */
  private recompute() {
    const auth = this.deps.session.getState();
    let next = this.guest;
    if (this.account) {
      if (auth.status !== 'user')
        next = this.account.settings; // kept only while a refresh token is stored
      else if (this.account.user_id === auth.user.id) next = this.account.settings;
    }
    if (next === this.state) return;
    this.state = next;
    this.listeners.forEach((l) => l());
  }

  /** No refresh token any more (logout here or in another window, a refused refresh): forget the account copy. */
  private async dropAccountIfSignedOut() {
    if (await this.deps.session.hasStoredLogin()) return;
    if (this.deps.session.getState().status === 'user') return; // signed in again meanwhile
    this.account = null;
    this.recompute();
    await this.deps.store.remove(ACCOUNT_SETTINGS_KEY);
  }

  private async readLocal() {
    const [g, a, signedIn] = await Promise.all([
      this.deps.store.get(GUEST_SETTINGS_KEY),
      this.deps.store.get(ACCOUNT_SETTINGS_KEY),
      this.deps.session.hasStoredLogin(),
    ]);
    this.guest = clean(parse(g) as Partial<Settings> | null);
    // An account copy without a refresh token (a logout that was interrupted) is never used, and is deleted.
    this.account = signedIn ? cleanAccount(parse(a)) : null;
    if (!signedIn && a !== null) await this.deps.store.remove(ACCOUNT_SETTINGS_KEY);
    this.localRead = true;
    this.recompute();
  }

  private async saveGuest(s: PrivacySettings) {
    await this.deps.store.set(GUEST_SETTINGS_KEY, JSON.stringify(s));
    this.guest = s;
    this.recompute();
  }

  private async saveAccount(uid: string, s: PrivacySettings) {
    const copy: AccountCopy = { user_id: uid, settings: s };
    await this.deps.store.set(ACCOUNT_SETTINGS_KEY, JSON.stringify(copy));
    this.account = copy;
    this.recompute();
  }

  /** The two local copies, read once per panel. */
  load(): Promise<void> {
    this.loaded ??= this.readLocal();
    return this.loaded;
  }

  private userId(): string | null {
    const s = this.deps.session.getState();
    return s.status === 'user' ? s.user.id : null;
  }

  /**
   * Signed in: read the account settings once per sign-in and keep them as the account copy. False when they could
   * not be read. Single-flight per user: a request still running for another user is not shared (review 4).
   */
  async pull(): Promise<boolean> {
    await this.load();
    await this.deps.session.init();
    const uid = this.userId();
    if (uid === null) return false;
    if (this.pulledFor === uid) return true;
    if (this.pulling?.uid !== uid) {
      const p = (async () => {
        const r = await this.deps.api.GET('/api/v1/settings');
        // the user may have signed out or changed while the request ran
        if (!r.data || this.userId() !== uid) return false;
        this.pulledFor = uid;
        await this.saveAccount(uid, clean(r.data));
        return true;
      })().finally(() => {
        if (this.pulling?.p === p) this.pulling = null;
      });
      this.pulling = { uid, p };
    }
    return this.pulling!.p;
  }

  /**
   * The settings a lookup must obey. A signed-in user's account settings are read first; if they (or the local
   * copies) cannot be read within `waitMs`, the copy that applies so far is used, so the 3-second limit of E13 still
   * holds (review 3).
   */
  async resolve(waitMs = SETTINGS_WAIT_MS): Promise<PrivacySettings | null> {
    const all = (async () => {
      await this.load();
      await this.pull();
    })().catch(() => undefined);
    await Promise.race([all, new Promise((r) => setTimeout(r, waitMs))]);
    // Not even the local copies could be read: the defaults could send what the user turned off, so nothing is sent.
    return this.localRead ? this.state : null;
  }

  /**
   * Changes settings. A guest's change is saved in the guest copy only. A signed-in user's change is sent with
   * `updateSettings` first, as the changed fields only (`skip_domains` replaces the whole list, CI-C-007 (3)), and
   * kept in the account copy only from the server's answer; on failure nothing changes and the error is returned.
   * While a stored session cannot be restored (the account copy applies), nothing can be changed.
   */
  async update(patch: SettingsPatch): Promise<UiError | null> {
    await this.load();
    const body: SettingsPatch = { ...patch };
    if (patch.skip_domains) body.skip_domains = cleanList(patch.skip_domains);
    await this.deps.session.init();
    const auth = this.deps.session.getState();
    if (auth.status !== 'user') {
      if (this.account) return { code: 'NETWORK', message: MSG_SAVE_FAILED };
      await this.saveGuest({ ...this.guest, ...body });
      return null;
    }
    // The change is made on top of the account copy, never on a stale local one: read it first if needed.
    if (!(await this.pull().catch(() => false))) return { code: 'NETWORK', message: MSG_SAVE_FAILED };
    const r = await this.deps.api.PUT('/api/v1/settings', { body });
    if (r.error) return r.error;
    // signed out or another user meanwhile: this answer is not the current account's (review 7c)
    if (this.userId() !== auth.user.id) return { code: 'NETWORK', message: MSG_SAVE_FAILED };
    this.pulledFor = auth.user.id;
    await this.saveAccount(auth.user.id, clean(r.data));
    return null;
  }
}
