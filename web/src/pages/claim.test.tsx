import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { credibilityPercent, likePercent, likeShare } from '../lib/claimRules';
import { CLAIM_ID, CREATOR, claim, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, USER, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
const COMMENTS = `GET /api/v1/claims/${CLAIM_ID}/comments`;
const PATH = `/claims/${CLAIM_ID}`;

function claimPage(d: ReturnType<typeof detail>, extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [DETAIL]: () => json(200, d),
    [EVIDENCES]: () => json(200, page([evidence(1), evidence(2, { stance: 'refute' })], 1, false, 2)),
    [COMMENTS]: () => json(200, page([comment(1)], 1, false, 1)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...handlers });
}

const VOTED = detail({
  stats: { credible_count: 31, not_credible_count: 19, like_count: 12, participant_count: 50 },
  my_votes: { like: true, credibility: 'credible' },
  allowed_actions: ['vote', 'comment', 'add_evidence', 'create_bounty'],
});

/** The opinions (comments) are the second tab, 「观点 N」, as in the prototype; open it and return its list. */
async function openOpinions() {
  fireEvent.click(await screen.findByRole('tab', { name: /^观点/ }));
  return screen.findByTestId('comment-section');
}

function loginPrompts(calls: Call[]) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === 'login_prompted');
}

