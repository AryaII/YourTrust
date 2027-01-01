import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { rememberSession } from '../test/users';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { BOUNTY_ID, bounty, viewOf } from '../test/bounties';
import { TAKEN_TEXT } from './BountyHallPage';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const BOUNTY = `GET /api/v1/bounties/${BOUNTY_ID}`;
const unavailable = () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试');
const gone = () => apiError(404, 'NOT_FOUND', '说法不存在');

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () => json(200, page([evidence(1)], 1, false, 1)),
    [`GET /api/v1/claims/${CLAIM_ID}/comments`]: () => json(200, page([comment(1)], 1, false, 1)),
    ...handlers,
  });
}

const notVoted = detail({
  my_votes: { like: false, credibility: null },
  allowed_actions: ['vote', 'comment', 'add_evidence', 'create_bounty'],
});

/** Presses 喜欢 on the claim page once it shows the vote panel of a signed-in user. */
async function like() {
  const box = await screen.findByTestId('vote-panel');
  await screen.findByTestId('user-entry');
  fireEvent.click(within(box).getByRole('button', { name: /^喜\s*欢$/ }));
}

/**
 * CI-C-020 (decided 2027-01-01, `docs/conventions.md` §4): a page that already shows data keeps it when a refetch
 * fails and shows the error bar above the title (the server's `message`, 重试); the whole-page box is only for a
 * first read with no data; a 404 still replaces the page. Host run of 2027-01-01 02:18: after `like.click()` in
 * `web/e2e/claim.spec.ts` the 喜欢 button was gone for 5 s, which is what the old rule did when the refetch after
 * the vote failed (queries retry a 5xx once, App.tsx).
 */
