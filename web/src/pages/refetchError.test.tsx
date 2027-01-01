import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { rememberSession } from '../test/users';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;

/**
 * What the claim page shows when the read after a write fails (owner brief 2027-01-01, item 2; CI-C-020). Host run of
 * 2027-01-01 02:18: after `like.click()` in `web/e2e/claim.spec.ts` the 喜欢 button was gone for 5 s. The vote panel
 * invalidates the detail after the vote; if that refetch answers 5xx twice (queries retry a 5xx once, App.tsx), React
 * Query keeps the old data but reports `isError`, and `ClaimDetailPage` returns the error box for the whole page.
 * This pins today's behaviour so the host failure can be matched against it; CI-C-020 asks whether the page should
 * keep the data and show the error beside it. When that is decided, this test changes with the page.
 */
describe('CI-C-020 a failed refetch after a write (today: the whole page becomes the error box)', () => {
  it('a like whose detail refetch fails twice replaces the claim page, vote panel included', async () => {
    const notVoted = detail({
      my_votes: { like: false, credibility: null },
      allowed_actions: ['vote', 'comment', 'add_evidence', 'create_bounty'],
    });
    rememberSession();
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      [DETAIL]: [
        () => json(200, notVoted),
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
      ],
      [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () => json(200, page([evidence(1)], 1, false, 1)),
      [`GET /api/v1/claims/${CLAIM_ID}/comments`]: () => json(200, page([comment(1)], 1, false, 1)),
      [`POST /api/v1/claims/${CLAIM_ID}/votes`]: () => json(200, { like: true, credibility: null }),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    const box = await screen.findByTestId('vote-panel');
    await screen.findByTestId('user-entry');
    fireEvent.click(within(box).getByRole('button', { name: /^喜\s*欢$/ }));

    const err = await screen.findByTestId('query-error', {}, { timeout: 4000 });
    expect(err).toHaveTextContent('服务暂时不可用，请稍后再试');
    // The data of the first read is still in the cache, but nothing of the page is on screen.
    expect(screen.queryByTestId('vote-panel')).toBeNull();
    expect(screen.queryByTestId('claim-header')).toBeNull();
    // First read, then the refetch and its one retry.
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`)).toHaveLength(3));
  });
});
