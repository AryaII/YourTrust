import { useMemo, useRef } from 'react';
import { newIdempotencyKey } from '../api/query';

/**
 * `Idempotency-Key` per user intent (docs/conventions.md §6): the same request body gets the same key until the
 * intent succeeds, so a retry after a network error or a 5xx never acts twice; a changed body, or the next intent
 * after a success, gets a new key.
 */
export function useIntentKey() {
  const ref = useRef<{ body: string; key: string } | null>(null);
  return useMemo(
    () => ({
      keyFor(body: unknown): string {
        const text = JSON.stringify(body);
        if (ref.current?.body !== text) ref.current = { body: text, key: newIdempotencyKey() };
        return ref.current.key;
      },
      done(): void {
        ref.current = null;
      },
    }),
    [],
  );
}
