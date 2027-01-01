import type { ReactNode } from 'react';
import { useRef } from 'react';
import { Spin, Typography, theme } from 'antd';
import { useQueries, useQuery } from '@tanstack/react-query';
import { api } from '../../api/client';
import { unwrap } from '../../api/query';
import { RATING_TITLE, ratingState, windowOpen } from '../../lib/ratingRules';
import { QueryError, RefetchError } from '../QueryError';
import { RatingCard } from '../bounty/RatingCard';
import { bountyKey } from '../bounty/useBountyAction';

/**
 * How many completed bounties the card looks at. `BountySummary` carries no rating fields, so each needs its own
 * `getBounty` (CI-C-019 (2)); the newest few are enough, because rating closes 7 days after completion.
 */
export const RATING_LOOKBACK = 3;
export const NOTHING_TO_RATE = '没有待评价的悬赏。';

/**
 * 验收后评价回访 on the profile tab 「我发起的」 (`docs/prototype/Profile.dc.html`): the newest completed bounties I
 * posted (`listBounties?mine=posted&status=completed`, `RATING_LOOKBACK` rows), each read with `getBounty` (the
 * same cache entry as the bounty page), and one `RatingCard` for each whose rating window is still open (to rate,
 * or rated and waiting for the other side), and any card already shown during this visit. A closed window is
 * otherwise left out; with none left, one line.
 */
export function PendingRatings({ userId }: { userId: string }) {
  const { token } = theme.useToken();
  const list = useQuery({
    queryKey: ['bounties', 'mine', userId, 'posted', 'completed'],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/bounties', {
          params: { query: { mine: 'posted', status: 'completed', page: 1, page_size: RATING_LOOKBACK } },
        }),
      ),
  });
  // A card shown during this visit stays when its window closes meanwhile (a 409 reloads it): the server's
  // message under it must not vanish with it. The next visit starts afresh.
  const shown = useRef(new Set<string>());
  const rows = list.data?.items ?? [];
  const details = useQueries({
    queries: rows.map((b) => ({
      queryKey: bountyKey(b.id),
      queryFn: () =>
        unwrap(api.GET('/api/v1/bounties/{bounty_id}', { params: { path: { bounty_id: b.id } } })),
    })),
  });

  let body: ReactNode;
  if (list.isPending || details.some((q) => q.isPending)) body = <Spin />;
  else if (list.isLoadingError) body = <QueryError error={list.error} onRetry={() => void list.refetch()} />;
  else {
    const cards: ReactNode[] = [];
    details.forEach((q, i) => {
      if (q.isLoadingError)
        cards.push(<QueryError key={rows[i]!.id} error={q.error} onRetry={() => void q.refetch()} />);
      else if (
        q.data &&
        ratingState(q.data) !== 'none' &&
        (windowOpen(q.data) || shown.current.has(q.data.bounty.id))
      ) {
        shown.current.add(q.data.bounty.id);
        // CI-C-020: a card whose refetch (after 评价) failed stays, with the bar above it.
        cards.push(<RefetchError key={`${q.data.bounty.id}-refetch`} query={q} />);
        cards.push(<RatingCard key={q.data.bounty.id} d={q.data} inList />);
      }
    });
    body =
      cards.length > 0 ? (
        cards
      ) : (
        <Typography.Text type="secondary" data-testid="ratings-empty">
          {NOTHING_TO_RATE}
        </Typography.Text>
      );
  }
  return (
    <section
      data-testid="profile-ratings"
      style={{ display: 'flex', flexDirection: 'column', gap: token.marginSM }}
    >
      <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
        {RATING_TITLE}
      </Typography.Title>
      <RefetchError query={list} />
      {body}
    </section>
  );
}
