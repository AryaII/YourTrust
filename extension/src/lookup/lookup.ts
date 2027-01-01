import type { Api, UiError } from '../api/http';
import type { LookupRequest, LookupResponse } from '../api/types';
// Type-only: a value import of readPage would make it a shared chunk, and the injected content script must stay a
// classic script without `import` (scripts/check-build.mjs).
import type { PageInfo } from '../content/readPage';
import type { KeyValueStore } from '../lib/storage';
import { isSkipped } from '../settings/privacy';
import { MAX_URL_LENGTH, domainHash, normalizeUrl } from '../shared/normalizeUrl';

/** Spec 13.1: title at most 200 characters (trimmed), snippet at most 500 (= readPage's SNIPPET_MAX, tested). */
export const TITLE_MAX = 200;
export const LOOKUP_SNIPPET_MAX = 500;
/** 13.1 交互与限制: the client gives up after 3 s and shows E13. */
export const LOOKUP_TIMEOUT_MS = 3000;
/** 13.1 交互与限制: reopening the panel on the same tab within 5 s reuses the last result. */
export const REUSE_MS = 5000;

export const MSG_UNSUPPORTED = '当前页面不支持查询'; // E23
export const MSG_UNAVAILABLE = '暂时无法查询，请稍后重试'; // E13
/** CI-B-036 (1): the server could not compute the related claims now (`similar_unavailable`); the owner's wording. */
export const MSG_SIMILAR_UNAVAILABLE = '可能相关暂时不可用，请稍后重试';

const cut = (s: string, n: number) => Array.from(s).slice(0, n).join('');

export type PreparedLookup =
  | { ok: false; reason: 'unsupported' | 'skipped' }
  | {
      ok: true;
      request: LookupRequest;
      /** The URL to bind with 「就是这条」; null when it is not sent (E12, E24), so binding is not possible. */
      bindUrl: string | null;
      /** Why the URL is not sent: E24 too long, or E12 full-URL lookup is off. */
      withheld: 'too_long' | 'setting' | null;
      /** Normalised host (lower case, no `www.`), for the skip list. */
      host: string;
      /** Normalised URL, the key of the 5-second reuse. */
      key: string;
    };

/** What the lookup needs from the privacy settings (FR-PL-4). */
export interface LookupPrivacy {
  full_url_lookup: boolean;
  skip_domains: readonly string[];
}

const NO_PRIVACY: LookupPrivacy = { full_url_lookup: true, skip_domains: [] };

/**
 * Normalised host and reuse key of a page address; null when it is not http(s) or cannot be parsed (E23). A URL too
 * long to normalise still has a host: only the origin is normalised, so the host rules are exactly the same.
 */
export function pageHost(rawUrl: string): { host: string; key: string; urlOk: boolean } | null {
  const raw = rawUrl.trim();
  const norm = normalizeUrl(raw);
  if (norm.ok) return { host: norm.host, key: norm.url, urlOk: true };
  if (norm.error !== 'too_long') return null;
  let origin: string;
  try {
    origin = new URL(raw).origin;
  } catch {
    return null;
  }
  const o = normalizeUrl(origin);
  return o.ok ? { host: o.host, key: `${o.url}#too-long`, urlOk: false } : null;
}

/**
 * Turns what the content script read into the lookup request (FR-PL-1, FR-PL-4, 13.1).
 * - Not http(s) or unparsable → E23, no request.
 * - The host is on the skip list → E11, no request (the caller sends no lookup telemetry either).
 * - Full-URL lookup is off → E12, and a URL longer than 2048 characters → E24: no `url`, only domain_hash, title and
 *   snippet.
 */
export async function prepareLookup(
  page: PageInfo,
  privacy: LookupPrivacy = NO_PRIVACY,
): Promise<PreparedLookup> {
  const raw = page.url.trim();
  const ph = pageHost(raw);
  if (!ph) return { ok: false, reason: 'unsupported' };
  if (isSkipped(ph.host, privacy.skip_domains)) return { ok: false, reason: 'skipped' };
  const withheld =
    !ph.urlOk || raw.length > MAX_URL_LENGTH ? 'too_long' : !privacy.full_url_lookup ? 'setting' : null;
  const sendUrl = withheld === null;
  const title = cut(page.title.trim(), TITLE_MAX);
  const snippet = cut(page.snippet.trim(), LOOKUP_SNIPPET_MAX);
  const request: LookupRequest = {
    domain_hash: await domainHash(ph.host),
    ...(sendUrl ? { url: raw } : {}),
    ...(title ? { title } : {}),
    ...(snippet ? { snippet } : {}),
  };
  // A result found with the URL is not reused once the URL is no longer sent (review 6).
  const key = withheld === 'setting' ? `${ph.key}#no-url` : ph.key;
  return { ok: true, request, bindUrl: sendUrl ? raw : null, withheld, host: ph.host, key };
}

