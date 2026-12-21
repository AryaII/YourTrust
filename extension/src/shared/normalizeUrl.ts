/**
 * URL normalisation (docs/conventions.md §9, spec 13.1). Pure and deterministic; the rules and the shared table of
 * cases are in testdata/url_normalize.json, which the Go server must pass too. Change both together.
 */

export const MAX_URL_LENGTH = 2048;

/** Default of config_params `lookup.strip_params` (besides every `utm_*` key). */
export const DEFAULT_STRIP_PARAMS: readonly string[] = ['spm', 'fbclid', 'gclid', 'from', 'share_token'];

export type NormalizeError = 'invalid_url' | 'unsupported_scheme' | 'too_long';
export type NormalizeResult = { ok: true; url: string; host: string } | { ok: false; error: NormalizeError };

const DEFAULT_PORT: Record<string, string> = { 'http:': '80', 'https:': '443' };

function isTracking(key: string, strip: readonly string[]): boolean {
  const k = key.toLowerCase();
  return k.startsWith('utm_') || strip.includes(k);
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

export function normalizeUrl(
  input: string,
  strip: readonly string[] = DEFAULT_STRIP_PARAMS,
): NormalizeResult {
  const raw = input.trim();
  const scheme = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(raw)?.[1]?.toLowerCase();
  if (scheme !== undefined && scheme !== 'http' && scheme !== 'https')
    return { ok: false, error: 'unsupported_scheme' };
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return { ok: false, error: 'invalid_url' };
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return { ok: false, error: 'unsupported_scheme' };
  if (!u.hostname) return { ok: false, error: 'invalid_url' };

  // WHATWG URL already lower-cases scheme and host and converts an IDN host to punycode.
  const host = u.hostname.replace(/^(www\.)+/, '');
  if (!host) return { ok: false, error: 'invalid_url' }; // rule 3 can leave no host (https://www./a)
  const port = u.port && u.port !== DEFAULT_PORT[u.protocol] ? `:${u.port}` : '';
  // '^' is in the WHATWG path percent-encode set since 2024-12 (whatwg/url#846). Engines older than that keep it,
  // so encode it here (rule 8) and every engine gives the same url_hash.
  const path = u.pathname.replace(/\^/g, '%5E').replace(/\/+$/, '');

  // Work on the raw query text so that kept parameters are byte-for-byte unchanged (URLSearchParams would re-encode).
  const query = u.search.startsWith('?') ? u.search.slice(1) : '';
  const parts = query
    .split('&')
    .filter((p) => p !== '')
    .map((p) => ({ key: p.split('=', 1)[0] ?? '', part: p }))
    .filter((p) => !isTracking(p.key, strip))
    .sort((a, b) => compare(a.key, b.key) || compare(a.part, b.part))
    .map((p) => p.part);

  const url = `${u.protocol}//${host}${port}${path}${parts.length ? `?${parts.join('&')}` : ''}`;
  if (url.length > MAX_URL_LENGTH) return { ok: false, error: 'too_long' };
  // domain_hash is taken over the host without the brackets of an IPv6 address; the URL keeps them (url_normalize.json).
  return { ok: true, url, host: host.replace(/^\[|\]$/g, '') };
}

async function sha256Hex(s: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(s));
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
}

/** `url_hash`: lowercase hex SHA-256 of the normalised URL (docs/conventions.md §1). */
export function urlHash(normalizedUrl: string): Promise<string> {
  return sha256Hex(normalizedUrl);
}

/** `domain_hash`: first 16 hex chars of SHA-256 of the normalised host (lower-case, no `www.`, no port). */
export async function domainHash(host: string): Promise<string> {
  return (await sha256Hex(host)).slice(0, 16);
}
