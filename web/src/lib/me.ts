import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { unwrap } from '../api/query';

/** Query key of `getMe`; it carries the user id, so another account never sees a cached answer. */
export const meKey = (userId: string) => ['me', userId] as const;
/** Prefix of every `getMe` entry: invalidate it after something that changes a count in `UserMe`. */
export const ME_KEY = ['me'] as const;

/** How often the header re-reads `getMe` for its red dots (FR-AC-5, FR-AC-7). */
export const ME_POLL_MS = 60_000;

/**
 * `getMe` (`GET /api/v1/me`) for the signed-in user: the red-dot counts (`unread_notifications`,
 * `pending_as_arbitrator`, `pending_as_party`, `pending_arbitrations`; absent = 0). `enabled` is false for a guest
 * or on another user's page: nothing is asked.
 */
export function useMe(userId: string, enabled: boolean, poll = false, fresh = false) {
  return useQuery({
    queryKey: meKey(userId),
    enabled,
    queryFn: () => unwrap(api.GET('/api/v1/me')),
    refetchInterval: poll ? ME_POLL_MS : false,
    // `fresh`: read again on mount even within `staleTime` (the notification page shows the count beside the list)
    ...(fresh ? { refetchOnMount: 'always' as const } : {}),
  });
}
