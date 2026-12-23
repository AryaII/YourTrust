/**
 * The path prefixes `npm run dev` forwards to the backend (`web/vite.config.ts`). The default target is Prism from
 * `make mock` on :4010; VITE_PROXY_TARGET (shell or web/.env.local) points the dev server at a real backend instead.
 * Every server-owned prefix must be listed: a missing one silently opens this SPA's own 404 page instead.
 * `/mock-gateway/` is the dev-only payment page behind `TopupOrder.pay_url` (CI-A-011 (3)); only the real backend
 * serves it (Prism answers 404). Nginx routes the same prefixes (`infra/nginx/nginx.conf`).
 */
export const DEV_PROXY_PREFIXES = ['/api', '/admin/api', '/mock-gateway/'] as const;

export const DEFAULT_PROXY_TARGET = 'http://localhost:4010';

export function devProxy(target: string | undefined): Record<string, string> {
  const to = target || DEFAULT_PROXY_TARGET;
  return Object.fromEntries(DEV_PROXY_PREFIXES.map((prefix) => [prefix, to]));
}
