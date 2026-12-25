import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { MatchedClaim } from './MatchedClaim';
import {
  USER,
  claim,
  err,
  events,
  evidence,
  evidencePage,
  json,
  lookup,
  setup,
  tokenPair,
  type Call,
  type Handler,
} from '../test/fakeApi';
import type { ClaimSummary } from '../api/types';

const LOOKUP = 'POST /api/v1/claims/lookup';
const EVIDENCES = 'GET /api/v1/claims/{id}/evidences';
const DETAIL = 'GET /api/v1/claims/{id}';
const VOTE = 'POST /api/v1/claims/{id}/votes';
const KEY = /^[0-9a-f-]{36}$/;
const CREDIBLE = /^可\s?信$/;
const PARTLY = '部分可信';
const NOT_CREDIBLE = '不可信';

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const evidences: Handler = (c) =>
  json(200, evidencePage([1, 2, 3].map((n) => evidence(c.path.split('/')[4] ?? '', n))));

function detailOf(
  c: ClaimSummary,
  over: { credibility?: string | null; creatorId?: string; allowed?: string[] } = {},
) {
  return {
    claim: { ...c, source_urls: [] },
    creator: { id: over.creatorId ?? '01HCREATORZZZZZZZZZZZZZZZZ', nickname: '发起人' },
    stats: null,
    my_votes: { like: false, credibility: over.credibility ?? null },
    allowed_actions: over.allowed ?? ['vote', 'comment', 'add_evidence'],
    ai_summary_available: false,
  };
}

const votes = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path.endsWith('/votes'));
const detailReads = (calls: Call[]) =>
  calls.filter((c) => c.method === 'GET' && /^\/api\/v1\/claims\/[^/]+$/.test(c.path));

/** A matched page with one bound claim, its card open. */
function matched(routes: Record<string, Handler>, signedIn: boolean) {
  const c = claim({ title: '本市本周末全城停水 48 小时' });
  const t = setup({
    signedIn,
    routes: {
      [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact: [c] })),
      [EVIDENCES]: evidences,
      ...routes,
    },
  });
  render(<App deps={t.deps} />);
  return { ...t, claim: c };
}

async function voteRow() {
  return within(await screen.findByTestId('credibility-vote'));
}

