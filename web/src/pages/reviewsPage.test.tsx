import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { session } from '../api/client';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../auth/session';
import { REVIEW_CRITERION, reasonError } from '../lib/reviewRules';
import { DISSENT_CONFIRM, DISSENT_UNKNOWN } from '../components/review/DissentRequest';
import { ARB_ID, arbitration } from '../test/arbitrations';
import { CLAIM_ID, claim, detail, evidence, page } from '../test/claims';
import { USER, apiError, json, mockFetch, tokenPair, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type ReviewTask = components['schemas']['ReviewTask'];

const ASSIGNED = 'GET /api/v1/reviews/assigned';
const TASK_1 = '01HZ8K3M5Q7R9T1V3X5Z7B9V01';
const TASK_2 = '01HZ8K3M5Q7R9T1V3X5Z7B9V02';
const CLAIM_2 = '01HZ8K3M5Q7R9T1V3X5Z7B9C02';
const VOTE_1 = `POST /api/v1/reviews/${TASK_1}/vote`;
const REASON = '供水公司公告只说东区两个片区停水，没有全城。';

function task(id: string, over: Partial<ReviewTask> = {}): ReviewTask {
  return {
    id,
    panel_id: `${id.slice(0, -2)}P1`,
    claim: claim(1, { id: CLAIM_ID, title: '本市本周末全城停水 48 小时', domain: 'livelihood' }),
    evidence_count: 2,
    due_at: '2026-12-30T02:00:00Z',
    panel_status: 'open',
    my_decision: null,
    can_request_arbitration: false,
    dissent_until: null,
    arbitration_id: null,
    ...over,
  };
}

const SECOND = task(TASK_2, {
  claim: claim(2, { id: CLAIM_2, title: '喝隔夜水会致癌', domain: 'health' }),
});

/** Signed in as `USER`; `assigned` answers `listAssignedReviews` (one handler per call, the last repeats). */
function signedIn(assigned: Handler | Handler[], extra: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/auth/logout': () => new Response(null, { status: 204 }),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [ASSIGNED]: assigned,
    [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () =>
      json(
        200,
        page(
          [evidence(1, { body: '供水公司公告：仅东区两个片区停水' }), evidence(2, { stance: 'refute' })],
          1,
          false,
          2,
        ),
      ),
    [`GET /api/v1/claims/${CLAIM_2}/evidences`]: () => json(200, page([], 1, false, 0)),
    ...extra,
  });
}

const open =
  (items: ReviewTask[], total: number | null = items.length) =>
  () =>
    json(200, { ...page(items, 1, false, total) });

function choose(label: string) {
  fireEvent.click(within(screen.getByTestId('review-decisions')).getByRole('button', { name: label }));
}

function typeReason(text: string) {
  fireEvent.change(screen.getByRole('textbox', { name: '评审理由' }), { target: { value: text } });
}

function submit() {
  fireEvent.click(screen.getByRole('button', { name: /提交评审/ }));
}

function deferred() {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (resolve = r));
  return { promise, resolve };
}

