/**
 * The website's URL query box (FR-CL-2, spec 13.2 网址查询): the input must start with http or https, else
 * 「请输入完整网址」; at most 2048 characters. The server normalises the URL and matches it exactly
 * (docs/conventions.md §9); the client only computes `domain_hash`, which `lookupClaims` requires.
 *
 * The host rules are the same as extension/src/shared/normalizeUrl.ts (rules 1 to 3 of testdata/url_normalize.json);
 * src/lib/urlInput.test.ts runs every case of that file, so the two cannot drift apart unnoticed.
 */
export const MAX_URL_LENGTH = 2048;

export const URL_REQUIRED_MESSAGE = '请输入完整网址';
export const URL_TOO_LONG_MESSAGE = `网址最长 ${MAX_URL_LENGTH} 个字符`;
/**
 * CI-B-036 (1): `lookupClaims` answered with `similar_unavailable` (the related claims could not be computed now).
 * The owner's wording, the same as the side panel's; never 「暂无说法」 for that reason alone.
 */
export const SIMILAR_UNAVAILABLE_MESSAGE = '可能相关暂时不可用，请稍后重试';

export type UrlCheck = { ok: true; url: string; host: string } | { ok: false; message: string };

export function checkUrlInput(input: string): UrlCheck {
  // Strip what the WHATWG URL parser strips (C0 controls and spaces at both ends) plus other whitespace, then
  // require the http or https scheme. `https:example.com` is accepted, as in url_normalize.json.
  // eslint-disable-next-line no-control-regex -- C0 controls are exactly what is stripped
  const raw = input.replace(/^[\u0000-\u0020\s]+|[\u0000-\u0020\s]+$/g, '');
  if (!/^https?:/i.test(raw)) return { ok: false, message: URL_REQUIRED_MESSAGE };
  if (raw.length > MAX_URL_LENGTH) return { ok: false, message: URL_TOO_LONG_MESSAGE };
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return { ok: false, message: URL_REQUIRED_MESSAGE };
  }
  if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.hostname)
    return { ok: false, message: URL_REQUIRED_MESSAGE };
  // WHATWG URL lower-cases the host and converts an IDN host to punycode; every leading `www.` goes (rule 3).
  const host = u.hostname.replace(/^(www\.)+/, '');
  if (!host) return { ok: false, message: URL_REQUIRED_MESSAGE };
  // domain_hash is taken over the host without the brackets of an IPv6 address (url_normalize.json).
  return { ok: true, url: raw, host: host.replace(/^\[|\]$/g, '') };
}

/** `domain_hash`: first 16 hex chars of SHA-256 of the normalised host (docs/conventions.md §1). */
export async function domainHash(host: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(host));
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0'))
    .join('')
    .slice(0, 16);
}

/**
 * A user- or server-supplied link is rendered as a link only when it is http or https; anything else
 * (`javascript:`, `data:`) is shown as text. Returns the URL to put in `href`, or null.
 */
export function safeHref(value: string | null | undefined): string | null {
  if (!value) return null;
  try {
    const u = new URL(value);
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : null;
  } catch {
    return null;
  }
}
