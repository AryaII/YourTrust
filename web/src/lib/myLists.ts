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
 * `UserMe.pending_arbitrations` > 0 (absent = 0), read fresh from `getMe`; that number also counts the caller's party
 * cases, so a user who is not an assigned arbitrator (entry not clickable) gets the dot on 「我的记录」, where the
 * party cases are (CI-C-017 (5)). `enabled` is false on another user's page: nothing is asked.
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
  const me = useQuery({
    queryKey: ['me', userId],
    enabled,
    queryFn: () => unwrap(api.GET('/api/v1/me')),
  });
  const assigned = (probe.data?.items.length ?? 0) > 0;
  const pending = (me.data?.pending_arbitrations ?? 0) > 0;
  return { assigned, entryDot: assigned && pending, recordsDot: probe.isSuccess && !assigned && pending };
}