describe('FR-RV-1 the reviewer votes on an open task (review page, Review.dc.html)', () => {
  it('a guest gets the login prompt and no task is read', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/reviews');
    expect(await screen.findByText('这个页面需要登录后才能查看。')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(0);
  });

  it('shows the open task: deadline, title linking to the claim, panel rule, evidence, and the criterion above the three choices', async () => {
    const m = signedIn(open([task(TASK_1)]));
    renderApp('/reviews');
    const view = await screen.findByTestId('review-task');
    const [call] = m.to('GET', '/api/v1/reviews/assigned');
    expect(call!.query.get('status')).toBe('open');
    expect(call!.auth).toBe('Bearer access-2'); // gitleaks:allow

    expect(within(view).getByTestId('review-task-meta')).toHaveTextContent(
      '待评审说法 · 民生 · 请在 2026/12/30 10:00 前提交',
    );
    expect(within(view).getByRole('link', { name: '本市本周末全城停水 48 小时' })).toHaveAttribute(
      'href',
      `/claims/${CLAIM_ID}`,
    );
    expect(view).toHaveTextContent(
      '各自独立投票，评审结束前互不可见。三票投完后，有两人选同一结论（属实或不实）就形成暂定结论，否则保持「尚无定论」。',
    );

    const items = await within(view).findAllByTestId('review-evidence');
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent('支持');
    expect(items[0]).toHaveTextContent('供水公司公告：仅东区两个片区停水');
    expect(items[1]).toHaveTextContent('反驳');
    // No list-position numbers: the claim page's [n] are the AI summary's references.
    expect(items[0]!.textContent).not.toMatch(/\[\d+\]/);
    expect(within(view).queryByTestId('review-evidence-more')).toBeNull();

    const criterion = screen.getByTestId('review-criterion');
    expect(criterion).toHaveTextContent(REVIEW_CRITERION);
    const group = screen.getByTestId('review-decisions');
    // Screen readers hear the criterion with the choices.
    expect(group).toHaveAttribute('aria-describedby', criterion.id);
    // The criterion comes before the choices in reading order.
    expect(criterion.compareDocumentPosition(group) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(
      within(group)
        .getAllByRole('button')
        .map((b) => b.textContent),
    ).toEqual(['属实', '不实', '证据不足']);
    expect(screen.getByTestId('review-progress')).toHaveTextContent('你：未提交');
    expect(screen.getByTestId('review-progress')).toHaveTextContent('其他两位评审员：评审结束前对你不可见');
  });

  it('nothing open: says so', async () => {
    signedIn(open([]));
    renderApp('/reviews');
    expect(await screen.findByText('现在没有待你投票的评审。')).toBeInTheDocument();
    expect(screen.queryByTestId('review-task')).toBeNull();
  });

  it('no choice or a short reason: the page says why and sends nothing', async () => {
    const m = signedIn(open([task(TASK_1)]));
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    typeReason(REASON);
    submit();
    expect(await screen.findByText('请选择结论')).toBeInTheDocument();
    expect(screen.getByTestId('review-decisions')).toHaveAttribute('aria-invalid', 'true');
    choose('不实');
    expect(screen.queryByText('请选择结论')).toBeNull();
    typeReason('   太短了   ');
    submit();
    expect(await screen.findByText('评审理由须为 10 到 500 个字')).toBeInTheDocument();
    typeReason('   ');
    submit();
    expect(await screen.findByText('请写明评审理由')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/reviews/${TASK_1}/vote`)).toHaveLength(0);
  });

  it('the reason is counted in characters after trimming, as the server counts', () => {
    expect(reasonError('😀'.repeat(10))).toBeNull();
    expect(reasonError('😀'.repeat(9))).toBe('评审理由须为 10 到 500 个字');
    expect(reasonError(` ${'字'.repeat(500)} `)).toBeNull();
    expect(reasonError('字'.repeat(501))).toBe('评审理由须为 10 到 500 个字');
  });

  it('a vote sends the choice and the trimmed reason with an Idempotency-Key, says what was submitted, and reads the tasks again', async () => {
    const m = signedIn([open([task(TASK_1), SECOND]), open([SECOND])], {
      [VOTE_1]: () => json(200, { ok: true }),
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('不实');
    expect(screen.getByTestId('review-progress')).toHaveTextContent('你：已选择，未提交');
    typeReason(`  ${REASON}\n`);
    expect(screen.getByTestId('review-reason-count')).toHaveTextContent(
      `${Array.from(REASON).length} / 500 字，至少 10 字`,
    );
    submit();

    const voted = await screen.findByTestId('review-voted');
    expect(voted).toHaveTextContent('已提交评审：本市本周末全城停水 48 小时，你的结论：不实');
    expect(voted).toHaveTextContent('结果和三位评审员的署名理由会公开在说法页的「评审记录」里');
    const [call] = m.to('POST', `/api/v1/reviews/${TASK_1}/vote`);
    expect(call!.body).toEqual({ decision: 'refuted', reason: REASON });
    expect(call!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(call!.auth).toBe('Bearer access-2'); // gitleaks:allow
    // The task left the open list: the next one is shown, with an empty form.
    await waitFor(() => expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(2));
    expect(await screen.findByRole('link', { name: '喝隔夜水会致癌' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '评审理由' })).toHaveValue('');
    expect(
      within(screen.getByTestId('review-decisions')).queryAllByRole('button', { pressed: true }),
    ).toHaveLength(0);
  });

  it('a second click while the vote is in flight sends nothing', async () => {
    const d = deferred();
    const m = signedIn(open([task(TASK_1)]), { [VOTE_1]: () => d.promise });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    submit();
    await waitFor(() => expect(m.to('POST', `/api/v1/reviews/${TASK_1}/vote`)).toHaveLength(1));
    await act(async () => d.resolve(json(200, { ok: true })));
    await screen.findByTestId('review-voted');
    expect(m.to('POST', `/api/v1/reviews/${TASK_1}/vote`)).toHaveLength(1);
  });

  it('replay: after a 5xx or a network error the retry reuses the key', async () => {
    const m = signedIn(open([task(TASK_1)]), {
      [VOTE_1]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
        () => Promise.reject(new TypeError('Failed to fetch')),
        () => json(200, { ok: true }),
      ],
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('证据不足');
    typeReason(REASON);
    submit();
    expect(await screen.findByTestId('review-error')).toHaveTextContent(
      '服务暂时不可用，请稍后再试。结果未知，请再次提交确认（同一评审任务只记一票）',
    );
    submit();
    expect(await screen.findByText(/网络连接失败.*结果未知/)).toBeInTheDocument();
    submit();
    await screen.findByTestId('review-voted');
    const keys = m
      .to('POST', `/api/v1/reviews/${TASK_1}/vote`)
      .map((c: Call) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(3);
    expect(new Set(keys).size).toBe(1);
  });

  it('409 (voted already, the panel closed, or the task was handed on): the task leaves the list on the re-read, and the reason stays on the page', async () => {
    const m = signedIn([open([task(TASK_1), SECOND]), open([SECOND])], {
      [VOTE_1]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '评审已结束或你已投过票'),
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    await waitFor(() => expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(2));
    expect(await screen.findByRole('link', { name: '喝隔夜水会致癌' })).toBeInTheDocument();
    const refused = screen.getByTestId('review-refused');
    expect(refused).toHaveTextContent('评审没有提交：本市本周末全城停水 48 小时');
    expect(refused).toHaveTextContent('评审已结束或你已投过票');
    expect(screen.queryByTestId('review-voted')).toBeNull();
  });

  it('403 and 404 keep the reason on the page when the re-read list is empty; a new intent after a refusal gets a new key', async () => {
    const m = signedIn([open([task(TASK_1)]), open([task(TASK_1)]), open([])], {
      [VOTE_1]: [
        () => apiError(403, 'FORBIDDEN', '这不是你的评审任务'),
        () => apiError(404, 'NOT_FOUND', '内容不存在'),
      ],
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    expect(await screen.findByTestId('review-refused')).toHaveTextContent('这不是你的评审任务');
    await waitFor(() => expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(2));
    submit();
    await waitFor(() => expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(3));
    expect(await screen.findByText('现在没有待你投票的评审。')).toBeInTheDocument();
    expect(screen.getByTestId('review-refused')).toHaveTextContent('内容不存在');
    const keys = m.to('POST', `/api/v1/reviews/${TASK_1}/vote`).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).not.toBe(keys[1]);
  });

  it('switching to another task and back keeps the draft and, after an unknown result, the key', async () => {
    const m = signedIn(open([task(TASK_1), SECOND]), {
      [VOTE_1]: [() => Promise.reject(new TypeError('Failed to fetch')), () => json(200, { ok: true })],
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('不实');
    typeReason(REASON);
    submit();
    expect(await screen.findByText(/网络连接失败.*结果未知/)).toBeInTheDocument();
    fireEvent.click(screen.getAllByTestId('review-task-pick')[1]!);
    expect(await screen.findByRole('link', { name: '喝隔夜水会致癌' })).toBeInTheDocument();
    fireEvent.click(screen.getAllByTestId('review-task-pick')[0]!);
    expect(await screen.findByRole('link', { name: '本市本周末全城停水 48 小时' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '评审理由' })).toHaveValue(REASON);
    expect(
      within(screen.getByTestId('review-decisions')).getByRole('button', { name: '不实' }),
    ).toHaveAttribute('aria-pressed', 'true');
    submit();
    await screen.findByTestId('review-voted');
    const keys = m.to('POST', `/api/v1/reviews/${TASK_1}/vote`).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBe(keys[1]);
  });

  it('a field error from the server is shown under its field', async () => {
    signedIn(open([task(TASK_1)]), {
      [VOTE_1]: () =>
        apiError(400, 'VALIDATION_FAILED', '评审理由含有不支持的字符', {
          details: { fields: [{ field: 'reason', rule: 'text', message: '评审理由含有不支持的字符' }] },
        }),
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    expect(await screen.findByText('评审理由含有不支持的字符')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '评审理由' })).toHaveAttribute('aria-invalid', 'true');
    expect(screen.queryByTestId('review-error')).toBeNull();
  });

  it('an answer that arrives after a sign-out is dropped', async () => {
    const d = deferred();
    const m = signedIn(open([task(TASK_1)]), { [VOTE_1]: () => d.promise });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    await waitFor(() => expect(m.to('POST', `/api/v1/reviews/${TASK_1}/vote`)).toHaveLength(1));
    await act(() => session.logout());
    expect(await screen.findByText('这个页面需要登录后才能查看。')).toBeInTheDocument();
    const reads = m.to('GET', '/api/v1/reviews/assigned').length;
    await act(async () => d.resolve(json(200, { ok: true })));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByTestId('review-voted')).toBeNull();
    expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(reads);
  });

  it('an answer that arrives after an account switch in another tab is dropped (the page stays mounted)', async () => {
    const d = deferred();
    const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    const m = signedIn(open([task(TASK_1)]), {
      'POST /api/v1/auth/refresh': [() => json(200, tokenPair(2)), () => json(200, tokenPair(3, OTHER))],
      [VOTE_1]: () => d.promise,
    });
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    choose('属实');
    typeReason(REASON);
    submit();
    await waitFor(() => expect(m.to('POST', `/api/v1/reviews/${TASK_1}/vote`)).toHaveLength(1));
    // Another tab signs in as someone else.
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('小红')).toBeInTheDocument();
    await act(() => new Promise((r) => setTimeout(r, 50)));
    const reads = m.to('GET', '/api/v1/reviews/assigned').length;
    await act(async () => d.resolve(json(200, { ok: true })));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByTestId('review-voted')).toBeNull();
    // The dropped answer does not touch the new user's lists either.
    expect(m.to('GET', '/api/v1/reviews/assigned')).toHaveLength(reads);
  });

  it('several open tasks: each is a button, the pick is kept in the address, and a form never carries into another task', async () => {
    signedIn(open([task(TASK_1), SECOND]));
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    const picks = screen.getAllByTestId('review-task-pick');
    expect(picks.map((p) => p.textContent)).toEqual(['本市本周末全城停水 48 小时', '喝隔夜水会致癌']);
    expect(picks[0]).toHaveAttribute('aria-pressed', 'true');
    typeReason(REASON);
    fireEvent.click(picks[1]!);
    expect(screen.getByTestId('location')).toHaveTextContent(`/reviews?task=${TASK_2}`);
    expect(await screen.findByRole('link', { name: '喝隔夜水会致癌' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '评审理由' })).toHaveValue('');
    expect(await screen.findByText('还没有证据。')).toBeInTheDocument();
  });

  it('a folded evidence item shows only that it is folded; more than 50 items link to the claim page', async () => {
    signedIn(open([task(TASK_1)]), {
      [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: (c: Call) => {
        expect(c.query.get('page_size')).toBe('50');
        return json(
          200,
          page([evidence(1, { status: 'folded', body: '不该显示的正文' }), evidence(2)], 1, true, 51),
        );
      },
    });
    renderApp('/reviews');
    const items = await screen.findAllByTestId('review-evidence');
    expect(items[0]).toHaveTextContent('该证据已折叠');
    expect(screen.queryByText('不该显示的正文')).toBeNull();
    expect(screen.getByTestId('review-evidence-more')).toHaveAttribute('href', `/claims/${CLAIM_ID}`);
  });

  it('paging: 下一页 reads page 2; an empty later page keeps 上一页 so the reader can go back', async () => {
    const m = signedIn((c: Call) =>
      c.query.get('page') === '2'
        ? json(200, page([], 2, false, 20))
        : json(200, page([task(TASK_1)], 1, true, 21)),
    );
    renderApp('/reviews');
    await screen.findByTestId('review-task');
    fireEvent.click(screen.getByRole('button', { name: /下一页/ }));
    expect(await screen.findByText('这一页没有待评审的说法了。')).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent('/reviews?page=2');
    expect(m.to('GET', '/api/v1/reviews/assigned').at(-1)!.query.get('page')).toBe('2');
    fireEvent.click(screen.getByRole('button', { name: /上一页/ }));
    expect(await screen.findByTestId('review-task')).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent(/^\/reviews$/);
  });

  it('the count on the 待评审 tab is the server total', async () => {
    signedIn(open([task(TASK_1)], 3));
    renderApp('/reviews');
    expect(await screen.findByText('待评审（3）')).toBeInTheDocument();
  });
});

describe('FR-RV-2 my closed reviews link to the signed reasons on the claim page', () => {
  it('最近结束 reads status=closed and shows my decision, the claim state and the link', async () => {
    const closed = task(TASK_1, {
      panel_status: 'closed',
      my_decision: 'refuted',
      due_at: null,
      claim: claim(1, {
        id: CLAIM_ID,
        title: '本市本周末全城停水 48 小时',
        domain: 'livelihood',
        verdict_state: 'provisional',
        verdict: 'refuted',
      }),
    });
    const m = signedIn((c: Call) => (c.query.get('status') === 'closed' ? open([closed])() : open([])()));
    renderApp('/reviews');
    await screen.findByText('现在没有待你投票的评审。');
    fireEvent.click(screen.getByText('最近结束'));
    const row = await screen.findByTestId('review-closed');
    expect(screen.getByTestId('location')).toHaveTextContent('/reviews?tab=closed');
    expect(m.to('GET', '/api/v1/reviews/assigned').at(-1)!.query.get('status')).toBe('closed');
    expect(row).toHaveTextContent('你的结论：不实 · 说法现在：暂定：不实');
    expect(row).toHaveTextContent('全部理由已公开在说法页的「评审记录」里');
    expect(within(row).getByRole('link')).toHaveAttribute('href', `/claims/${CLAIM_ID}`);
  });

  it('最近结束 without my decision reads 未投票', async () => {
    signedIn(open([task(TASK_1, { panel_status: 'closed', my_decision: null, due_at: null })]));
    renderApp('/reviews?tab=closed');
    expect(await screen.findByTestId('review-closed')).toHaveTextContent('你的结论：未投票');
  });

  it('最近结束 with nothing: says so', async () => {
    signedIn(open([]));
    renderApp('/reviews?tab=closed');
    expect(await screen.findByText('最近 7 天没有结束的评审。')).toBeInTheDocument();
  });

  it('the user menu leads to 我的评审', async () => {
    signedIn(open([]));
    renderApp('/');
    fireEvent.mouseEnter(await screen.findByTestId('user-entry'));
    fireEvent.click(await screen.findByText('我的评审'));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/reviews'));
  });
});

describe('FR-RV-8 the lone reviewer of a 2:1 panel requests a dissent arbitration (最近结束)', () => {
  const REQUEST = `POST /api/v1/claims/${CLAIM_ID}/review-arbitration`;
  const REQUEST_PATH = `/api/v1/claims/${CLAIM_ID}/review-arbitration`;
  const CASE = `GET /api/v1/arbitrations/${ARB_ID}`;
  const E63 = () => apiError(409, 'DISSENT_WINDOW_CLOSED', '已过申请期或无申请资格');
  const dissent = (over: Partial<ReviewTask> = {}) =>
    task(TASK_1, {
      panel_status: 'closed',
      my_decision: 'refuted',
      due_at: null,
      can_request_arbitration: true,
      dissent_until: '2026-12-28T02:00:00Z',
      claim: claim(1, {
        id: CLAIM_ID,
        title: '本市本周末全城停水 48 小时',
        domain: 'livelihood',
        verdict_state: 'provisional',
        verdict: 'supported',
      }),
      ...over,
    });
  const reviewCase = arbitration({
    kind: 'review',
    bounty_id: null,
    claim_id: CLAIM_ID,
    my_role: 'dissenter',
    compensation_hold: 0,
    dissent_decision: 'refuted',
    allowed_actions: ['statement'],
  });
  const caseHandlers = {
    [CASE]: () => json(200, reviewCase),
    [`GET /api/v1/claims/${CLAIM_ID}`]: () => json(200, detail()),
  };

  async function press() {
    const row = await screen.findByTestId('review-closed');
    fireEvent.click(within(row).getByRole('button', { name: '申请异议仲裁' }));
    fireEvent.click(await screen.findByRole('button', { name: '确定申请' }));
  }

  it('shows the deadline; confirming sends one request with a key and opens the new case', async () => {
    const m = signedIn(open([dissent()]), { [REQUEST]: () => json(201, reviewCase), ...caseHandlers });
    renderApp('/reviews?tab=closed');
    const row = await screen.findByTestId('review-closed');
    expect(within(row).getByTestId('dissent-request')).toHaveTextContent(
      '这次评审是 2:1，你是唯一持不同结论的评审员，可以在 2026/12/28 10:00 前申请异议仲裁。',
    );
    fireEvent.click(within(row).getByRole('button', { name: '申请异议仲裁' }));
    expect(await screen.findByText(DISSENT_CONFIRM)).toBeInTheDocument();
    expect(m.to('POST', REQUEST_PATH)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: '确定申请' }));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const calls = m.to('POST', REQUEST_PATH);
    expect(calls).toHaveLength(1);
    expect(calls[0]!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('再想想 sends nothing', async () => {
    const m = signedIn(open([dissent()]));
    renderApp('/reviews?tab=closed');
    const row = await screen.findByTestId('review-closed');
    fireEvent.click(within(row).getByRole('button', { name: '申请异议仲裁' }));
    fireEvent.click(await screen.findByRole('button', { name: '再想想' }));
    expect(m.to('POST', REQUEST_PATH)).toHaveLength(0);
  });

  it('no button without can_request_arbitration (the majority, a 3:0 panel, an insufficient third vote)', async () => {
    signedIn(open([dissent({ can_request_arbitration: false, dissent_until: null })]));
    renderApp('/reviews?tab=closed');
    const row = await screen.findByTestId('review-closed');
    expect(within(row).queryByTestId('dissent-request')).toBeNull();
    expect(within(row).queryByTestId('review-arbitration-link')).toBeNull();
  });

  it('a requested case: the row links to it and offers no second request', async () => {
    signedIn(open([dissent({ arbitration_id: ARB_ID })]));
    renderApp('/reviews?tab=closed');
    const row = await screen.findByTestId('review-closed');
    expect(within(row).getByTestId('review-arbitration-link')).toHaveAttribute(
      'href',
      `/arbitrations/${ARB_ID}`,
    );
    expect(within(row).queryByRole('button', { name: '申请异议仲裁' })).toBeNull();
  });

  it('E63: the list is read again, the button goes away and the server message stays', async () => {
    const m = signedIn([open([dissent()]), open([dissent({ can_request_arbitration: false })])], {
      [REQUEST]: E63,
    });
    renderApp('/reviews?tab=closed');
    await press();
    await waitFor(() => expect(m.to('GET', '/api/v1/reviews/assigned').length).toBeGreaterThan(1));
    await waitFor(() => expect(screen.queryByRole('button', { name: '申请异议仲裁' })).toBeNull());
    expect(screen.getByTestId('dissent-error')).toHaveTextContent('已过申请期或无申请资格');
    expect(screen.queryByText(/唯一持不同结论/)).toBeNull();
    expect(screen.getByTestId('location')).toHaveTextContent('/reviews?tab=closed');
  });

  it('E63: while the button is still offered the refusal stays next to it', async () => {
    signedIn(open([dissent()]), { [REQUEST]: E63 });
    renderApp('/reviews?tab=closed');
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent('已过申请期或无申请资格');
  });

  it('E63 ARBITRATION_ALREADY_REQUESTED: the re-read row links to the existing case', async () => {
    signedIn(
      [open([dissent()]), open([dissent({ can_request_arbitration: false, arbitration_id: ARB_ID })])],
      {
        [REQUEST]: () => apiError(409, 'ARBITRATION_ALREADY_REQUESTED', '已申请'),
      },
    );
    renderApp('/reviews?tab=closed');
    await press();
    expect(await screen.findByTestId('review-arbitration-link')).toHaveAttribute(
      'href',
      `/arbitrations/${ARB_ID}`,
    );
  });

  it('a 5xx keeps the key for the retry; a 4xx ends the intent and the next press gets a new key', async () => {
    const m = signedIn(open([dissent()]), {
      [REQUEST]: [
        () => apiError(500, 'INTERNAL', '服务器出错了'),
        () => apiError(403, 'FORBIDDEN', '没有权限'),
        () => json(201, reviewCase),
      ],
      ...caseHandlers,
    });
    renderApp('/reviews?tab=closed');
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent(DISSENT_UNKNOWN);
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent('没有权限');
    await press();
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const keys = m.to('POST', REQUEST_PATH).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(3);
    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[1]);
  });

  it('two confirms in the same tick (before busy is drawn) send one request', async () => {
    const d = deferred();
    const m = signedIn(open([dissent()]), { [REQUEST]: () => d.promise });
    renderApp('/reviews?tab=closed');
    const row = await screen.findByTestId('review-closed');
    fireEvent.click(within(row).getByRole('button', { name: '申请异议仲裁' }));
    const ok = await screen.findByRole('button', { name: '确定申请' });
    act(() => {
      ok.click();
      ok.click();
    });
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(m.to('POST', REQUEST_PATH)).toHaveLength(1);
    await act(async () => d.resolve(E63()));
  });

  it('a network error keeps the key: pressing again resends the same key', async () => {
    let n = 0;
    const m = signedIn(open([dissent()]), {
      [REQUEST]: () => (n++ === 0 ? Promise.reject(new TypeError('Failed to fetch')) : json(201, reviewCase)),
      ...caseHandlers,
    });
    renderApp('/reviews?tab=closed');
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent(DISSENT_UNKNOWN);
    await press();
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const keys = m.to('POST', REQUEST_PATH).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it('REQUEST_IN_PROGRESS keeps the key: pressing again resends the same key', async () => {
    const m = signedIn(open([dissent()]), {
      [REQUEST]: [
        () => apiError(409, 'REQUEST_IN_PROGRESS', '请求正在处理，请稍候'),
        () => json(201, reviewCase),
      ],
      ...caseHandlers,
    });
    renderApp('/reviews?tab=closed');
    await press();
    expect(await screen.findByTestId('dissent-error')).toHaveTextContent(DISSENT_UNKNOWN);
    await press();
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/arbitrations/${ARB_ID}`));
    const keys = m.to('POST', REQUEST_PATH).map((c) => c.headers.get('Idempotency-Key'));
    expect(keys[1]).toBe(keys[0]);
  });

  it('a success that arrives after the reader went to another page does not pull them to the case', async () => {
    const d = deferred();
    const m = signedIn(open([dissent()]), { [REQUEST]: () => d.promise, ...caseHandlers });
    renderApp('/reviews?tab=closed');
    await press();
    await waitFor(() => expect(m.to('POST', REQUEST_PATH)).toHaveLength(1));
    fireEvent.click(screen.getByText('待评审'));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(/^\/reviews$/));
    await act(async () => d.resolve(json(201, reviewCase)));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.getByTestId('location')).toHaveTextContent(/^\/reviews$/);
  });

  it('an answer that arrives after an account switch in another tab is dropped', async () => {
    const d = deferred();
    const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    const m = signedIn(open([dissent()]), {
      'POST /api/v1/auth/refresh': [() => json(200, tokenPair(2)), () => json(200, tokenPair(3, OTHER))],
      [REQUEST]: () => d.promise,
    });
    renderApp('/reviews?tab=closed');
    await press();
    await waitFor(() => expect(m.to('POST', REQUEST_PATH)).toHaveLength(1));
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('小红')).toBeInTheDocument();
    await act(async () => d.resolve(json(201, reviewCase)));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByTestId('dissent-error')).toBeNull();
    expect(screen.getByTestId('location')).toHaveTextContent('/reviews?tab=closed');
  });

  it('a refusal that arrives after a sign-out is not shown', async () => {
    const d = deferred();
    const m = signedIn(open([dissent()]), { [REQUEST]: () => d.promise });
    renderApp('/reviews?tab=closed');
    await press();
    await waitFor(() => expect(m.to('POST', REQUEST_PATH)).toHaveLength(1));
    await act(async () => session.logout());
    await act(async () => d.resolve(E63()));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByTestId('dissent-error')).toBeNull();
    expect(screen.queryByText('已过申请期或无申请资格')).toBeNull();
  });
});
