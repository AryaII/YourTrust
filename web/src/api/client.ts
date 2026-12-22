import createClient from 'openapi-fetch';
import type { components, paths } from './schema';
import { Session } from '../auth/session';

/**
 * Typed API client generated from api/openapi.yaml (`npm run gen:api` / `make gen`).
 * Paths in the contract already carry `/api/v1` or `/admin/api/v1`, so the base URL is the site origin
 * (Nginx proxies them to the server; in dev `make mock` serves them from Prism on :4010).
 */
export type ApiError = components['schemas']['Error'];
export type ErrorCode = components['schemas']['ErrorCode'];

const BASE_URL = import.meta.env.VITE_API_BASE_URL ?? '';

/** A plain client (no session). `fetch` defaults to the global fetch at call time, so tests can stub it. */
export function makeClient(
  baseUrl = BASE_URL,
  fetchFn: (req: Request) => Promise<Response> = (r) => globalThis.fetch(r),
) {
  return createClient<paths>({ baseUrl, fetch: fetchFn });
}

/** The site's session: tokens, refresh, guest state (src/auth/session.ts). */
export const session = new Session({ baseUrl: BASE_URL });

/** The client every page uses: adds the access token, refreshes on 401 UNAUTHENTICATED, reports LOGIN_REQUIRED. */
export const api = makeClient(BASE_URL, session.fetch);

/** Narrow an unknown error body to the standard error shape (docs/conventions.md §4). */
export function isApiError(x: unknown): x is ApiError {
  return (
    typeof x === 'object' &&
    x !== null &&
    typeof (x as ApiError).code === 'string' &&
    typeof (x as ApiError).message === 'string'
  );
}
