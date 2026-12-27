/**
 * The 「不查询这些网站」 list (FR-PL-4, PRD 13.1), as the extension keeps it (`extension/src/settings/privacy.ts`):
 * the website edits the same `Settings.skip_domains`, so both clients normalise an entry the same way. The server
 * normalises again and removes duplicates (`updateSettings`).
 */
export const SKIP_MAX = 200;
export const SKIP_DOMAIN_MAX_LENGTH = 255;

export const MSG_SKIP_FULL = '名单已满'; // 13.1 交互与限制
export const MSG_SKIP_INVALID = '请输入域名，例如 example.com';
export const MSG_SKIP_DUPLICATE = '已在名单中';

const HOST_RE =
  /^(?=.{1,253}$)([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$/;

/**
 * One entry as the user typed it (a domain or a pasted address) → the stored form: lower case, IDN as punycode, no
 * `www.`, no scheme, port, path or leading `*.` (13.1 「域名转小写并去掉 www.」). Null when it is not a host name or an
 * IP address. Same rule as the extension's `normalizeSkipDomain`.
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
  const host = u.hostname
    .replace(/^(www\.)+/, '')
    .replace(/\.$/, '')
    .replace(/^\[|\]$/g, '');
  if (!host || host.length > SKIP_DOMAIN_MAX_LENGTH) return null;
  if (host.includes(':')) return host; // IPv6, already validated by URL
  return HOST_RE.test(host) ? host : null;
}
