import type { Api, UiError } from '../api/http';
import type { LookupRequest, LookupResponse } from '../api/types';
// Type-only: a value import of readPage would make it a shared chunk, and the injected content script must stay a
// classic script without `import` (scripts/check-build.mjs).
import type { PageInfo } from '../content/readPage';
import type { KeyValueStore } from '../lib/storage';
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

const cut = (s: string, n: number) => Array.from(s).slice(0, n).join('');

export type PreparedLookup =
  | { ok: false }
  | {
      ok: true;
      request: LookupRequest;
      /** The URL to bind with 「就是这条」; null when it is not sent (E24), so binding is not possible. */
      bindUrl: string | null;
      /** Normalised URL, the key of the 5-second reuse. */
      key: string;
    };

/**
 * Turns what the content script read into the lookup request (FR-PL-1, 13.1). Not http(s) or unparsable → E23, no
 * request. A URL longer than 2048 characters is not sent; only domain_hash, title and snippet are (E24).
 */
export async function prepareLookup(page: PageInfo): Promise<PreparedLookup> {
  const raw = page.url.trim();
  const norm = normalizeUrl(raw);
  let host: string;
  let key: string;
  if (norm.ok) {
    host = norm.host;
    key = norm.url;
  } else if (norm.error === 'too_long') {
    // Only the host is needed: normalise the origin alone, so the host rules are exactly the same.
    let origin: string;
    try {
      origin = new URL(raw).origin;
    } catch {
      return { ok: false };
    }
    const o = normalizeUrl(origin);
    if (!o.ok) return { ok: false };
    host = o.host;
    key = `${o.url}#too-long`;
  } else {
    return { ok: false };
  }
  const sendUrl = norm.ok && raw.length <= MAX_URL_LENGTH;
  const title = cut(page.title.trim(), TITLE_MAX);
  const snippet = cut(page.snippet.trim(), LOOKUP_SNIPPET_MAX);
  const request: LookupRequest = {
    domain_hash: await domainHash(host),
    ...(sendUrl ? { url: raw } : {}),
    ...(title ? { title } : {}),
    ...(snippet ? { snippet } : {}),
  };
  return { ok: true, request, bindUrl: sendUrl ? raw : null, key };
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
): Promise<LookupOutcome> {
  const start = now();
  const r = await Promise.race([
    api.POST('/api/v1/claims/lookup', { body: request }),
    timeout(LOOKUP_TIMEOUT_MS),
  ]);
  if (r.error || !r.data) return { error: { ...(r.error ?? { code: 'UNKNOWN' }), message: MSG_UNAVAILABLE } };
  return { data: r.data, latencyMs: Math.max(0, Math.round(now() - start)) };
}

interface Cached {
  key: string;
  at: number;
  data: LookupResponse;
}

const cacheKey = (tabId: number) => `yt.lookup.${tabId}`;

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
  const c: Cached = { key, at: now, data };
  await store.set(cacheKey(tabId), JSON.stringify(c));
}

/** After a binding the reused result is out of date. */
export async function forgetLookup(store: KeyValueStore, tabId: number | undefined): Promise<void> {
  if (tabId !== undefined) await store.remove(cacheKey(tabId));
}
