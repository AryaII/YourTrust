import { newUuidV4 } from '../lib/anonId';
import { networkError, toUiError, type UiError } from './errors';

/**
 * For TanStack Query functions: unwraps an openapi-fetch result and throws a `UiError` on failure (App.tsx's
 * retry rule reads its `status`). A rejected fetch becomes the network error.
 */
export async function unwrap<T>(
  call: Promise<{ data?: T; error?: unknown; response: Response }>,
): Promise<T> {
  let r: { data?: T; error?: unknown; response: Response };
  try {
    r = await call;
  } catch {
    throw networkError();
  }
  if (r.data !== undefined) return r.data;
  throw toUiError(r.error, r.response);
}

export function asUiError(e: unknown): UiError {
  if (typeof e === 'object' && e !== null && 'code' in e && 'message' in e && 'fields' in e)
    return e as UiError;
  return networkError();
}

/** `Idempotency-Key` (docs/conventions.md §6): one per user intent, reused on retry. 36 chars of [0-9a-f-]. */
export function newIdempotencyKey(): string {
  return newUuidV4();
}
