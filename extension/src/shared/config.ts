import { DEFAULT_API_BASE_URL } from './hostPermissions';

/**
 * Build-time configuration (`VITE_*` at `npm run build`). The side panel is an extension page, so the API is always
 * cross-origin: the manifest grants `host_permissions` for the API origin (dev `https://localhost:8443`, the Nginx
 * gateway; CI-C-006 (1)) and the Prism mock (`make mock`) sends CORS headers itself. The build fails when
 * `VITE_API_BASE_URL` is neither (see `hostPermissions.ts`).
 */
const trim = (s: string) => s.replace(/\/+$/, '');

export const API_BASE_URL = trim(import.meta.env.VITE_API_BASE_URL || DEFAULT_API_BASE_URL);
export const WEB_BASE_URL = trim(import.meta.env.VITE_WEB_BASE_URL || 'http://localhost:5173');
export const APP_VERSION = '0.1.0';

/** Website links (routes of web/src/routes.tsx). */
export const webUrl = {
  claim: (id: string) => `${WEB_BASE_URL}/claims/${encodeURIComponent(id)}`,
  register: () => `${WEB_BASE_URL}/register`,
  createClaim: (title: string, sourceUrl: string | null) => {
    const q = new URLSearchParams();
    if (title) q.set('title', title);
    if (sourceUrl) q.set('source_url', sourceUrl);
    const s = q.toString();
    return `${WEB_BASE_URL}/claims/new${s ? `?${s}` : ''}`;
  },
};