describe('CI-C-020 a failed refetch keeps the page', () => {
  it('claim page: a like whose detail refetch fails twice keeps the page and shows the bar above the title', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, notVoted), unavailable],
      [`POST /api/v1/claims/${CLAIM_ID}/votes`]: () => json(200, { like: true, credibility: null }),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    await like();

    const bar = await screen.findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用，请稍后再试');
    // The page stays, vote panel, header and lists included; the bar comes before the header.
    const header = screen.getByTestId('claim-header');
    expect(bar.compareDocumentPosition(header) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(screen.getByTestId('vote-panel')).getByRole('button', { name: /^喜\s*欢$/ })).toBeVisible();
    expect(screen.getByTestId('evidence-section')).toBeInTheDocument();
    expect(screen.getAllByTestId('query-error')).toHaveLength(1);
    // First read, then the refetch and its one retry.
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`)).toHaveLength(3));
  });

  it('claim page: 重试 on the bar reads again and the bar goes when the read succeeds', async () => {
    const m = signedIn({
      [DETAIL]: [
        () => json(200, notVoted),
        unavailable,
        unavailable,
        () => json(200, { ...notVoted, my_votes: { like: true, credibility: null } }),
      ],
      [`POST /api/v1/claims/${CLAIM_ID}/votes`]: () => json(200, { like: true, credibility: null }),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    await like();
    const bar = await screen.findByTestId('refetch-error', {}, { timeout: 4000 });
    fireEvent.click(within(bar).getByRole('button', { name: /^重\s*试$/ }));
    await waitFor(() => expect(screen.queryByTestId('refetch-error')).toBeNull());
    expect(screen.getByTestId('claim-header')).toBeInTheDocument();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`)).toHaveLength(4);
  });

  it('claim page: a first read that fails twice still shows the whole-page box, without the page', async () => {
    signedIn({ [DETAIL]: unavailable });
    renderApp(`/claims/${CLAIM_ID}`);
    const err = await screen.findByTestId('query-error', {}, { timeout: 4000 });
    expect(err).toHaveTextContent('服务暂时不可用，请稍后再试');
    expect(screen.queryByTestId('refetch-error')).toBeNull();
    expect(screen.queryByTestId('claim-header')).toBeNull();
  });

  it('claim page: a refetch answering 404 still replaces the page with 说法不存在', async () => {
    signedIn({
      [DETAIL]: [() => json(200, notVoted), gone],
      [`POST /api/v1/claims/${CLAIM_ID}/votes`]: () => json(200, { like: true, credibility: null }),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    await like();
    expect(await screen.findByText('说法不存在')).toBeInTheDocument();
    expect(screen.queryByTestId('vote-panel')).toBeNull();
    expect(screen.queryByTestId('refetch-error')).toBeNull();
  });

  it('bounty page: a take whose refetch fails twice keeps the page and shows the bar above the title', async () => {
    const m = signedIn({
      [BOUNTY]: [() => json(200, viewOf('open', 'other', ['take'])), unavailable],
      [`POST /api/v1/bounties/${BOUNTY_ID}/take`]: () =>
        json(200, { bounty_id: BOUNTY_ID, status: 'in_progress', version: 2 }),
    });
    renderApp(`/bounties/${BOUNTY_ID}`);
    expect(await screen.findByTestId('acceptance-criteria')).toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: /^接\s*单$/ }));
    const tip = await screen.findByRole('tooltip');
    fireEvent.click(within(tip).getByRole('button', { name: /^确\s*定$/ }));

    const bar = await screen.findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用，请稍后再试');
    const title = screen.getByTestId('bounty-detail');
    expect(bar.compareDocumentPosition(title) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByTestId('acceptance-criteria')).toBeInTheDocument();
    // The write's own result is shown as before.
    expect(await screen.findByTestId('action-alert')).toHaveTextContent('接单成功');
    await waitFor(() => expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(3));
  });

  it('claim page: a failed 加载更多 keeps the evidence; 重试 asks for that page again', async () => {
    const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
    let up = false;
    const m = signedIn({
      [DETAIL]: () => json(200, notVoted),
      [EVIDENCES]: (c) =>
        c.query.get('page') !== '2'
          ? json(200, page([evidence(1)], 1, true, 2))
          : up
            ? json(200, page([evidence(2)], 2, false, 2))
            : unavailable(),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    const section = await screen.findByTestId('evidence-section');
    fireEvent.click(await within(section).findByRole('button', { name: '加载更多' }));
    const bar = await within(section).findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用，请稍后再试');
    expect(within(section).getByText('证据说明 1')).toBeInTheDocument();
    up = true;
    fireEvent.click(within(bar).getByRole('button', { name: /^重\s*试$/ }));
    expect(await within(section).findByText('证据说明 2')).toBeInTheDocument();
    expect(within(section).queryByTestId('refetch-error')).toBeNull();
    // Page 1 was not read again: the retry asked for the page that failed.
    expect(
      m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`).filter((c) => c.query.get('page') === '1'),
    ).toHaveLength(1);
  });

  it('bounty hall: a take whose list refetch fails twice keeps the rows and shows the bar above them', async () => {
    const b1 = bounty(1);
    const m = signedIn({
      'GET /api/v1/bounties': [() => json(200, page([b1, bounty(2)])), unavailable],
      [`POST /api/v1/bounties/${b1.id}/take`]: () =>
        json(200, { bounty_id: b1.id, status: 'in_progress', version: 2 }),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await screen.findAllByTestId('bounty-card');
    fireEvent.click(within(row!).getByRole('button', { name: /^接\s*单$/ }));
    const tip = await screen.findByRole('tooltip');
    fireEvent.click(within(tip).getByRole('button', { name: /^确\s*定$/ }));

    const list = screen.getByTestId('hall-list');
    const bar = await within(list).findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用，请稍后再试');
    expect(within(list).getAllByTestId('bounty-card')).toHaveLength(2);
    expect(within(row!).getByTestId('bounty-note')).toHaveTextContent(TAKEN_TEXT);
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties')).toHaveLength(3));
  });

  it('notifications: 标为已读 whose list refetch fails twice keeps the rows and 全部标为已读', async () => {
    const n1 = {
      id: '01HZ8K3M5Q7R9T1V3X5Z7B9N01',
      type: 'bounty.pending_acceptance',
      payload: {},
      read_at: null,
      created_at: '2026-12-24T01:30:00Z',
    };
    signedIn({
      'GET /api/v1/notifications': [
        () => json(200, page([n1, { ...n1, id: '01HZ8K3M5Q7R9T1V3X5Z7B9N02' }])),
        unavailable,
      ],
      'POST /api/v1/notifications/read': () => json(200, { ok: true }),
    });
    renderApp('/notifications');
    const [first] = await screen.findAllByTestId('notification');
    fireEvent.click(within(first!).getByRole('button', { name: '标为已读' }));
    const bar = await screen.findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用，请稍后再试');
    expect(screen.getAllByTestId('notification')).toHaveLength(2);
    expect(screen.getByRole('button', { name: '全部标为已读' })).toBeEnabled();
  });

  it('bounty page: a first read that fails twice still shows the whole-page box', async () => {
    signedIn({ [BOUNTY]: unavailable });
    renderApp(`/bounties/${BOUNTY_ID}`);
    expect(await screen.findByTestId('query-error', {}, { timeout: 4000 })).toHaveTextContent(
      '服务暂时不可用，请稍后再试',
    );
    expect(screen.queryByTestId('bounty-detail')).toBeNull();
  });
});
