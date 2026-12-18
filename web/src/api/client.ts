import createClient from 'openapi-fetch';
import type { components, paths } from './schema';

/**
 * Typed API client generated from api/openapi.yaml (`npm run gen:api` / `make gen`).
 * Paths in the contract already carry `/api/v1` or `/admin/api/v1`, so the base URL is the site origin
 * (Nginx proxies them to the server; in dev `make mock` serves them from Prism on :4010).
 */
export type ApiError = components['schemas']['Error'];
export type ErrorCode = components['schemas']['ErrorCode'];

export function makeClient(baseUrl = import.meta.env.VITE_API_BASE_URL ?? '') {
  return createClient<paths>({ baseUrl });
}

export const api = makeClient();

/** Narrow an unknown error body to the standard error shape (docs/conventions.md §4). */
export function isApiError(x: unknown): x is ApiError {
  return (
    typeof x === 'object' &&
    x !== null &&
    typeof (x as ApiError).code === 'string' &&
    typeof (x as ApiError).message === 'string'
  );
}