describe('FR-PL-2 credibility vote in the side panel (CI-O-003)', () => {
  it('a guest sees 可信, 部分可信, 不可信 in that order; a click gets the login prompt (trigger vote) and sends nothing', async () => {
    const t = matched({}, false);
    const row = await voteRow();
    expect(row.getByText('你觉得它是真的吗？')).toBeInTheDocument();
    expect(row.getAllByRole('button').map((b) => b.textContent?.replace(/\s/g, ''))).toEqual([
      '可信',
      '部分可信',
      '不可信',
    ]);
    fireEvent.click(row.getByRole('button', { name: PARTLY }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'vote' }));
    expect(votes(t.calls)).toHaveLength(0);
    // A guest's vote is unknown, so the claim is not read for it.
    expect(detailReads(t.calls)).toHaveLength(0);
  });

  it('a signed-in user: the current vote is pressed; 部分可信 is sent with a token and an Idempotency-Key', async () => {
    const t = matched(
      {
        [DETAIL]: (c) =>
          json(200, detailOf(claim({ id: c.path.split('/')[4] }), { credibility: 'credible' })),
        [VOTE]: () => json(200, { like: false, credibility: 'partly_credible' }),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() =>
      expect(row.getByRole('button', { name: CREDIBLE })).toHaveAttribute('aria-pressed', 'true'),
    );
    expect(row.getByText('你投了：可信')).toBeInTheDocument();
    fireEvent.click(row.getByRole('button', { name: PARTLY }));
    await waitFor(() =>
      expect(row.getByRole('button', { name: PARTLY })).toHaveAttribute('aria-pressed', 'true'),
    );
    expect(row.getByRole('button', { name: CREDIBLE })).toHaveAttribute('aria-pressed', 'false');
    expect(row.getByText('你投了：部分可信')).toBeInTheDocument();
    const sent = votes(t.calls);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.path).toBe(`/api/v1/claims/${t.claim.id}/votes`);
    expect(sent[0]!.body).toEqual({ kind: 'credibility', value: 'partly_credible' });
    expect(sent[0]!.auth).toBe('Bearer at2');
    expect(sent[0]!.idempotencyKey).toMatch(KEY);
    // The value already chosen: nothing more is sent.
    fireEvent.click(row.getByRole('button', { name: PARTLY }));
    expect(votes(t.calls)).toHaveLength(1);
  });

  it('no vote numbers and no percentages in the panel, before or after the vote (FR-PL-2)', async () => {
    matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }))),
        [VOTE]: () => json(200, { like: false, credibility: 'not_credible' }),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() => expect(row.getByRole('button', { name: NOT_CREDIBLE })).toBeEnabled());
    expect(document.body.textContent).not.toMatch(/%|987654|\d\s*票/);
    fireEvent.click(row.getByRole('button', { name: NOT_CREDIBLE }));
    expect(await row.findByText('你投了：不可信')).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/%|987654|\d\s*票/);
  });

  it('a double click is one request: every button is disabled until the answer', async () => {
    let answer!: (r: Response) => void;
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }))),
        [VOTE]: () => new Promise<Response>((r) => (answer = r)),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() => expect(row.getByRole('button', { name: CREDIBLE })).toBeEnabled());
    // Held before the click: while loading, the spinner icon becomes part of the button's name.
    const credible = row.getByRole('button', { name: CREDIBLE });
    const partly = row.getByRole('button', { name: PARTLY });
    const notCredible = row.getByRole('button', { name: NOT_CREDIBLE });
    fireEvent.click(credible);
    fireEvent.click(credible);
    fireEvent.click(notCredible);
    await waitFor(() => expect(votes(t.calls)).toHaveLength(1));
    expect(partly).toBeDisabled();
    expect(notCredible).toBeDisabled();
    answer(json(200, { like: false, credibility: 'credible' }));
    await waitFor(() => expect(credible).toHaveAttribute('aria-pressed', 'true'));
    expect(votes(t.calls)).toHaveLength(1);
  });

  it('a refused vote shows the server message; trying the same value again reuses its Idempotency-Key', async () => {
    const answers = [
      () => err(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
      () => json(200, { like: false, credibility: 'credible' }),
    ];
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }))),
        [VOTE]: () => answers.shift()!(),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() => expect(row.getByRole('button', { name: CREDIBLE })).toBeEnabled());
    fireEvent.click(row.getByRole('button', { name: CREDIBLE }));
    expect(await screen.findByText('服务暂时不可用，请稍后再试')).toBeInTheDocument();
    expect(row.getByRole('button', { name: CREDIBLE })).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(row.getByRole('button', { name: CREDIBLE }));
    await waitFor(() =>
      expect(row.getByRole('button', { name: CREDIBLE })).toHaveAttribute('aria-pressed', 'true'),
    );
    expect(screen.queryByText('服务暂时不可用，请稍后再试')).toBeNull();
    const [a, b] = votes(t.calls);
    expect(a!.idempotencyKey).toMatch(KEY);
    expect(b!.idempotencyKey).toBe(a!.idempotencyKey);
  });

  it('the creator gets a note instead of the buttons', async () => {
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }), { creatorId: USER.id })),
      },
      true,
    );
    await screen.findByText('小明');
    expect(await screen.findByText('发起人不能给自己的说法投可信度票')).toBeInTheDocument();
    expect(screen.queryByTestId('credibility-vote')).toBeNull();
    expect(votes(t.calls)).toHaveLength(0);
  });

  it('no row when the server does not allow a vote, or the claim cannot be read', async () => {
    const t = matched(
      { [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }), { allowed: ['comment'] })) },
      true,
    );
    await screen.findByText('小明');
    await waitFor(() => expect(detailReads(t.calls)).toHaveLength(1));
    await screen.findAllByTestId('evidence-item');
    await waitFor(() => expect(screen.queryByTestId('credibility-vote')).toBeNull());
  });

  it('the claim cannot be read (404): no row, and no error on the card', async () => {
    const t = matched({ [DETAIL]: () => err(404, 'NOT_FOUND', '内容不存在') }, true);
    await screen.findByText('小明');
    await waitFor(() => expect(detailReads(t.calls)).toHaveLength(1));
    await waitFor(() => expect(screen.queryByTestId('credibility-vote')).toBeNull());
    expect(screen.queryByText('内容不存在')).toBeNull();
  });

  it('the candidates of a related result are rows without votes, likes or evidence (only bound claims have them)', async () => {
    const c = claim();
    const t = setup({
      routes: {
        [LOOKUP]: () =>
          json(
            200,
            lookup({
              result_type: 'related',
              candidates: [{ claim: c, similarity: 0.8, rank: 1, basis: 'title' }],
            }),
          ),
        [EVIDENCES]: evidences,
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByRole('link', { name: c.title })).toHaveAttribute(
      'href',
      expect.stringContaining(`/claims/${c.id}`),
    );
    expect(screen.queryByTestId('credibility-vote')).toBeNull();
    expect(screen.queryByTestId('like-vote')).toBeNull();
    expect(screen.queryByTestId('evidence-item')).toBeNull();
    expect(t.calls.filter((x) => x.path.endsWith('/evidences'))).toHaveLength(0);
  });

  it('review 1: A lost on the network, then B, then A again: the second A gets a new Idempotency-Key', async () => {
    const answers: (() => Response)[] = [
      () => {
        throw new TypeError('network'); // the server may have applied it; the answer is lost
      },
      () => json(200, { like: false, credibility: 'not_credible' }),
      () => json(200, { like: false, credibility: 'credible' }),
    ];
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }))),
        [VOTE]: () => answers.shift()!(),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() => expect(row.getByRole('button', { name: CREDIBLE })).toBeEnabled());
    fireEvent.click(row.getByRole('button', { name: CREDIBLE }));
    expect(await screen.findByText('网络连接失败，请检查网络后重试')).toBeInTheDocument();
    fireEvent.click(row.getByRole('button', { name: NOT_CREDIBLE }));
    expect(await row.findByText('你投了：不可信')).toBeInTheDocument();
    fireEvent.click(row.getByRole('button', { name: CREDIBLE }));
    expect(await row.findByText('你投了：可信')).toBeInTheDocument();
    const keys = votes(t.calls).map((c) => c.idempotencyKey);
    expect(keys).toHaveLength(3);
    expect(new Set(keys).size).toBe(3);
  });

  it('review 2: signing out while a vote is in flight: the late answer is dropped, the guest sees no 「你投了」', async () => {
    let answer!: (r: Response) => void;
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: c.path.split('/')[4] }))),
        [VOTE]: () => new Promise<Response>((r) => (answer = r)),
        'POST /api/v1/auth/logout': () => json(204, undefined),
      },
      true,
    );
    await screen.findByText('小明');
    const row = await voteRow();
    await waitFor(() => expect(row.getByRole('button', { name: CREDIBLE })).toBeEnabled());
    const partly = row.getByRole('button', { name: PARTLY });
    fireEvent.click(partly);
    await waitFor(() => expect(votes(t.calls)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    answer(json(200, { like: false, credibility: 'partly_credible' }));
    await waitFor(() => expect(partly).toBeEnabled());
    expect(partly).toHaveAttribute('aria-pressed', 'false');
    expect(screen.queryByText(/你投了/)).toBeNull();
  });

  it('while the session is being restored the buttons are disabled and nothing is read; then the own vote is read', async () => {
    // Rendered on its own: in the panel the lookup itself waits for the restore, so no card shows before it.
    const c = claim();
    const t = setup({
      routes: { [DETAIL]: () => json(200, detailOf(c, { credibility: 'not_credible' })) },
    });
    const prompt = vi.fn();
    const view = render(
      <MatchedClaim
        api={t.deps.api}
        claimId={c.id}
        auth={{ status: 'loading', user: null }}
        onLoginPrompt={prompt}
      />,
    );
    const row = await voteRow();
    for (const b of row.getAllByRole('button')) expect(b).toBeDisabled();
    expect(detailReads(t.calls)).toHaveLength(0);
    view.rerender(
      <MatchedClaim
        api={t.deps.api}
        claimId={c.id}
        auth={{ status: 'user', user: USER }}
        onLoginPrompt={prompt}
      />,
    );
    await waitFor(() =>
      expect(row.getByRole('button', { name: NOT_CREDIBLE })).toHaveAttribute('aria-pressed', 'true'),
    );
    expect(row.getByRole('button', { name: CREDIBLE })).toBeEnabled();
    expect(detailReads(t.calls)).toHaveLength(1);
    expect(prompt).not.toHaveBeenCalled();
  });

  it('a guest who signs in from the prompt gets the own vote read and can vote', async () => {
    const t = matched(
      {
        'POST /api/v1/auth/login': () => json(200, tokenPair(5)),
        [DETAIL]: (c) =>
          json(200, detailOf(claim({ id: c.path.split('/')[4] }), { credibility: 'credible' })),
      },
      false,
    );
    const row = await voteRow();
    expect(detailReads(t.calls)).toHaveLength(0);
    await t.deps.session.login('a@example.com', 'pw-123456'); // gitleaks:allow
    await screen.findByText('小明');
    await waitFor(() =>
      expect(row.getByRole('button', { name: CREDIBLE })).toHaveAttribute('aria-pressed', 'true'),
    );
    expect(detailReads(t.calls)).toHaveLength(1);
    expect(detailReads(t.calls)[0]!.auth).toBe('Bearer at5');
  });
});
