import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { focusManager } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, USER, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
const COMMENTS = `GET /api/v1/claims/${CLAIM_ID}/comments`;
const VOTE = `POST /api/v1/claims/${CLAIM_ID}/votes`;
const UNLIKE = `DELETE /api/v1/claims/${CLAIM_ID}/votes/like`;
const ADD_EVIDENCE = `POST /api/v1/claims/${CLAIM_ID}/evidences`;
const ADD_COMMENT = `POST /api/v1/claims/${CLAIM_ID}/comments`;
const PRESIGN = 'POST /api/v1/uploads/presign';
const SUMMARY = `GET /api/v1/claims/${CLAIM_ID}/ai-summary`;
const PATH = `/claims/${CLAIM_ID}`;
const KEY = /^[0-9a-f-]{36}$/;

const ALL = ['vote', 'comment', 'add_evidence', 'create_bounty'];
const NOT_VOTED = detail({ my_votes: { like: false, credibility: null }, allowed_actions: ALL });
const STATS = { credible_count: 31, not_credible_count: 19, like_count: 12, participant_count: 50 };
const VOTED = detail({
  stats: STATS,
  my_votes: { like: false, credibility: 'credible' },
  allowed_actions: ALL,
});
const SUMMARY_BODY = {
  claim_id: CLAIM_ID,
  summary: '支持方引用了两项研究；反驳方指出样本量较小。',
  generated_at: '2026-12-22T08:00:00Z',
  evidence_count: 2,
  model: 'fake',
};

function claimPage(d: ReturnType<typeof detail>, extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [DETAIL]: () => json(200, d),
    [EVIDENCES]: () => json(200, page([evidence(1)], 1, false, 1)),
    [COMMENTS]: () => json(200, page([comment(1)], 1, false, 1)),
    [SUMMARY]: () => json(200, SUMMARY_BODY),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...handlers });
}

function loginPrompts(calls: Call[]) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === 'login_prompted');
}

/** The opinions (comments) are the second tab, 「观点 N」, as in the prototype; open it and return its list. */
async function openOpinions() {
  fireEvent.click(await screen.findByRole('tab', { name: /^观点/ }));
  return screen.findByTestId('comment-section');
}

async function voteBox() {
  const box = await screen.findByTestId('vote-panel');
  // Wait for the session to be restored (the user entry shows the nickname).
  await screen.findByTestId('user-entry');
  return box;
}

const btn = (box: HTMLElement, name: RegExp | string) => within(box).getByRole('button', { name });
const CREDIBLE = /^可\s*信$/;
const NOT_CREDIBLE = /^不可信$/;
const PARTLY = /^部分可信$/;
const LIKE = /^喜\s*欢$/;
const DISLIKE = /^不喜欢$/;

/** A promise the test resolves by hand, to hold a request in flight. */
function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

