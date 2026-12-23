/**
 * The side panel is an extension page, so every API call is cross-origin. The server sends no CORS headers; the
 * manifest grants `host_permissions` for the API origin only (CI-C-006 (1)). The Prism mock (`make mock`) is the one
 * exception: it sends CORS headers itself, so it needs no host permission.
 *
 * Used by the build (`vite.config.ts`) and by tests; no browser API here.
 */
export const DEFAULT_API_BASE_URL = 'http://localhost:4010';
export const PRISM_MOCK_ORIGIN = 'http://localhost:4010';

/** One exact origin, `scheme://host[:port]/*`: no wildcard host, no `<all_urls>`, no path. */
const ORIGIN_PATTERN = /^https?:\/\/[^/*:]+(:\d+)?\/\*$/;

/** Each problem with the manifest's host permissions (empty when they are only exact API origins). */
export function hostPermissionProblems(hostPermissions: unknown): string[] {
  if (!Array.isArray(hostPermissions)) return ['host_permissions must be a list'];
  return hostPermissions
    .filter((p) => typeof p !== 'string' || !ORIGIN_PATTERN.test(p))
    .map(
      (p) => `host_permissions entry ${JSON.stringify(p)} is not one exact origin (scheme://host[:port]/*)`,
    );
}

/** Why the panel could not reach `apiBaseUrl` with these host permissions, or null when it can. */
export function apiOriginProblem(apiBaseUrl: string, hostPermissions: unknown): string | null {
  let url: URL;
  try {
    url = new URL(apiBaseUrl);
  } catch {
    return `VITE_API_BASE_URL ${JSON.stringify(apiBaseUrl)} is not a URL`;
  }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return `VITE_API_BASE_URL must be http(s)`;
  if (url.origin === PRISM_MOCK_ORIGIN) return null;
  const granted = Array.isArray(hostPermissions) ? hostPermissions : [];
  const covers = (p: unknown) => {
    if (typeof p !== 'string' || !p.endsWith('/*')) return false;
    let g: URL;
    try {
      g = new URL(p.slice(0, -1)); // lower-cases the host and drops a default port, as Chrome compares them
    } catch {
      return false;
    }
    if (g.protocol !== url.protocol || g.hostname !== url.hostname) return false;
    // A match pattern without a port matches every port of that host.
    return /^https?:\/\/[^/]+:\d+\/\*$/.test(p) ? g.port === url.port : true;
  };
  if (granted.some(covers)) return null;
  return `the API origin ${url.origin} is not in host_permissions of public/manifest.json; add "${url.origin}/*" (CI-C-006 (1))`;
}