describe('FR-CL-3 claim page', () => {
  it('a guest reads the claim, evidence and comments without a token', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    expect(await screen.findByRole('heading', { name: '喝咖啡会导致骨质疏松' })).toBeInTheDocument();
    // The title band of the prototype: domain and linked pages, the title, the verdict.
    expect(screen.getByTestId('claim-header')).toHaveTextContent('健康 · 关联网页 1 个 · 发起人 发起人甲');
    expect(screen.getByText('尚无定论')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: CREATOR.nickname })).toHaveAttribute(
      'href',
      `/users/${CREATOR.id}`,
    );
    expect(await screen.findByText('证据说明 1')).toBeInTheDocument();
    expect(await within(await openOpinions()).findByText('评论内容 1')).toBeInTheDocument();
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/claims')).every((c) => c.auth === null)).toBe(
      true,
    );
  });

  it('before a credibility vote: the vote buttons first, and no number or percentage anywhere', async () => {
    mockFetch(claimPage(detail({ claim: claim(1, { id: CLAIM_ID, vote_count: 987654 }) })));
    renderApp(PATH);
    const box = await screen.findByTestId('vote-panel');
    expect(within(box).getByRole('button', { name: /^可\s*信$/ })).toBeInTheDocument();
    expect(within(box).getByRole('button', { name: /不可信/ })).toBeInTheDocument();
    expect(within(box).getByRole('button', { name: /^喜\s*欢$/ })).toBeInTheDocument();
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
    await screen.findByText('证据说明 1');
    await within(await openOpinions()).findByText('评论内容 1');
    expect(screen.getByTestId('vote-hint')).toHaveTextContent('投票后显示 AI 总结和投票统计');
    expect(document.body.textContent).not.toMatch(/%|\d+\s*票|\d+\s*人/);
    // 987654 is in no fixture text, and the guest id in the header is fixed and has no digit (src/test/anon.ts).
    expect(document.body.textContent).not.toContain('987654');
  });

  it('E14 a guest who clicks a vote button gets the login prompt (trigger vote) and nothing is sent', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const box = await screen.findByTestId('vote-panel');
    fireEvent.click(within(box).getByRole('button', { name: /不可信/ }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'vote' } });
    expect(m.calls.filter((c) => c.method === 'POST' && c.path.includes('/votes'))).toHaveLength(0);
  });

  it('after a credibility vote: the two bars, each from its own counts, and the caller’s own votes', async () => {
    signedIn(claimPage(VOTED));
    renderApp(PATH);
    const cred = await screen.findByTestId('credibility-bar');
    expect(cred).toHaveTextContent('可信 62%（31 票）');
    expect(cred).toHaveTextContent('不可信 38%（19 票）');
    // 12 likes among the 50 people who voted on the claim at all (CI-C-002 (1)).
    const like = screen.getByTestId('like-bar');
    expect(like).toHaveTextContent('喜爱度 24%（12 人喜欢）');
    expect(within(like).getByLabelText('喜爱度 24%')).toBeInTheDocument();
    // The buttons stay, so the vote can be changed (FR-CL-4); the chosen ones are marked.
    const box = screen.getByTestId('vote-panel');
    expect(within(box).getByRole('button', { name: /^可\s*信$/ })).toHaveAttribute('aria-pressed', 'true');
    expect(within(box).getByRole('button', { name: /^喜\s*欢$/ })).toHaveAttribute('aria-pressed', 'true');
    // No hint once the caller voted credibility.
    expect(screen.queryByTestId('vote-hint')).toBeNull();
  });

  it('the side column as in the prototype: 你觉得它是真的吗？, 你喜欢这条说法吗？, then 投票统计 with both bars', async () => {
    signedIn(claimPage(VOTED));
    renderApp(PATH);
    const likeCol = await screen.findByTestId('like-column');
    const credCol = screen.getByTestId('credibility-column');
    const stats = await screen.findByTestId('vote-stats');
    expect(credCol).toHaveTextContent('你觉得它是真的吗？');
    expect(likeCol).toHaveTextContent('你喜欢这条说法吗？');
    expect(likeCol).toHaveTextContent('喜爱度和可信度互不影响；再点一次取消');
    expect(stats).toHaveTextContent('投票统计');
    // In this order, top to bottom.
    const order = [credCol, likeCol, stats];
    for (let i = 1; i < order.length; i++) {
      expect(
        order[i - 1]!.compareDocumentPosition(order[i]!) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    }
    // Both bars are in the statistics, none next to the buttons.
    expect(within(stats).getByTestId('credibility-bar')).toHaveTextContent('可信度 · 50 人');
    expect(within(stats).getByTestId('credibility-bar')).toHaveTextContent('可信 62%（31 票）');
    expect(within(stats).getByTestId('like-bar')).toHaveTextContent('喜爱度 24%（12 人喜欢）');
    expect(within(credCol).queryByTestId('credibility-bar')).toBeNull();
    expect(within(likeCol).queryByTestId('like-bar')).toBeNull();
    // The like section has only 喜欢 and 不喜欢 (CI-O-002); the credibility one the three levels (CI-O-003).
    expect(
      within(likeCol)
        .getAllByRole('button')
        .map((b) => b.textContent?.replace(/\s/g, '')),
    ).toEqual(['喜欢', '不喜欢']);
    expect(
      within(credCol)
        .getAllByRole('button')
        .map((b) => b.textContent?.replace(/\s/g, '')),
    ).toEqual(['可信', '部分可信', '不可信']);
  });

  it('before any vote: both columns with their buttons, and no bar in either', async () => {
    signedIn(claimPage(detail({ allowed_actions: ['vote'] })));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    const likeCol = await screen.findByTestId('like-column');
    const credCol = screen.getByTestId('credibility-column');
    expect(within(likeCol).getByRole('button', { name: /^喜\s*欢$/ })).toBeInTheDocument();
    expect(within(credCol).getByRole('button', { name: /^不可信$/ })).toBeInTheDocument();
    expect(screen.getByTestId('vote-hint')).toHaveTextContent('投票后显示 AI 总结和投票统计');
    expect(likeCol).toHaveTextContent('喜爱度和可信度互不影响');
    expect(likeCol).not.toHaveTextContent('再点一次取消');
    expect(screen.queryByTestId('vote-stats')).toBeNull();
    expect(screen.queryByTestId('like-bar')).toBeNull();
    expect(screen.queryByTestId('credibility-bar')).toBeNull();
  });

  it('the bars are independent: likes never move the credibility bar, and the other way round', () => {
    const a = credibilityPercent({
      credible_count: 31,
      not_credible_count: 19,
      like_count: 0,
      participant_count: 50,
    });
    const b = credibilityPercent({
      credible_count: 31,
      not_credible_count: 19,
      like_count: 5000,
      participant_count: 50,
    });
    expect(a).toEqual(b);
    expect(a).toEqual({ credible: 62, partly: 0, notCredible: 38, total: 50 });
    // Rounded parts always add up to 100.
    expect(
      credibilityPercent({ credible_count: 1, not_credible_count: 2, like_count: 0, participant_count: 3 }),
    ).toEqual({
      credible: 33,
      partly: 0,
      notCredible: 67,
      total: 3,
    });
    expect(
      credibilityPercent({ credible_count: 0, not_credible_count: 0, like_count: 9, participant_count: 0 })
        .total,
    ).toBe(0);
  });

  it('a like-only change leaves the credibility bar as it was', async () => {
    const before = { credible_count: 3, not_credible_count: 1, like_count: 0, participant_count: 4 };
    const after = { ...before, like_count: 3 };
    signedIn(
      claimPage(VOTED, {
        [DETAIL]: [() => json(200, { ...VOTED, stats: before }), () => json(200, { ...VOTED, stats: after })],
      }),
    );
    const view = renderApp(PATH);
    const first = (await screen.findByTestId('credibility-bar')).textContent;
    expect(screen.getByTestId('like-bar')).toHaveTextContent('喜爱度 0%（0 人喜欢）');
    view.unmount();
    renderApp(PATH); // a new QueryClient, so the claim is read again
    await waitFor(() => expect(screen.getByTestId('like-bar')).toHaveTextContent('喜爱度 75%（3 人喜欢）'));
    expect(screen.getByTestId('credibility-bar').textContent).toBe(first);
  });

  it('the creator sees the stats of their own claim without a credibility vote (CI-B-004 (7))', async () => {
    signedIn(
      claimPage(
        detail({
          creator: { id: USER.id, nickname: USER.nickname },
          stats: { credible_count: 0, not_credible_count: 0, like_count: 0, participant_count: 0 },
          my_votes: { like: false, credibility: null },
          allowed_actions: ['vote', 'comment', 'add_evidence', 'create_bounty'],
        }),
      ),
    );
    renderApp(PATH);
    expect(await screen.findByTestId('credibility-bar')).toBeInTheDocument();
    expect(screen.getByText('还没有可信度投票')).toBeInTheDocument();
    // Nobody voted, so the like bar shows no number at all (CI-C-002 (1): nothing when participant_count is 0).
    const like = screen.getByTestId('like-bar');
    expect(like).toHaveTextContent('还没有人投票');
    expect(like.textContent).not.toMatch(/%|\d/);
  });

  it('like % is like_count ÷ participant_count, rounded; none without participants; the credibility counts are not read', () => {
    const base = { credible_count: 0, not_credible_count: 0, like_count: 12, participant_count: 50 };
    expect(likePercent(base)).toBe(24);
    expect(likePercent({ ...base, like_count: 1, participant_count: 3 })).toBe(33);
    expect(likePercent({ ...base, like_count: 2, participant_count: 3 })).toBe(67);
    expect(likePercent({ ...base, like_count: 0, participant_count: 0 })).toBeNull();
    // A credibility vote by someone who already liked changes no like input: the like bar stays put.
    expect(likePercent({ ...base, credible_count: 40, not_credible_count: 9 })).toBe(24);
    // A new person's first credibility vote raises the base, so the like % falls: the owner's chosen base.
    expect(likePercent({ ...base, credible_count: 1, participant_count: 51 })).toBe(24);
    expect(likePercent({ ...base, like_count: 1, participant_count: 2 })).toBe(50);
    expect(likePercent({ ...base, like_count: 1, participant_count: 3 })).toBe(33);
    // Some but not all liked: 1..99, so the % never contradicts the count beside it.
    expect(likePercent({ ...base, like_count: 1, participant_count: 300 })).toBe(1);
    expect(likePercent({ ...base, like_count: 199, participant_count: 200 })).toBe(99);
    expect(likePercent({ ...base, like_count: 200, participant_count: 200 })).toBe(100);
    // Never above 100, even if a stale cached count were inconsistent.
    expect(likePercent({ ...base, like_count: 7, participant_count: 4 })).toBe(100);
  });

  it('with dislike_count the like bar is likes ÷ (likes + dislikes), with both numbers (CI-O-002)', async () => {
    signedIn(
      claimPage({
        ...VOTED,
        stats: {
          credible_count: 31,
          not_credible_count: 19,
          like_count: 12,
          dislike_count: 4,
          participant_count: 50,
        },
      }),
    );
    renderApp(PATH);
    const like = await screen.findByTestId('like-bar');
    // The prototype's two-part bar: the heading with the people counted, then 喜欢 and 不喜欢.
    expect(like).toHaveTextContent('喜爱度 · 16 人 · 喜欢 ÷（喜欢 + 不喜欢）');
    expect(like).toHaveTextContent('喜欢 75%（12 人）');
    expect(like).toHaveTextContent('不喜欢 25%（4 人）');
    expect(within(like).getByLabelText('喜爱度 75%')).toBeInTheDocument();
    expect(within(like).getByTestId('like-part-like')).toHaveStyle({ width: '75%' });
    expect(within(like).getByTestId('like-part-dislike')).toHaveStyle({ width: '25%' });
    // participant_count is not the base any more, and the credibility bar is unchanged.
    expect(like).not.toHaveTextContent('24%');
    expect(screen.getByTestId('credibility-bar')).toHaveTextContent('可信 62%（31 票）');
  });

  it('with dislike_count 0 and like_count 0 the like bar shows 0 % and both numbers (CI-O-002)', async () => {
    signedIn(
      claimPage({
        ...VOTED,
        stats: {
          credible_count: 1,
          not_credible_count: 0,
          like_count: 0,
          dislike_count: 0,
          participant_count: 1,
        },
      }),
    );
    renderApp(PATH);
    const like = await screen.findByTestId('like-bar');
    expect(like).toHaveTextContent('喜爱度 · 0 人');
    expect(like).toHaveTextContent('喜欢 0%（0 人）');
    expect(like).toHaveTextContent('不喜欢 0%（0 人）');
    expect(within(like).getByLabelText('喜爱度 0%')).toBeInTheDocument();
    expect(within(like).queryAllByTestId(/^like-part-/)).toHaveLength(0);
  });

  it('only dislikes: 0 %; without dislike_count the bar is the participant_count bar as before', () => {
    const base = { credible_count: 0, not_credible_count: 0, like_count: 0, participant_count: 5 };
    expect(likeShare({ ...base, dislike_count: 5 })).toEqual({ like: 0, likes: 0, dislikes: 5 });
    expect(likeShare({ ...base, like_count: 5, dislike_count: 0 })).toEqual({
      like: 100,
      likes: 5,
      dislikes: 0,
    });
    expect(likeShare({ ...base, dislike_count: 0 })).toEqual({ like: 0, likes: 0, dislikes: 0 });
    expect(likeShare({ ...base, like_count: 1, dislike_count: 2 })?.like).toBe(33);
    expect(likeShare({ ...base, like_count: 2, dislike_count: 1 })?.like).toBe(67);
    // Both present: 1..99, so the % never contradicts the two numbers.
    expect(likeShare({ ...base, like_count: 1, dislike_count: 500 })?.like).toBe(1);
    expect(likeShare({ ...base, like_count: 500, dislike_count: 1 })?.like).toBe(99);
    // The credibility counts and participant_count are not read.
    expect(
      likeShare({ ...base, like_count: 3, dislike_count: 1, credible_count: 90, participant_count: 999 })
        ?.like,
    ).toBe(75);
    // An older server: no dislike_count, no share; the page falls back to likePercent.
    expect(likeShare({ ...base, like_count: 3 })).toBeNull();
  });

  it('the caller’s own dislike is the pressed 不喜欢 button', async () => {
    signedIn(claimPage({ ...VOTED, my_votes: { like: false, dislike: true, credibility: 'credible' } }));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    const col = await screen.findByTestId('like-column');
    expect(within(col).getByRole('button', { name: /^不喜欢$/ })).toHaveAttribute('aria-pressed', 'true');
    expect(within(col).getByRole('button', { name: /^喜\s*欢$/ })).toHaveAttribute('aria-pressed', 'false');
  });

  it('no vote buttons when the server does not allow voting (banned user)', async () => {
    signedIn(claimPage(detail({ my_votes: { like: false, credibility: null }, allowed_actions: [] })));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await screen.findByText('证据说明 1');
    expect(screen.queryByTestId('vote-panel')).toBeNull();
  });

  it('evidence and comments are two separate lists with separate counts: the tabs 事实证据 and 观点', async () => {
    mockFetch(claimPage(detail()));
    renderApp(PATH);
    const ev = await screen.findByTestId('evidence-section');
    expect(screen.getByRole('tab', { name: '事实证据 2' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tab', { name: '观点 1' })).toHaveAttribute('aria-selected', 'false');
    await waitFor(() => expect(within(ev).getAllByTestId('evidence')).toHaveLength(2));
    expect(within(ev).getByText('支持')).toBeInTheDocument();
    expect(within(ev).getByText('反驳')).toBeInTheDocument();
    expect(within(ev).queryByText('评论内容 1')).toBeNull();
    const cm = await openOpinions();
    expect(screen.getByRole('tab', { name: '观点 1' })).toHaveAttribute('aria-selected', 'true');
    expect(await within(cm).findByText('评论内容 1')).toBeInTheDocument();
    expect(within(cm).getByText(/观点，不计入定论/)).toBeInTheDocument();
    expect(within(cm).queryByText('证据说明 1')).toBeNull();
  });

  it('empty lists say so', async () => {
    mockFetch(
      claimPage(detail(), {
        [EVIDENCES]: () => json(200, page([])),
        [COMMENTS]: () => json(200, page([])),
      }),
    );
    renderApp(PATH);
    expect(await screen.findByText('暂无证据')).toBeInTheDocument();
    expect(await within(await openOpinions()).findByText('还没有观点')).toBeInTheDocument();
  });

  it('user and evidence text is plain text; only http(s) sources become links, opened safely', async () => {
    const evil = '<img src=x onerror="window.__pwned=1">';
    mockFetch(
      claimPage(detail({ claim: claim(1, { id: CLAIM_ID, title: `<b>${evil}</b>` }) }), {
        [EVIDENCES]: () =>
          json(
            200,
            page([
              evidence(1, { body: evil, source_url: 'javascript:alert(1)' }),
              evidence(2, {
                source_url: 'https://example.com/r',
                materials: [
                  {
                    id: 'm1',
                    mime: 'application/pdf',
                    size_bytes: 2 * 1024 * 1024,
                    download_url: 'https://minio.test/a',
                  },
                  { id: 'm2', mime: 'image/png', size_bytes: 300, download_url: 'javascript:alert(2)' },
                ],
              }),
            ]),
          ),
        [COMMENTS]: () => json(200, page([comment(1, { body: evil })])),
      }),
    );
    renderApp(PATH);
    expect(await screen.findByRole('heading', { name: `<b>${evil}</b>` })).toBeInTheDocument();
    await waitFor(() => expect(screen.getAllByText(evil)).toHaveLength(1));
    // A javascript: source is shown as text, never as a link.
    expect(screen.getByText('javascript:alert(1)').closest('a')).toBeNull();
    const link = screen.getByRole('link', { name: 'https://example.com/r' });
    expect(link).toHaveAttribute('href', 'https://example.com/r');
    expect(link).toHaveAttribute('target', '_blank');
    expect(link.getAttribute('rel')).toContain('noopener');
    expect(link.getAttribute('rel')).toContain('noreferrer');
    expect(screen.getByRole('link', { name: 'PDF 1（2.0 MB）' })).toHaveAttribute(
      'href',
      'https://minio.test/a',
    );
    expect(screen.getByText('图片 2（1 KB）').closest('a')).toBeNull();
    // The comment, in the 观点 tab, is plain text too.
    await openOpinions();
    await waitFor(() => expect(screen.getAllByText(evil)).toHaveLength(2));
    expect(document.querySelector('img')).toBeNull();
    expect((window as { __pwned?: number }).__pwned).toBeUndefined();
  });

  it('loads more comments page by page', async () => {
    const m = mockFetch(
      claimPage(detail(), {
        [COMMENTS]: (c) => {
          const p = Number(c.query.get('page'));
          return json(200, page([comment(p)], p, p < 2));
        },
      }),
    );
    renderApp(PATH);
    const cm = await openOpinions();
    expect(await within(cm).findByText('评论内容 1')).toBeInTheDocument();
    fireEvent.click(within(cm).getByRole('button', { name: /加载更多/ }));
    expect(await within(cm).findByText('评论内容 2')).toBeInTheDocument();
    expect(within(cm).getByText('评论内容 1')).toBeInTheDocument();
    expect(within(cm).queryByRole('button', { name: /加载更多/ })).toBeNull();
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/comments`).map((c) => c.query.get('page_size'))).toEqual([
      '20',
      '20',
    ]);
  });

  it('the author of a folded claim sees it with a notice', async () => {
    signedIn(claimPage(detail({ claim: claim(1, { id: CLAIM_ID, status: 'folded' }), allowed_actions: [] })));
    renderApp(PATH);
    expect(await screen.findByTestId('folded')).toHaveTextContent('该说法已折叠');
  });

  it('a missing or folded claim (404 for anyone but its author) shows 说法不存在', async () => {
    mockFetch({ [DETAIL]: () => apiError(404, 'NOT_FOUND', '内容不存在') });
    renderApp(PATH);
    expect(await screen.findByText('说法不存在')).toBeInTheDocument();
  });

  it('a server error shows the message and a retry', async () => {
    mockFetch(
      claimPage(detail(), {
        [DETAIL]: [
          () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
          () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
          () => json(200, detail()),
        ],
      }),
    );
    renderApp(PATH);
    expect(await screen.findByText('服务暂时不可用，请稍后再试', {}, { timeout: 3000 })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByRole('heading', { name: '喝咖啡会导致骨质疏松' })).toBeInTheDocument();
  });
});

describe('FR-CL-3 three credibility levels (CI-O-003)', () => {
  const base = { like_count: 0, participant_count: 0 };

  it('each part is its count ÷ the sum of the three, in whole percentages that add up to 100', () => {
    expect(
      credibilityPercent({ ...base, credible_count: 12, partly_credible_count: 61, not_credible_count: 27 }),
    ).toEqual({ credible: 12, partly: 61, notCredible: 27, total: 100 });
    // 1 : 1 : 1 → 33.3 each; the one point left goes to the first part.
    expect(
      credibilityPercent({ ...base, credible_count: 1, partly_credible_count: 1, not_credible_count: 1 }),
    ).toEqual({ credible: 34, partly: 33, notCredible: 33, total: 3 });
    // 2 : 2 : 3 → 28.57, 28.57, 42.86: the larger remainders win the two left-over points.
    expect(
      credibilityPercent({ ...base, credible_count: 2, partly_credible_count: 2, not_credible_count: 3 }),
    ).toEqual({ credible: 29, partly: 28, notCredible: 43, total: 7 });
  });

  it('a part with votes never shows 0 %, and no part shows 100 % while another has votes', () => {
    expect(
      credibilityPercent({ ...base, credible_count: 1, partly_credible_count: 0, not_credible_count: 999 }),
    ).toEqual({ credible: 1, partly: 0, notCredible: 99, total: 1000 });
    expect(
      credibilityPercent({ ...base, credible_count: 1000, partly_credible_count: 1, not_credible_count: 1 }),
    ).toEqual({ credible: 98, partly: 1, notCredible: 1, total: 1002 });
  });

  it('0 % each when the sum is 0', () => {
    expect(
      credibilityPercent({ ...base, credible_count: 0, partly_credible_count: 0, not_credible_count: 0 }),
    ).toEqual({ credible: 0, partly: 0, notCredible: 0, total: 0 });
  });

  it('an older server without partly_credible_count: it counts as 0', () => {
    expect(credibilityPercent({ ...base, credible_count: 3, not_credible_count: 1 })).toEqual({
      credible: 75,
      partly: 0,
      notCredible: 25,
      total: 4,
    });
  });

  it('the page shows three parts with percentages and vote counts, in the order 可信, 部分可信, 不可信', async () => {
    signedIn(
      claimPage(
        detail({
          stats: {
            credible_count: 12,
            partly_credible_count: 61,
            not_credible_count: 27,
            like_count: 0,
            participant_count: 100,
          },
          my_votes: { like: false, credibility: 'partly_credible' },
          allowed_actions: ['vote'],
        }),
      ),
    );
    renderApp(PATH);
    const bar = await screen.findByTestId('credibility-bar');
    expect(bar.textContent).toContain('可信 12%（12 票）部分可信 61%（61 票）不可信 27%（27 票）');
    expect(within(bar).getByRole('img')).toHaveAttribute('aria-label', '可信 12%，部分可信 61%，不可信 27%');
    expect(within(bar).getByTestId('credibility-part-credible')).toHaveStyle({ width: '12%' });
    expect(within(bar).getByTestId('credibility-part-partly')).toHaveStyle({ width: '61%' });
    expect(within(bar).getByTestId('credibility-part-not')).toHaveStyle({ width: '27%' });
    expect(screen.queryByText('还没有可信度投票')).toBeNull();
    expect(bar).toHaveTextContent('可信度 · 100 人');
    // The caller's own vote is the pressed button; the others stay, so it can be changed.
    await screen.findByTestId('user-entry');
    const col = screen.getByTestId('credibility-column');
    expect(within(col).getByRole('button', { name: '部分可信' })).toHaveAttribute('aria-pressed', 'true');
    expect(within(col).getByRole('button', { name: /^可\s*信$/ })).toHaveAttribute('aria-pressed', 'false');
    expect(within(col).getByRole('button', { name: '不可信' })).toHaveAttribute('aria-pressed', 'false');
    expect(col).toHaveTextContent('可以改投另一项');
  });

  it('an older server: the 部分可信 part shows 0 % and 0 votes, the other two share the bar', async () => {
    signedIn(
      claimPage(
        detail({
          stats: { credible_count: 3, not_credible_count: 1, like_count: 0, participant_count: 4 },
          my_votes: { like: false, credibility: 'credible' },
          allowed_actions: ['vote'],
        }),
      ),
    );
    renderApp(PATH);
    const bar = await screen.findByTestId('credibility-bar');
    expect(bar.textContent).toContain('可信 75%（3 票）部分可信 0%（0 票）不可信 25%（1 票）');
    expect(within(bar).queryByTestId('credibility-part-partly')).toBeNull();
  });

  it('no credibility vote yet (the creator sees stats): an empty bar, 0 % each', async () => {
    signedIn(
      claimPage(
        detail({
          creator: { id: USER.id, nickname: USER.nickname },
          stats: {
            credible_count: 0,
            partly_credible_count: 0,
            not_credible_count: 0,
            like_count: 0,
            participant_count: 0,
          },
          my_votes: { like: false, credibility: null },
          allowed_actions: ['vote'],
        }),
      ),
    );
    renderApp(PATH);
    const bar = await screen.findByTestId('credibility-bar');
    expect(bar).toHaveTextContent('还没有可信度投票');
    expect(bar.textContent).toContain('可信 0%（0 票）部分可信 0%（0 票）不可信 0%（0 票）');
    expect(within(bar).queryAllByTestId(/^credibility-part-/)).toHaveLength(0);
  });
});