export type LookupOutcome = { data: LookupResponse; latencyMs: number } | { error: UiError };

function timeout(ms: number): Promise<{ error: UiError }> {
  return new Promise((resolve) =>
    setTimeout(() => resolve({ error: { code: 'NETWORK', message: MSG_UNAVAILABLE } }), ms),
  );
}

/**
 * Calls `lookupClaims` with the 3-second limit. Every failure (timeout, network, 5xx, 429) is E13 for the user: the
 * page itself is never affected.
 */
export async function runLookup(
  api: Api,
  request: LookupRequest,
  now = () => performance.now(),
  limitMs = LOOKUP_TIMEOUT_MS,
): Promise<LookupOutcome> {
  const start = now();
  const r = await Promise.race([
    api.POST('/api/v1/claims/lookup', { body: request }),
    timeout(Math.max(0, limitMs)),
  ]);
  if (r.error || !r.data) return { error: { ...(r.error ?? { code: 'UNKNOWN' }), message: MSG_UNAVAILABLE } };
  return { data: r.data, latencyMs: Math.max(0, Math.round(now() - start)) };
}

interface Cached {
  key: string;
  at: number;
  data: LookupResponse;
}

export const LOOKUP_CACHE_PREFIX = 'yt.lookup.';
const cacheKey = (tabId: number) => `${LOOKUP_CACHE_PREFIX}${tabId}`;

/**
 * 「清除查询记录」 (FR-PL-4, 13.1, 12.4): the reused results of every tab, the anon_id and the telemetry session.
 * Telemetry is sent at once and never queued, so there are no stored events to drop. The server keeps no lookup
 * history.
 */
export async function clearLookupRecords(deps: {
  cache: KeyValueStore;
  local: KeyValueStore;
  telemetry: { reset(): void };
  resetAnonId: (store: KeyValueStore) => Promise<void>;
}): Promise<void> {
  const keys = await deps.cache.keys();
  await Promise.all(keys.filter((k) => k.startsWith(LOOKUP_CACHE_PREFIX)).map((k) => deps.cache.remove(k)));
  deps.telemetry.reset();
  await deps.resetAnonId(deps.local);
}

/**
 * The 5-second reuse, in `chrome.storage.session` (memory only, never on disk), one entry per tab. A different URL
 * on the same tab is a new lookup.
 */
export async function cachedLookup(
  store: KeyValueStore,
  tabId: number | undefined,
  key: string,
  now = Date.now(),
): Promise<LookupResponse | null> {
  if (tabId === undefined) return null;
  const raw = await store.get(cacheKey(tabId));
  if (!raw) return null;
  try {
    const c = JSON.parse(raw) as Cached;
    return c.key === key && now - c.at >= 0 && now - c.at < REUSE_MS ? c.data : null;
  } catch {
    return null;
  }
}

export async function storeLookup(
  store: KeyValueStore,
  tabId: number | undefined,
  key: string,
  data: LookupResponse,
  now = Date.now(),
): Promise<void> {
  if (tabId === undefined) return;
  if (data.similar_unavailable && data.result_type !== 'exact') {
    // CI-B-036 (1): an answer that shows the gap of its related claims is not reused, so 「重新查询」 or reopening the
    // panel asks the server again instead of showing the same gap for 5 seconds. An exact answer shows no related
    // claims at all, so it is reused as before.
    await store.remove(cacheKey(tabId));
    return;
  }
  const c: Cached = { key, at: now, data };
  await store.set(cacheKey(tabId), JSON.stringify(c));
}

/** After a binding the reused result is out of date. */
export async function forgetLookup(store: KeyValueStore, tabId: number | undefined): Promise<void> {
  if (tabId !== undefined) await store.remove(cacheKey(tabId));
}
