import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { ARB_ID, arbitration } from '../test/arbitrations';
import { CLAIM_ID, claim, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type Panel = components['schemas']['ClaimReviewPanel'];
type Vote = components['schemas']['ClaimReviewVote'];

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const REVIEWS = `GET /api/v1/claims/${CLAIM_ID}/reviews`;
const PATH = `/claims/${CLAIM_ID}`;

const A = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9R01', nickname: '评审员阿青' };
const B = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9R02', nickname: '评审员老周' };
const C = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9R03', nickname: '评审员小林' };
const D = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9R04', nickname: '评审员大海' };

function vote(reviewer: Vote['reviewer'], decision: Vote['decision'], reason: string): Vote {
  return { reviewer, decision, reason, voted_at: '2026-12-25T10:00:00Z' };
}

function panel(round: number, result: Panel['result'], votes: Vote[]): Panel {
  return {
    panel_id: `01HZ8K3M5Q7R9T1V3X5Z7B9P0${round}`,
    round,
    result,
    closed_at: `2026-12-2${round + 3}T11:00:00Z`,
    votes,
  };
}

const ROUND_2 = panel(2, 'refuted', [
  vote(A, 'refuted', '荟萃分析显示钙摄入充足时没有关联。'),
  vote(B, 'refuted', '原始研究只说明相关，不能说明导致。'),
  vote(D, 'supported', '队列研究的样本量足够大。'),
]);
const ROUND_1 = panel(1, null, [
  vote(A, 'supported', '有一项队列研究支持这个说法。'),
  vote(B, 'refuted', '另一项研究得出相反结论。'),
  vote(C, 'insufficient', '两条证据都不是一手来源。'),
]);

function claimPage(reviews: Handler | Handler[], extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [DETAIL]: () => json(200, detail()),
    [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () => json(200, page([evidence(1)], 1, false, 1)),
    [`GET /api/v1/claims/${CLAIM_ID}/comments`]: () => json(200, page([comment(1)], 1, false, 1)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [REVIEWS]: reviews,
    ...extra,
  };
}

/**
 * The page is drawn, the reviews request was sent, and its answer has been handled: the component returns null
 * while the query is pending too, so an assertion of "nothing shown" before this point would prove nothing.
 */
async function loaded(m: ReturnType<typeof mockFetch>) {
  await screen.findByRole('heading', { level: 1 });
  await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/reviews`).length).toBeGreaterThan(0));
  // Let the answer be read and rendered (a few macrotasks; checked by mutation: rendering the heading for an
  // empty list makes the "nothing" tests fail).
  await act(() => new Promise((r) => setTimeout(r, 100)));
}

describe('FR-RV-2 the claim page shows the closed review panels with signed reasons', () => {
  it('a guest reads every closed panel, newest round first: round, result, and per reviewer the nickname, decision, reason', async () => {
    const m = mockFetch(claimPage(() => json(200, { items: [ROUND_2, ROUND_1] })));
    renderApp(PATH);
    const record = await screen.findByTestId('review-record');
    expect(within(record).getByText('评审记录')).toBeInTheDocument();
    const panels = within(record).getAllByTestId('review-panel');
    expect(panels.map((p) => within(p).getByTestId('review-panel-result').textContent)).toEqual([
      '第 2 轮评审 · 结果：不实',
      '第 1 轮评审 · 未形成结论',
    ]);
    // Beijing time, when the panel closed.
    expect(panels[0]).toHaveTextContent('2026/12/25 19:00 结束');
    const votes = within(panels[0]!).getAllByTestId('review-vote');
    expect(votes.map((v) => v.firstElementChild!.textContent)).toEqual([
      '评审员阿青：不实',
      '评审员老周：不实',
      '评审员大海：属实',
    ]);
    expect(votes[0]).toHaveTextContent('荟萃分析显示钙摄入充足时没有关联。');
    expect(votes[2]).toHaveTextContent('队列研究的样本量足够大。');
    // The signature is a link to the reviewer's profile.
    expect(within(votes[2]!).getByRole('link', { name: '评审员大海' })).toHaveAttribute(
      'href',
      `/users/${D.id}`,
    );
    // 证据不足 is the third choice of the review page.
    expect(within(panels[1]!).getAllByTestId('review-vote')[2]!.firstElementChild!.textContent).toBe(
      '评审员小林：证据不足',
    );
    // A guest's request carries no token.
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/reviews`)[0]!.auth).toBeNull();
  });

  it('a signed-in reader gets the same list, asked with the token', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      ...claimPage(() => json(200, { items: [ROUND_2] })),
    });
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    expect(await screen.findByText('第 2 轮评审 · 结果：不实')).toBeInTheDocument();
    const calls = m.to('GET', `/api/v1/claims/${CLAIM_ID}/reviews`);
    expect(calls[calls.length - 1]!.auth).toBe('Bearer access-2');
  });

  it('a claim without a closed panel shows nothing: no heading, no empty text', async () => {
    const m = mockFetch(claimPage(() => json(200, { items: [] })));
    renderApp(PATH);
    await loaded(m);
    expect(screen.queryByTestId('review-record')).toBeNull();
    expect(screen.queryByText('评审记录')).toBeNull();
  });

  it('a 404 (a folded claim, as getClaim) shows nothing', async () => {
    const m = mockFetch(claimPage(() => apiError(404, 'NOT_FOUND', '内容不存在')));
    renderApp(PATH);
    await loaded(m);
    expect(screen.queryByTestId('review-record')).toBeNull();
  });

  it('a failed read says so with a retry; the retry shows the panels', async () => {
    const m = mockFetch(
      claimPage([
        // The query client retries a 5xx once, so two failures reach the screen.
        () => apiError(500, 'INTERNAL', '服务器开小差了'),
        () => apiError(500, 'INTERNAL', '服务器开小差了'),
        () => json(200, { items: [ROUND_2] }),
      ]),
    );
    renderApp(PATH);
    const error = await screen.findByTestId('review-record-error', {}, { timeout: 10_000 });
    expect(error).toHaveTextContent('评审记录读取失败');
    // The rest of the page is unaffected.
    expect(screen.getByRole('heading', { level: 1, name: '喝咖啡会导致骨质疏松' })).toBeInTheDocument();
    const before = m.to('GET', `/api/v1/claims/${CLAIM_ID}/reviews`).length;
    fireEvent.click(within(error).getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText('第 2 轮评审 · 结果：不实', {}, { timeout: 10_000 })).toBeInTheDocument();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/reviews`).length).toBeGreaterThan(before);
  });

  it('a reason is plain text: markup is shown as typed, line breaks kept', async () => {
    const reason = '<b>加粗</b> <a href="javascript:alert(1)">点我</a>\n第二行';
    mockFetch(claimPage(() => json(200, { items: [panel(1, 'supported', [vote(A, 'supported', reason)])] })));
    renderApp(PATH);
    const v = await screen.findByTestId('review-vote');
    expect(v).toHaveTextContent('<b>加粗</b> <a href="javascript:alert(1)">点我</a>');
    expect(v.querySelector('b')).toBeNull();
    expect(within(v).getAllByRole('link')).toHaveLength(1); // the signature only
    expect(within(v).getByText(/第二行/).textContent).toContain('\n');
  });

  it('the record sits in the side column, below the vote buttons', async () => {
    mockFetch(claimPage(() => json(200, { items: [ROUND_2] })));
    renderApp(PATH);
    const record = await screen.findByTestId('review-record');
    const vote = screen.getByText('你觉得它是真的吗？');
    expect(vote.compareDocumentPosition(record) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // Not inside the evidence or comment tabs.
    expect(screen.getByTestId('evidence-section').contains(record)).toBe(false);
  });
});

describe('FR-RV-8 the claim page offers 申请异议仲裁 when allowed_actions has request_review_arbitration', () => {
  const REQUEST_PATH = `/api/v1/claims/${CLAIM_ID}/review-arbitration`;
  const DISSENTER = detail({
    claim: claim(1, {
      id: CLAIM_ID,
      title: '喝咖啡会导致骨质疏松',
      verdict_state: 'provisional',
      verdict: 'refuted',
    }),
    allowed_actions: ['vote', 'comment', 'request_review_arbitration'],
  });
  const reviewCase = arbitration({
    kind: 'review',
    bounty_id: null,
    claim_id: CLAIM_ID,
    my_role: 'dissenter',
    compensation_hold: 0,
    dissent_decision: 'supported',
    allowed_actions: ['statement'],
  });

  function signedIn(details: Handler | Handler[], extra: Record<string, Handler | Handler[]> = {}) {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    return mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      ...claimPage(() => json(200, { items: [ROUND_2] }), { [DETAIL]: details, ...extra }),
    });
  }

  async function press() {
    fireEvent.click(await screen.findByRole('button', { name: '申请异议仲裁' }));
    fireEvent.click(await screen.findByRole('button', { name: '确定申请' }));
  }

  it('the lone reviewer sees the button above 评审记录; confirming opens the new case', async () => {
    const m = signedIn(() => json(200, DISSENTER), {
      [`POST ${REQUEST_PATH}`]: () => json(201, reviewCase),
      [`GET /api/v1/arbitrations/${ARB_ID}`]: () => json(200, reviewCase),
    });
    renderApp(PATH);
    const box = await screen.findByTestId('dissent-request');
    expect(box).toHaveTextContent('这次评审是 2:1，你是唯一持不同结论的评审员，可以申请异议仲裁。');
    const record = await screen.findByTestId('review-record');
    expect(box.compareDocumentPosition(record) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await press();
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const calls = m.to('POST', REQUEST_PATH);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('no button without request_review_arbitration', async () => {
    const m = signedIn(() => json(200, detail({ allowed_actions: ['vote', 'comment'] })));
    renderApp(PATH);
    await loaded(m);
    expect(screen.queryByTestId('dissent-request')).toBeNull();
  });

  it('a guest gets no button, even from an answer that lists the action', async () => {
    const g = mockFetch(
      claimPage(() => json(200, { items: [ROUND_2] }), { [DETAIL]: () => json(200, DISSENTER) }),
    );
    renderApp(PATH);
    await loaded(g);
    expect(screen.queryByTestId('dissent-request')).toBeNull();
  });

  it('a 5xx keeps the key: pressing again resends the same key and opens the case', async () => {
    const m = signedIn(() => json(200, DISSENTER), {
      [`POST ${REQUEST_PATH}`]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂不可用'),
        () => json(201, reviewCase),
      ],
      [`GET /api/v1/arbitrations/${ARB_ID}`]: () => json(200, reviewCase),
    });
    renderApp(PATH);
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent('结果未知');
    await press();
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const keys = m.to('POST', REQUEST_PATH).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it('E63: the claim is read again, the button goes away and the server message stays', async () => {
    const m = signedIn([() => json(200, DISSENTER), () => json(200, detail({ allowed_actions: ['vote'] }))], {
      [`POST ${REQUEST_PATH}`]: () => apiError(409, 'DISSENT_WINDOW_CLOSED', '已过申请期或无申请资格'),
    });
    renderApp(PATH);
    await press();
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`).length).toBeGreaterThan(1));
    await waitFor(() => expect(screen.queryByRole('button', { name: '申请异议仲裁' })).toBeNull());
    expect(screen.getByTestId('dissent-error')).toHaveTextContent('已过申请期或无申请资格');
    expect(screen.getByTestId('location')).toHaveTextContent(PATH);
  });
});
