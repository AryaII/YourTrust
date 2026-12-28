import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { unwrap } from '../api/query';

export type ArbRole = 'arbitrator' | 'party';

export const MY_PAGE_SIZE = 20;

/** Query keys of the profile's own lists; each carries the user id, so another account never sees a cached page. */
export const myClaimsKey = (userId: string, page: number) => ['claims', 'mine', userId, page] as const;
export const myArbitrationsKey = (userId: string, role: ArbRole, page: number, size = MY_PAGE_SIZE) =>
  ['arbitrations', 'mine', userId, role, page, size] as const;

export const MY_CLAIMS_EMPTY = '还没有发起过说法。';
export const MY_ARBS_EMPTY: Record<ArbRole, string> = {
  party: '还没有作为当事人参与的仲裁。',
  arbitrator: '还没有指派给你的仲裁案件。',
};
export const ARB_ENTRY_OFF = '没有被指派给你的仲裁案件';
export const ARB_PENDING = '有待处理的仲裁';

/**
 * Whether a further page exists. `ClaimPage` has `has_more`; `ArbitrationPage` has only `total`, so there the answer
 * is `page × page_size < total`.
 */
export function hasMore(
  d: { has_more?: boolean; total?: number | null; page_size?: number },
  page: number,
): boolean {
  if (d.has_more !== undefined) return d.has_more;
  if (typeof d.total === 'number') return page * (d.page_size ?? MY_PAGE_SIZE) < d.total;
  return false;
}

/**
 * 「仲裁」 in the profile header (FR-AC-7: clickable only for an assigned arbitrator, a red dot when something is
 * waiting). `assigned`: `listMyArbitrations?role=arbitrator` has at least one row (one row is asked for). The dot is
 * `UserMe.pending_arbitrations` > 0 (absent = 0), read fresh from `getMe`; that number counts both roles, so the dot
 * goes where the to-do is: on 「仲裁」 when the first arbitrator row is `pending`, on 「我的记录」 (the party cases)
 * when the first party row is (one row of each role is asked for; CI-C-017 (5)). Both can show. `enabled` is false
 * on another user's page: nothing is asked.
 */
export function useArbitrationEntry(userId: string, enabled: boolean) {
  const probe = useQuery({
    queryKey: myArbitrationsKey(userId, 'arbitrator', 1, 1),
    enabled,
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/arbitrations', { params: { query: { role: 'arbitrator', page: 1, page_size: 1 } } }),
      ),
  });
  // The server lists the cases with something to do first, so the first row of each role says whether that role
  // has a to-do (review finding 1: an arbitrator who also owes a statement as a party).
  const party = useQuery({
    queryKey: myArbitrationsKey(userId, 'party', 1, 1),
    enabled,
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/arbitrations', { params: { query: { role: 'party', page: 1, page_size: 1 } } }),
      ),
  });
  const me = useQuery({
    queryKey: ['me', userId],
    enabled,
    queryFn: () => unwrap(api.GET('/api/v1/me')),
  });
  const assigned = (probe.data?.items.length ?? 0) > 0;
  const pending = (me.data?.pending_arbitrations ?? 0) > 0;
  // A failed probe shows no dot (and a greyed entry): the lists themselves still show 「待你处理」.
  return {
    assigned,
    entryDot: pending && probe.data?.items[0]?.pending === true,
    recordsDot: pending && party.data?.items[0]?.pending === true,
  };
}