describe('FR-CL-4 votes on the claim page', { timeout: 20_000 }, () => {
  it('a credibility vote is sent with a token and an Idempotency-Key, and the bars appear at once', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, VOTED)],
        [VOTE]: () => json(200, { like: false, credibility: 'credible' }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
    fireEvent.click(btn(box, CREDIBLE));
    expect(await screen.findByTestId('credibility-bar')).toHaveTextContent('可信 62%（31 票）');
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({ kind: 'credibility', value: 'credible' });
    expect(sent[0]!.auth).toBe('Bearer access-2');
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    // The claim was read again right after the vote (stats within 5 s, FR-CL-4).
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`).length).toBeGreaterThanOrEqual(2);
  });

  it('the credibility vote can be changed; clicking the value already chosen sends nothing', async () => {
    const m = signedIn(
      claimPage(VOTED, {
        [DETAIL]: [
          () => json(200, VOTED),
          () => json(200, { ...VOTED, my_votes: { like: false, credibility: 'not_credible' } }),
        ],
        [VOTE]: () => json(200, { like: false, credibility: 'not_credible' }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, CREDIBLE));
    fireEvent.click(btn(box, NOT_CREDIBLE));
    await waitFor(() => expect(btn(box, NOT_CREDIBLE)).toHaveAttribute('aria-pressed', 'true'));
    expect(btn(box, CREDIBLE)).toHaveAttribute('aria-pressed', 'false');
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`);
    expect(sent.map((c) => c.body)).toEqual([{ kind: 'credibility', value: 'not_credible' }]);
  });

  it('部分可信 is a credibility vote of its own (CI-O-003): sent, shown, changed, and a repeat sends nothing', async () => {
    const partly = { ...NOT_VOTED, stats: STATS, my_votes: { like: false, credibility: 'partly_credible' } };
    const credible = { ...partly, my_votes: { like: false, credibility: 'credible' } };
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, partly), () => json(200, credible)],
        [VOTE]: [
          () => json(200, { like: false, credibility: 'partly_credible' }),
          () => json(200, { like: false, credibility: 'credible' }),
        ],
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, PARTLY));
    // Any of the three values counts as having voted: the bars appear.
    expect(await screen.findByTestId('credibility-bar')).toBeInTheDocument();
    await waitFor(() => expect(btn(box, PARTLY)).toHaveAttribute('aria-pressed', 'true'));
    expect(screen.getByTestId('credibility-column')).toHaveTextContent('可以改投另一项');
    fireEvent.click(btn(box, PARTLY)); // the value already chosen: nothing is sent
    fireEvent.click(btn(box, CREDIBLE));
    await waitFor(() => expect(btn(box, CREDIBLE)).toHaveAttribute('aria-pressed', 'true'));
    expect(btn(box, PARTLY)).toHaveAttribute('aria-pressed', 'false');
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`);
    expect(sent.map((c) => c.body)).toEqual([
      { kind: 'credibility', value: 'partly_credible' },
      { kind: 'credibility', value: 'credible' },
    ]);
    // Two different intents, two different keys.
    expect(sent[0]!.headers.get('Idempotency-Key')).not.toBe(sent[1]!.headers.get('Idempotency-Key'));
  });

  it('like and unlike: a like is a vote of its own kind, and a second click withdraws it', async () => {
    const liked = { ...NOT_VOTED, my_votes: { like: true, credibility: null } };
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, liked), () => json(200, NOT_VOTED)],
        [VOTE]: () => json(200, { like: true, credibility: null }),
        [UNLIKE]: () => json(200, { like: false, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, LIKE));
    await waitFor(() => expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)[0]!.body).toEqual({
      kind: 'like',
      value: 'like',
    });
    // A like alone shows no statistics: only a credibility vote does (spec 13.2).
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
    fireEvent.click(btn(box, LIKE));
    await waitFor(() => expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'false'));
    expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(1);
  });

  it('dislike (CI-O-002): 不喜欢 sends value dislike, a second click withdraws it with removeLike', async () => {
    const disliked = { ...NOT_VOTED, my_votes: { like: false, dislike: true, credibility: null } };
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, disliked), () => json(200, NOT_VOTED)],
        [VOTE]: () => json(200, { like: false, dislike: true, credibility: null }),
        [UNLIKE]: () => json(200, { like: false, dislike: false, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(btn(box, DISLIKE));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'false');
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`);
    expect(sent.map((c) => c.body)).toEqual([{ kind: 'like', value: 'dislike' }]);
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(screen.getByTestId('like-column')).toHaveTextContent('再点一次取消');
    // A dislike alone shows no statistics either.
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
    fireEvent.click(btn(box, DISLIKE));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'false'));
    expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(1);
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(1);
    expect(screen.getByTestId('like-column')).not.toHaveTextContent('再点一次取消');
  });

  it('dislike (CI-O-002): pressing the other one replaces the vote, like → dislike → like, no removeLike', async () => {
    const liked = { ...NOT_VOTED, my_votes: { like: true, dislike: false, credibility: null } };
    const disliked = { ...NOT_VOTED, my_votes: { like: false, dislike: true, credibility: null } };
    const m = signedIn(
      claimPage(liked, {
        [DETAIL]: [() => json(200, liked), () => json(200, disliked), () => json(200, liked)],
        [VOTE]: [
          () => json(200, { like: false, dislike: true, credibility: null }),
          () => json(200, { like: true, dislike: false, credibility: null }),
        ],
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(btn(box, DISLIKE));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(btn(box, LIKE));
    await waitFor(() => expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'false');
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`);
    expect(sent.map((c) => c.body)).toEqual([
      { kind: 'like', value: 'dislike' },
      { kind: 'like', value: 'like' },
    ]);
    // Two different intents, two different keys.
    expect(sent[0]!.headers.get('Idempotency-Key')).not.toBe(sent[1]!.headers.get('Idempotency-Key'));
    expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(0);
  });

  it('E33 dislike: a double click is one request, and 喜欢 is disabled meanwhile', async () => {
    const hold = deferred<Response>();
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [
          () => json(200, NOT_VOTED),
          () => json(200, { ...NOT_VOTED, my_votes: { like: false, dislike: true, credibility: null } }),
        ],
        [VOTE]: () => hold.promise,
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    const dislike = btn(box, DISLIKE);
    fireEvent.click(dislike);
    fireEvent.click(dislike);
    await waitFor(() => expect(btn(box, LIKE)).toBeDisabled());
    expect(btn(box, CREDIBLE)).toBeDisabled();
    fireEvent.click(btn(box, LIKE));
    hold.resolve(json(200, { like: false, dislike: true, credibility: null }));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(1);
  });

  it('the author of a folded claim can withdraw a dislike, and nothing else (CI-B-003 (4), CI-O-002)', async () => {
    const folded = detail({
      claim: { ...detail().claim, status: 'folded' },
      creator: { id: USER.id, nickname: USER.nickname },
      my_votes: { like: false, dislike: true, credibility: null },
      allowed_actions: [],
    });
    const m = signedIn(
      claimPage(folded, {
        [DETAIL]: [
          () => json(200, folded),
          () => json(200, { ...folded, my_votes: { like: false, dislike: false, credibility: null } }),
        ],
        [UNLIKE]: () => json(200, { like: false, dislike: false, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(
      within(box)
        .getAllByRole('button')
        .map((b) => b.textContent?.replace(/\s/g, '')),
    ).toEqual(['不喜欢']);
    fireEvent.click(btn(box, DISLIKE));
    await waitFor(() => expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(1));
    await waitFor(() => expect(screen.queryByTestId('vote-panel')).toBeNull());
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(0);
  });

  it('an older server without my_votes.dislike: 不喜欢 shows as not pressed', async () => {
    signedIn(claimPage({ ...NOT_VOTED, my_votes: { like: true, credibility: null } }));
    renderApp(PATH);
    const box = await voteBox();
    expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'true');
    expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'false');
  });

  it('E33 a double click is one request: every vote button is disabled until the response', async () => {
    const hold = deferred<Response>();
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, VOTED)],
        [VOTE]: () => hold.promise,
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    const credible = btn(box, CREDIBLE);
    fireEvent.click(credible);
    fireEvent.click(credible);
    await waitFor(() => expect(btn(box, NOT_CREDIBLE)).toBeDisabled());
    expect(btn(box, LIKE)).toBeDisabled();
    fireEvent.click(btn(box, NOT_CREDIBLE));
    fireEvent.click(btn(box, LIKE));
    hold.resolve(json(200, { like: false, credibility: 'credible' }));
    await screen.findByTestId('credibility-bar');
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(1);
  });

  it('a retry after a network error reuses the Idempotency-Key; the next intent gets a new one', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, VOTED)],
        [VOTE]: [
          () => Promise.reject(new TypeError('Failed to fetch')),
          () => json(200, { like: false, credibility: 'credible' }),
          () => json(200, { like: false, credibility: 'not_credible' }),
        ],
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, CREDIBLE));
    expect(await screen.findByTestId('vote-error')).toHaveTextContent('网络连接失败');
    fireEvent.click(btn(box, CREDIBLE));
    await screen.findByTestId('credibility-bar');
    fireEvent.click(btn(box, NOT_CREDIBLE));
    await waitFor(() => expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(3));
    const keys = m
      .to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys[0]).toBe(keys[1]);
    expect(keys[2]).not.toBe(keys[1]);
  });

  it('the creator has no credibility buttons on their own claim, only 喜欢 and 不喜欢 (CI-B-003 (1))', async () => {
    signedIn(
      claimPage(
        detail({
          creator: { id: USER.id, nickname: USER.nickname },
          stats: { credible_count: 0, not_credible_count: 0, like_count: 0, participant_count: 0 },
          my_votes: { like: false, credibility: null },
          allowed_actions: ALL,
        }),
      ),
    );
    renderApp(PATH);
    const box = await voteBox();
    await waitFor(() => expect(within(box).queryByRole('button', { name: CREDIBLE })).toBeNull());
    expect(within(box).queryByRole('button', { name: NOT_CREDIBLE })).toBeNull();
    expect(btn(box, LIKE)).toBeInTheDocument();
    expect(btn(box, DISLIKE)).toBeInTheDocument();
    expect(box).toHaveTextContent('发起人不能给自己的说法投可信度票');
  });

  it('the creator may dislike their own claim, under the same rule as like (CI-O-002)', async () => {
    const mine = detail({
      creator: { id: USER.id, nickname: USER.nickname },
      stats: {
        credible_count: 0,
        not_credible_count: 0,
        like_count: 0,
        dislike_count: 0,
        participant_count: 0,
      },
      my_votes: { like: false, dislike: false, credibility: null },
      allowed_actions: ALL,
    });
    const m = signedIn(
      claimPage(mine, {
        [DETAIL]: [
          () => json(200, mine),
          () => json(200, { ...mine, my_votes: { like: false, dislike: true, credibility: null } }),
        ],
        [VOTE]: () => json(200, { like: false, dislike: true, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, DISLIKE));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`).map((c) => c.body)).toEqual([
      { kind: 'like', value: 'dislike' },
    ]);
  });

  it('E33 withdrawing a dislike: a double click is one removeLike', async () => {
    const hold = deferred<Response>();
    const disliked = { ...NOT_VOTED, my_votes: { like: false, dislike: true, credibility: null } };
    const m = signedIn(
      claimPage(disliked, {
        [DETAIL]: [() => json(200, disliked), () => json(200, NOT_VOTED)],
        [UNLIKE]: () => hold.promise,
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    const dislike = btn(box, DISLIKE);
    fireEvent.click(dislike);
    fireEvent.click(dislike);
    await waitFor(() => expect(btn(box, LIKE)).toBeDisabled());
    fireEvent.click(btn(box, LIKE));
    hold.resolve(json(200, { like: false, dislike: false, credibility: null }));
    await waitFor(() => expect(btn(box, DISLIKE)).toHaveAttribute('aria-pressed', 'false'));
    expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(1);
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`)).toHaveLength(0);
  });

  it('the creator may like their own claim', async () => {
    const mine = detail({
      creator: { id: USER.id, nickname: USER.nickname },
      stats: { credible_count: 0, not_credible_count: 0, like_count: 0, participant_count: 0 },
      my_votes: { like: false, credibility: null },
      allowed_actions: ALL,
    });
    const m = signedIn(
      claimPage(mine, {
        [DETAIL]: [
          () => json(200, mine),
          () => json(200, { ...mine, my_votes: { like: true, credibility: null } }),
        ],
        [VOTE]: () => json(200, { like: true, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, LIKE));
    await waitFor(() => expect(btn(box, LIKE)).toHaveAttribute('aria-pressed', 'true'));
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/votes`).map((c) => c.body)).toEqual([
      { kind: 'like', value: 'like' },
    ]);
  });

  it('the author of a folded claim can still withdraw a like (CI-B-003 (4)), and nothing else', async () => {
    const folded = detail({
      claim: { ...detail().claim, status: 'folded' },
      creator: { id: USER.id, nickname: USER.nickname },
      my_votes: { like: true, credibility: null },
      allowed_actions: [],
    });
    const m = signedIn(
      claimPage(folded, {
        [DETAIL]: [
          () => json(200, folded),
          () => json(200, { ...folded, my_votes: { like: false, credibility: null } }),
        ],
        [UNLIKE]: () => json(200, { like: false, credibility: null }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(
      within(box)
        .getAllByRole('button')
        .map((b) => b.textContent?.replace(/\s/g, '')),
    ).toEqual(['喜欢']);
    // The credibility column says why it has no buttons, instead of standing empty.
    expect(screen.getByTestId('credibility-column')).toHaveTextContent('说法已折叠，不能再投可信度票');
    expect(screen.getByTestId('credibility-column')).not.toHaveTextContent('发起人不能');
    fireEvent.click(btn(box, LIKE));
    await waitFor(() => expect(m.to('DELETE', `/api/v1/claims/${CLAIM_ID}/votes/like`)).toHaveLength(1));
    // Once the like is gone there is nothing left to do on a folded claim.
    await waitFor(() => expect(screen.queryByTestId('vote-panel')).toBeNull());
  });

  it('while the session is restoring there is no vote button to click and no login prompt', async () => {
    const refresh = deferred<Response>();
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    const m = mockFetch({ ...claimPage(NOT_VOTED), 'POST /api/v1/auth/refresh': () => refresh.promise });
    renderApp(PATH);
    await waitFor(() => expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(1));
    await new Promise((r) => setTimeout(r, 300));
    // The claim is read once the user is known, so nothing can be clicked as a "guest" meanwhile.
    expect(screen.queryByTestId('vote-panel')).toBeNull();
    refresh.resolve(json(200, tokenPair(2)));
    const box = await voteBox();
    expect(btn(box, CREDIBLE)).toBeEnabled();
    expect(loginPrompts(m.calls)).toHaveLength(0);
  });

  it('E34 a vote on a claim folded meanwhile shows 该说法已折叠 and reads the claim again', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [VOTE]: () => apiError(409, 'CLAIM_FOLDED', '该说法已折叠'),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    const before = m.to('GET', `/api/v1/claims/${CLAIM_ID}`).length;
    fireEvent.click(btn(box, CREDIBLE));
    expect(await screen.findByTestId('vote-error')).toHaveTextContent('该说法已折叠');
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`).length).toBeGreaterThan(before));
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
  });

  it('a refused vote (403) shows the server message and no statistics', async () => {
    signedIn(claimPage(NOT_VOTED, { [VOTE]: () => apiError(403, 'FORBIDDEN', 'AI 账号不能投票') }));
    renderApp(PATH);
    const box = await voteBox();
    fireEvent.click(btn(box, NOT_CREDIBLE));
    expect(await screen.findByTestId('vote-error')).toHaveTextContent('AI 账号不能投票');
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
  });

  it('E14 a guest clicking 不喜欢 gets the login prompt (trigger vote, as like); no vote is sent', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const box = await screen.findByTestId('vote-panel');
    fireEvent.click(btn(box, DISLIKE));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'vote' } });
    expect(m.calls.filter((c) => c.path.includes('/votes'))).toHaveLength(0);
  });

  it('E14 a guest clicking like gets the login prompt (trigger vote); no vote is sent', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const box = await screen.findByTestId('vote-panel');
    fireEvent.click(btn(box, LIKE));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'vote' } });
    expect(m.calls.filter((c) => c.path.includes('/votes'))).toHaveLength(0);
  });
});

async function openEvidenceForm() {
  await screen.findByTestId('user-entry');
  const section = await screen.findByTestId('evidence-section');
  fireEvent.click(within(section).getByRole('button', { name: '提交证据' }));
  return screen.findByTestId('evidence-form');
}

function fill(form: HTMLElement, v: { stance?: '支持' | '反驳'; body?: string; url?: string }) {
  if (v.stance) fireEvent.click(within(form).getByLabelText(v.stance));
  if (v.body !== undefined)
    fireEvent.change(within(form).getByPlaceholderText('写清这条证据说明了什么'), {
      target: { value: v.body },
    });
  if (v.url !== undefined)
    fireEvent.change(within(form).getByPlaceholderText('https://...'), { target: { value: v.url } });
}

/**
 * Picks files and waits until the upload list shows them: Ant Design's Upload reports the change after its async
 * `beforeUpload`, and a submit during that would be discarded by the form as out of date.
 */
async function choose(form: HTMLElement, ...files: File[]) {
  const input = form.querySelector('input[type="file"]') as HTMLInputElement;
  fireEvent.change(input, { target: { files } });
  for (const f of files) await within(form).findByText(f.name);
}

function file(name: string, type: string, size = 100): File {
  const f = new File(['x'], name, { type });
  Object.defineProperty(f, 'size', { value: size });
  return f;
}

const submit = (form: HTMLElement) =>
  fireEvent.click(within(form).getByRole('button', { name: /^提\s*交$/ }));

const CREATED = evidence(9, { body: '新证据', source_url: 'https://example.com/new' });

describe('FR-CL-5 evidence and comments on the claim page', { timeout: 20_000 }, () => {
  it('E31 neither a source link nor a material: refused next to the source field, nothing sent', async () => {
    const m = signedIn(claimPage(NOT_VOTED));
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '一项研究' });
    submit(form);
    expect(await within(form).findByText('请填写来源链接或上传材料')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(0);
  });

  it('E31 a link that is not http(s) is refused; stance and explanation are required', async () => {
    const m = signedIn(claimPage(NOT_VOTED));
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { url: 'ftp://example.com/a' });
    submit(form);
    expect(await within(form).findByText('来源链接必须以 http:// 或 https:// 开头')).toBeInTheDocument();
    expect(within(form).getByText('请选择支持或反驳')).toBeInTheDocument();
    expect(within(form).getByText('请填写证据说明')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(0);
  });

  it('evidence with a link: sent once with a key, the list and counts are read again (E32: never fetched)', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [EVIDENCES]: [
          () => json(200, page([evidence(1)], 1, false, 1)),
          () => json(200, page([CREATED, evidence(1)], 1, false, 2)),
        ],
        [ADD_EVIDENCE]: () => json(201, CREATED),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '反驳', body: '  新证据  ', url: ' HTTPS://example.com/new ' });
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toHaveTextContent('证据已提交');
    expect(await screen.findByText('新证据')).toBeInTheDocument();
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({
      stance: 'refute',
      body: '新证据',
      source_url: 'https://example.com/new',
    });
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    // Only the API is called: the source link itself is never requested (E32).
    expect(m.calls.every((c) => c.path.startsWith('/api/v1/'))).toBe(true);
  });

  it('evidence with materials: presign, PUT to the object store without the bearer token, then the keys', async () => {
    let n = 0;
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [PRESIGN]: () => {
          n += 1;
          return json(200, {
            object_key: `evidence/${USER.id}/OBJ${n}`,
            upload_url: `https://minio.test/yt-materials/evidence/OBJ${n}?X-Amz-Signature=abc`,
            method: 'PUT',
            headers: { 'Content-Type': 'image/png', 'If-None-Match': '*' },
            expires_in: 900,
          });
        },
        'PUT /yt-materials/evidence/OBJ1': () => new Response(null, { status: 200 }),
        'PUT /yt-materials/evidence/OBJ2': () => new Response(null, { status: 200 }),
        [ADD_EVIDENCE]: () => json(201, CREATED),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图和报告' });
    await choose(form, file('shot.png', 'image/png', 2048), file('report.pdf', 'application/pdf', 4096));
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    const presigns = m.to('POST', '/api/v1/uploads/presign');
    expect(presigns.map((c) => c.body)).toEqual([
      { filename: 'shot.png', mime: 'image/png', size_bytes: 2048 },
      { filename: 'report.pdf', mime: 'application/pdf', size_bytes: 4096 },
    ]);
    const puts = m.calls.filter((c) => c.method === 'PUT');
    expect(puts).toHaveLength(2);
    expect(puts.every((c) => c.auth === null)).toBe(true);
    expect(puts[0]!.headers.get('If-None-Match')).toBe('*');
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)[0]!.body).toEqual({
      stance: 'support',
      body: '截图和报告',
      material_keys: [`evidence/${USER.id}/OBJ1`, `evidence/${USER.id}/OBJ2`],
    });
  });

  it('a retry after a failed submit uploads nothing again and reuses the Idempotency-Key', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [PRESIGN]: () =>
          json(200, {
            object_key: `evidence/${USER.id}/OBJ1`,
            upload_url: 'https://minio.test/b/OBJ1',
            method: 'PUT',
            headers: {},
            expires_in: 900,
          }),
        'PUT /b/OBJ1': () => new Response(null, { status: 200 }),
        [ADD_EVIDENCE]: [
          () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
          () => json(201, CREATED),
        ],
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图' });
    await choose(form, file('a.webp', 'image/webp'));
    submit(form);
    expect(await within(form).findByTestId('evidence-alert')).toHaveTextContent('服务暂时不可用');
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
    expect(m.calls.filter((c) => c.method === 'PUT')).toHaveLength(1);
    const keys = m
      .to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBe(keys[1]);
  });

  it('E33 a second submit while the upload runs (Enter in a field) uploads and creates nothing more', async () => {
    const put = deferred<Response>();
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [PRESIGN]: () =>
          json(200, {
            object_key: `evidence/${USER.id}/OBJ1`,
            upload_url: 'https://minio.test/b/OBJ1',
            method: 'PUT',
            headers: {},
            expires_in: 900,
          }),
        'PUT /b/OBJ1': () => put.promise,
        [ADD_EVIDENCE]: () => json(201, CREATED),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图' });
    await choose(form, file('a.png', 'image/png'));
    submit(form);
    await waitFor(() => expect(m.calls.filter((c) => c.method === 'PUT')).toHaveLength(1));
    // A native submit, as Enter in the source field does; the button's loading state does not stop it.
    fireEvent.submit(form);
    fireEvent.submit(form);
    await new Promise((r) => setTimeout(r, 300));
    put.resolve(new Response(null, { status: 200 }));
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    await new Promise((r) => setTimeout(r, 300));
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
    expect(m.calls.filter((c) => c.method === 'PUT')).toHaveLength(1);
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(1);
  });

  it('a file of the wrong type or over 10 MB is refused before any upload', async () => {
    const m = signedIn(claimPage(NOT_VOTED));
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '材料' });
    await choose(form, file('a.gif', 'image/gif'));
    submit(form);
    expect(await within(form).findByText('只能上传 JPG、PNG、WebP 图片或 PDF')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(0);
  });

  it('a file over 10 MB is refused', async () => {
    const m = signedIn(claimPage(NOT_VOTED));
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '材料' });
    await choose(form, file('big.pdf', 'application/pdf', 10 * 1024 * 1024 + 1));
    submit(form);
    expect(await within(form).findByText('每个文件不能超过 10 MB')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(0);
  });

  it('an upload refused by the server (429) is shown next to the materials; no evidence is sent', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [PRESIGN]: () => apiError(429, 'RATE_LIMITED', '请求过于频繁，请稍后再试', {}),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '材料' });
    await choose(form, file('a.png', 'image/png'));
    submit(form);
    expect(await within(form).findByText('请求过于频繁，请稍后再试')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(0);
  });

  /** Presign answers OBJ1, OBJ2, ...; the PUT of each object answers what `put(n)` says. */
  function uploadsAnswering(put: (n: number) => number) {
    let n = 0;
    const handlers: Record<string, Handler> = {
      [PRESIGN]: () => {
        n += 1;
        return json(200, {
          object_key: `evidence/${USER.id}/OBJ${n}`,
          upload_url: `https://minio.test/b/OBJ${n}`,
          method: 'PUT',
          headers: {},
          expires_in: 900,
        });
      },
    };
    for (let i = 1; i <= 5; i += 1) handlers[`PUT /b/OBJ${i}`] = () => new Response(null, { status: put(i) });
    return handlers;
  }

  const evidencePosts = (m: { to: (method: string, path: string) => Call[] }) =>
    m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`);

  it('a failed upload is never sent: 重试 and 移除 are offered, and submit stays blocked until it is retried', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        ...uploadsAnswering((n) => (n === 1 ? 500 : 200)),
        [ADD_EVIDENCE]: () => json(201, CREATED),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图' });
    await choose(form, file('a.png', 'image/png'));
    submit(form);
    const failed = await within(form).findByTestId('material-failed');
    expect(failed).toHaveTextContent('a.png：材料上传失败，请重试');
    // The same message next to the field (Ant Design shows field errors a moment later).
    await waitFor(() =>
      expect(form.querySelector('.ant-form-item-explain-error')).toHaveTextContent('材料上传失败，请重试'),
    );
    expect(evidencePosts(m)).toHaveLength(0);
    // A second submit neither sends the request nor uploads behind the user's back.
    submit(form);
    expect(await within(form).findByText('有材料上传失败，请重试或移除')).toBeInTheDocument();
    await new Promise((r) => setTimeout(r, 100));
    expect(evidencePosts(m)).toHaveLength(0);
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
    fireEvent.click(within(failed).getByRole('button', { name: /^重\s*试$/ }));
    await waitFor(() => expect(within(form).queryByTestId('material-failed')).toBeNull());
    await waitFor(() => expect(within(form).queryByText('有材料上传失败，请重试或移除')).toBeNull());
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    expect(evidencePosts(m)).toHaveLength(1);
    expect(evidencePosts(m)[0]!.body).toMatchObject({ material_keys: [`evidence/${USER.id}/OBJ2`] });
    // The retried file was uploaded once more; the submit after it uploaded nothing again.
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(2);
  });

  it('移除 a failed file: the evidence is sent with the link only', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        ...uploadsAnswering(() => 403),
        [ADD_EVIDENCE]: () => json(201, CREATED),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图', url: 'https://example.com/a' });
    await choose(form, file('a.png', 'image/png'));
    submit(form);
    const failed = await within(form).findByTestId('material-failed');
    fireEvent.click(within(failed).getByRole('button', { name: /^移\s*除$/ }));
    await waitFor(() => expect(within(form).queryByText('a.png')).toBeNull());
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    expect(evidencePosts(m)[0]!.body).toEqual({
      stance: 'support',
      body: '截图',
      source_url: 'https://example.com/a',
    });
  });

  it('a 400 on material_keys shows the server message; the files must be uploaded again before the next submit', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        ...uploadsAnswering(() => 200),
        [ADD_EVIDENCE]: [
          () =>
            apiError(400, 'VALIDATION_FAILED', '填写的内容不符合要求', {
              details: { fields: [{ field: 'material_keys', message: '材料无效或已过期，请重新上传' }] },
            }),
          () => json(201, CREATED),
        ],
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '截图' });
    await choose(form, file('a.png', 'image/png'));
    submit(form);
    const failed = await within(form).findByTestId('material-failed');
    expect(failed).toHaveTextContent('a.png：材料无效或已过期，请重新上传');
    submit(form);
    expect(await within(form).findByText('有材料上传失败，请重试或移除')).toBeInTheDocument();
    await new Promise((r) => setTimeout(r, 100));
    expect(evidencePosts(m)).toHaveLength(1);
    fireEvent.click(within(failed).getByRole('button', { name: /^重\s*试$/ }));
    await waitFor(() => expect(within(form).queryByTestId('material-failed')).toBeNull());
    submit(form);
    expect(await screen.findByTestId('evidence-done')).toBeInTheDocument();
    const posts = evidencePosts(m);
    expect(posts.map((c) => (c.body as { material_keys: string[] }).material_keys)).toEqual([
      [`evidence/${USER.id}/OBJ1`],
      [`evidence/${USER.id}/OBJ2`],
    ]);
    // New content, new intent: the second request has its own Idempotency-Key.
    expect(posts[1]!.headers.get('Idempotency-Key')).not.toBe(posts[0]!.headers.get('Idempotency-Key'));
  });

  it('E31 a field error from the server is shown next to its field', async () => {
    signedIn(
      claimPage(NOT_VOTED, {
        [ADD_EVIDENCE]: () =>
          apiError(400, 'VALIDATION_FAILED', '填写的内容不符合要求', {
            details: { fields: [{ field: 'source_url', message: '来源链接格式不正确' }] },
          }),
      }),
    );
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '说明', url: 'https://example.com/x' });
    submit(form);
    expect(await within(form).findByText('来源链接格式不正确')).toBeInTheDocument();
    expect(within(form).queryByTestId('evidence-alert')).toBeNull();
  });

  it('E34 evidence on a claim folded meanwhile shows 该说法已折叠', async () => {
    signedIn(claimPage(NOT_VOTED, { [ADD_EVIDENCE]: () => apiError(409, 'CLAIM_FOLDED', '该说法已折叠') }));
    renderApp(PATH);
    const form = await openEvidenceForm();
    fill(form, { stance: '支持', body: '说明', url: 'https://example.com/x' });
    submit(form);
    expect(await within(form).findByTestId('evidence-alert')).toHaveTextContent('该说法已折叠');
  });

  it('a comment is posted trimmed with a key, into the comment list only', async () => {
    const posted = comment(7, { body: '我也看到过' });
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [COMMENTS]: [
          () => json(200, page([comment(1)], 1, false, 1)),
          () => json(200, page([posted, comment(1)], 1, false, 2)),
        ],
        [ADD_COMMENT]: () => json(201, posted),
      }),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await openOpinions();
    const form = await screen.findByTestId('comment-form');
    fireEvent.change(within(form).getByLabelText('评论内容'), { target: { value: '  我也看到过 ' } });
    fireEvent.click(within(form).getByRole('button', { name: '发表评论' }));
    const cm = screen.getByTestId('comment-section');
    // Look in the list items, not the text area (React mirrors a text area's value as its text).
    await waitFor(() =>
      expect(
        within(cm)
          .getAllByTestId('comment')
          .map((c) => c.textContent),
      ).toEqual([expect.stringContaining('我也看到过'), expect.stringContaining('评论内容 1')]),
    );
    expect(within(screen.getByTestId('evidence-section')).queryByText('我也看到过')).toBeNull();
    const sent = m.to('POST', `/api/v1/claims/${CLAIM_ID}/comments`);
    expect(sent.map((c) => c.body)).toEqual([{ body: '我也看到过' }]);
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(0);
  });

  it('a comment retried after a network error keeps its Idempotency-Key', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [ADD_COMMENT]: [() => Promise.reject(new TypeError('Failed to fetch')), () => json(201, comment(7))],
      }),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await openOpinions();
    const form = await screen.findByTestId('comment-form');
    fireEvent.change(within(form).getByLabelText('评论内容'), { target: { value: '再试一次' } });
    fireEvent.click(within(form).getByRole('button', { name: '发表评论' }));
    expect(await within(form).findByTestId('comment-alert')).toHaveTextContent('网络连接失败');
    fireEvent.click(within(form).getByRole('button', { name: '发表评论' }));
    await waitFor(() => expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/comments`)).toHaveLength(2));
    const keys = m
      .to('POST', `/api/v1/claims/${CLAIM_ID}/comments`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys[0]).toMatch(KEY);
    expect(keys[1]).toBe(keys[0]);
  });

  it('an empty comment is refused without a request', async () => {
    const m = signedIn(claimPage(NOT_VOTED));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await openOpinions();
    const form = await screen.findByTestId('comment-form');
    fireEvent.change(within(form).getByLabelText('评论内容'), { target: { value: '   ' } });
    fireEvent.click(within(form).getByRole('button', { name: '发表评论' }));
    expect(await within(form).findByText('请填写评论内容')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/claims/${CLAIM_ID}/comments`)).toHaveLength(0);
  });

  it('E34 a comment on a claim folded meanwhile shows 该说法已折叠', async () => {
    signedIn(claimPage(NOT_VOTED, { [ADD_COMMENT]: () => apiError(409, 'CLAIM_FOLDED', '该说法已折叠') }));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await openOpinions();
    const form = await screen.findByTestId('comment-form');
    fireEvent.change(within(form).getByLabelText('评论内容'), { target: { value: '评论' } });
    fireEvent.click(within(form).getByRole('button', { name: '发表评论' }));
    expect(await within(form).findByTestId('comment-alert')).toHaveTextContent('该说法已折叠');
  });

  it('no forms when the server does not allow them (banned user, folded claim)', async () => {
    signedIn(claimPage(detail({ my_votes: { like: false, credibility: null }, allowed_actions: [] })));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await within(await openOpinions()).findByText('评论内容 1');
    expect(screen.queryByRole('button', { name: '提交证据' })).toBeNull();
    expect(screen.queryByTestId('comment-form')).toBeNull();
  });

  it('E14 a guest clicking 提交证据 gets the login prompt (trigger evidence); no form opens, nothing is sent', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const ev = await screen.findByTestId('evidence-section');
    fireEvent.click(within(ev).getByRole('button', { name: '提交证据' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'evidence' } });
    expect(screen.queryByTestId('evidence-form')).toBeNull();
    expect(m.calls.filter((c) => c.method === 'POST' && c.path !== '/api/v1/events')).toHaveLength(0);
  });

  it('E14 a guest clicking 发表评论 gets the login prompt (trigger comment); nothing is sent', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const cm = await openOpinions();
    expect(within(cm).queryByTestId('comment-form')).toBeNull();
    fireEvent.click(within(cm).getByRole('button', { name: '发表评论' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'comment' } });
    expect(m.calls.filter((c) => c.method === 'POST' && c.path !== '/api/v1/events')).toHaveLength(0);
  });
});

describe('FR-PL-3 AI summary only after a credibility vote', { timeout: 20_000 }, () => {
  it('E58 before a credibility vote nothing is requested and nothing is shown', async () => {
    const m = signedIn(claimPage({ ...NOT_VOTED, my_votes: { like: true, credibility: null } }));
    renderApp(PATH);
    await voteBox();
    await screen.findByText('证据说明 1');
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(0);
  });

  it('E58 a guest never requests the summary', async () => {
    const m = mockFetch(claimPage(detail({ ai_summary_available: true })));
    renderApp(PATH);
    await screen.findByText('证据说明 1');
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(0);
  });

  it('after a credibility vote: the summary as plain text, its evidence count, and no true/false judgement', async () => {
    const evil = '<img src=x onerror="window.__ai=1">整理';
    signedIn(claimPage(VOTED, { [SUMMARY]: () => json(200, { ...SUMMARY_BODY, summary: evil }) }));
    renderApp(PATH);
    const card = await screen.findByTestId('ai-summary');
    expect(await within(card).findByText(evil)).toBeInTheDocument();
    expect(card.querySelector('img')).toBeNull();
    expect(card).toHaveTextContent('根据 2 条证据整理（证据较少，仅供参考）');
    expect(card).toHaveTextContent('AI 只整理证据，不判断说法真假。');
  });

  it('voting makes the summary appear', async () => {
    const m = signedIn(
      claimPage(NOT_VOTED, {
        [DETAIL]: [() => json(200, NOT_VOTED), () => json(200, VOTED)],
        [VOTE]: () => json(200, { like: false, credibility: 'credible' }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(0);
    fireEvent.click(btn(box, CREDIBLE));
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
  });

  it('E58 a 403 from the server shows nothing', async () => {
    const m = signedIn(
      claimPage(VOTED, {
        [SUMMARY]: () => apiError(403, 'VOTE_REQUIRED_FOR_SUMMARY', '投票后才能查看 AI 摘要'),
      }),
    );
    renderApp(PATH);
    await screen.findByTestId('credibility-bar');
    // The request was made and answered 403; the card is then hidden.
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(1));
    await waitFor(() => expect(screen.queryByTestId('ai-summary')).toBeNull());
    expect(document.body.textContent).not.toContain('投票后才能查看 AI 摘要');
  });

  it('E58 a 403 cached before the vote does not hide the summary after the vote', async () => {
    const flagged = { ...NOT_VOTED, ai_summary_available: true };
    const m = signedIn(
      claimPage(flagged, {
        [DETAIL]: [() => json(200, flagged), () => json(200, { ...VOTED, ai_summary_available: true })],
        [SUMMARY]: [
          () => apiError(403, 'VOTE_REQUIRED_FOR_SUMMARY', '投票后才能查看 AI 摘要'),
          () => json(200, SUMMARY_BODY),
        ],
        [VOTE]: () => json(200, { like: false, credibility: 'credible' }),
      }),
    );
    renderApp(PATH);
    const box = await voteBox();
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(1));
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    fireEvent.click(btn(box, CREDIBLE));
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
  });

  it('E57 AI unavailable (503): 「AI 暂不可用」, and the claim, evidence and votes work as usual', async () => {
    signedIn(claimPage(VOTED, { [SUMMARY]: () => apiError(503, 'AI_UNAVAILABLE', 'AI 暂时不可用') }));
    renderApp(PATH);
    expect(await screen.findByTestId('ai-unavailable')).toHaveTextContent('AI 暂不可用');
    expect(screen.getByTestId('credibility-bar')).toBeInTheDocument();
    expect(await screen.findByText('证据说明 1')).toBeInTheDocument();
    expect(btn(screen.getByTestId('vote-panel'), NOT_CREDIBLE)).toBeEnabled();
  });
});

/**
 * CI-B-013 (2): the retries of the summary drive the clock instead of sleeping. Timers still run with real time
 * (shouldAdvanceTime, so findBy* keep polling), and `tick` jumps ahead at once. Each request records the fake
 * time it was sent at, so the spacing is checked exactly, whatever real time a slow runner adds.
 */
describe('FR-PL-3 AI summary retries while it is being made', { timeout: 20_000 }, () => {
  afterEach(() => {
    focusManager.setFocused(undefined);
    vi.useRealTimers();
  });

  function clock() {
    vi.useFakeTimers({
      shouldAdvanceTime: true,
      toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
    });
    return async (ms: number) => {
      await act(() => vi.advanceTimersByTimeAsync(ms));
    };
  }
  /** Request times (fake clock) of the summary. */
  const sentAt: number[] = [];
  beforeEach(() => void sentAt.splice(0));
  const timed = (h: () => Response) => () => {
    sentAt.push(Date.now());
    return h();
  };
  const making = (seconds: string) =>
    timed(() => apiError(503, 'AI_UNAVAILABLE', 'AI 暂时不可用', {}, { 'Retry-After': seconds }));
  const ok = (summary = SUMMARY_BODY.summary) => timed(() => json(200, { ...SUMMARY_BODY, summary }));
  const gaps = () => sentAt.slice(1).map((t, i) => t - sentAt[i]!);

  it('E57 503 with Retry-After: 「生成中」, asked again after Retry-After seconds, then the summary', async () => {
    signedIn(claimPage(VOTED, { [SUMMARY]: [making('3'), making('3'), ok()] }));
    const tick = clock();
    renderApp(PATH);
    expect(await screen.findByTestId('ai-generating')).toHaveTextContent('生成中');
    expect(sentAt).toHaveLength(1);
    await tick(3100);
    await waitFor(() => expect(sentAt).toHaveLength(2));
    expect(screen.getByTestId('ai-generating')).toBeInTheDocument();
    await tick(3100);
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
    expect(sentAt).toHaveLength(3);
    for (const g of gaps()) expect(g).toBeGreaterThanOrEqual(3000);
    expect(screen.queryByTestId('ai-generating')).toBeNull();
    expect(screen.queryByTestId('ai-unavailable')).toBeNull();
  });

  it('E57 at most 5 retries, never more often than once a second (Retry-After: 0); then 「AI 暂不可用」 and 重试 starts again', async () => {
    signedIn(claimPage(VOTED, { [SUMMARY]: making('0') }));
    const tick = clock();
    renderApp(PATH);
    await screen.findByTestId('ai-generating');
    for (let n = 1; n <= 5; n++) {
      await tick(1100);
      await waitFor(() => expect(sentAt).toHaveLength(n + 1));
    }
    for (const g of gaps()) expect(g).toBeGreaterThanOrEqual(1000);
    const card = await screen.findByTestId('ai-unavailable');
    expect(card).toHaveTextContent('AI 暂不可用');
    await tick(60_000);
    // 1 request + 5 retries, then nothing on its own.
    expect(sentAt).toHaveLength(6);
    // The rest of the page works as usual.
    expect(btn(screen.getByTestId('vote-panel'), NOT_CREDIBLE)).toBeEnabled();
    fireEvent.click(within(card).getByRole('button', { name: /重\s*试/ }));
    await waitFor(() => expect(sentAt).toHaveLength(7));
    expect(await screen.findByTestId('ai-generating')).toBeInTheDocument();
  });

  it('E57 503 without Retry-After (model down): no automatic retry; 重试 asks again', async () => {
    signedIn(
      claimPage(VOTED, {
        [SUMMARY]: [timed(() => apiError(503, 'AI_UNAVAILABLE', 'AI 暂时不可用')), ok()],
      }),
    );
    const tick = clock();
    renderApp(PATH);
    const card = await screen.findByTestId('ai-unavailable');
    expect(screen.queryByTestId('ai-generating')).toBeNull();
    await tick(60_000);
    expect(sentAt).toHaveLength(1);
    fireEvent.click(within(card).getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
    expect(sentAt).toHaveLength(2);
  });

  it('E57 a 503 SERVICE_UNAVAILABLE with Retry-After is not a summary being made: no automatic retry', async () => {
    signedIn(
      claimPage(VOTED, {
        [SUMMARY]: timed(() =>
          apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用', {}, { 'Retry-After': '1' }),
        ),
      }),
    );
    const tick = clock();
    renderApp(PATH);
    await screen.findByTestId('ai-unavailable');
    await tick(10_000);
    expect(sentAt).toHaveLength(1);
  });

  it('E57 a summary already shown stays while a newer one is being made', async () => {
    signedIn(
      claimPage(VOTED, {
        [SUMMARY]: [ok(), making('1'), ok('新的整理')],
        [VOTE]: () => json(200, { like: false, credibility: 'not_credible' }),
      }),
    );
    const tick = clock();
    renderApp(PATH);
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
    // Changing the credibility vote asks for the summary again.
    fireEvent.click(btn(await voteBox(), NOT_CREDIBLE));
    expect(await screen.findByTestId('ai-generating')).toBeInTheDocument();
    expect(screen.getByText(SUMMARY_BODY.summary)).toBeInTheDocument();
    await tick(1100);
    expect(await screen.findByText('新的整理')).toBeInTheDocument();
    expect(screen.queryByTestId('ai-generating')).toBeNull();
  });

  it('E57 in a background tab the retry waits, and the card keeps saying 「生成中」', async () => {
    signedIn(claimPage(VOTED, { [SUMMARY]: [making('2'), ok()] }));
    const tick = clock();
    renderApp(PATH);
    await screen.findByTestId('ai-generating');
    act(() => focusManager.setFocused(false));
    await tick(10_000);
    expect(sentAt).toHaveLength(1);
    expect(screen.getByTestId('ai-generating')).toBeInTheDocument();
    expect(screen.queryByTestId('ai-unavailable')).toBeNull();
    act(() => focusManager.setFocused(true));
    expect(await screen.findByText(SUMMARY_BODY.summary)).toBeInTheDocument();
    expect(sentAt).toHaveLength(2);
  });
});
