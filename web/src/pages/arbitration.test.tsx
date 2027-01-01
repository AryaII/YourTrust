import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { focusManager } from '@tanstack/react-query';
import { MemoryRouter, useNavigate } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppRoutes, Providers } from '../App';
import { session } from '../api/client';
import { routerFuture } from '../routes';
import { SESSION_USER_KEY } from '../auth/session';
import { rememberSession } from '../test/users';
import { ARB_ID, MEMBERS, arbitration, member } from '../test/arbitrations';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { CLAIM_ID, detail } from '../test/claims';
import { USER, apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const GET = `GET /api/v1/arbitrations/${ARB_ID}`;
const STATEMENT = `POST /api/v1/arbitrations/${ARB_ID}/statement`;
const MEDIATION = `POST /api/v1/arbitrations/${ARB_ID}/mediation`;
const VOTE = `POST /api/v1/arbitrations/${ARB_ID}/vote`;
const RECUSE = `POST /api/v1/arbitrations/${ARB_ID}/recuse`;
const STATEMENT_TEXT = '我提交了供水公司公告截图，写明了东区两个片区。';
const REASON = '公告截图写明了范围和时间，满足验收标准。';

function signedIn(view: Handler | Handler[], extra: Record<string, Handler | Handler[]> = {}) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/auth/logout': () => new Response(null, { status: 204 }),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [`GET /api/v1/bounties/${BOUNTY_ID}`]: () =>
      json(
        200,
        bountyDetail(
          bounty(1, {
            id: BOUNTY_ID,
            claim: { id: CLAIM_ID, title: '停水的具体范围和时间是什么？', domain: 'livelihood' },
          }),
        ),
      ),
    [`GET /api/v1/claims/${CLAIM_ID}`]: () => json(200, detail()),
    [GET]: view,
    ...extra,
  });
}

const view =
  (over: Parameters<typeof arbitration>[0] = {}) =>
  () =>
    json(200, arbitration(over));

async function page() {
  renderApp(`/arbitrations/${ARB_ID}`);
  return screen.findByTestId('arb-meta');
}

function type(label: string, text: string) {
  fireEvent.change(screen.getByRole('textbox', { name: label }), { target: { value: text } });
}

/** The browser's Back button inside the test router. */
function Back() {
  const navigate = useNavigate();
  return <button type="button" data-testid="back" hidden onClick={() => navigate(-1)} />;
}

function deferred() {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (resolve = r));
  return { promise, resolve };
}

describe('FR-AR-4 statements (陈述)', () => {
  it('a guest gets the login prompt and the case is not read', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp(`/arbitrations/${ARB_ID}`);
    expect(await screen.findByText('这个页面需要登录后才能查看。')).toBeInTheDocument();
    expect(m.to('GET', `/api/v1/arbitrations/${ARB_ID}`)).toHaveLength(0);
  });

  it('the taker sees kind, role, hold, the bounty title as a link, the rules, the step and the E7 deadline', async () => {
    signedIn(view({ allowed_actions: ['statement'] }));
    expect(await page()).toHaveTextContent(
      '悬赏仲裁 · 你的身份：接单人 · 补偿金 40 积分（发布悬赏时已冻结）',
    );
    expect(await screen.findByRole('link', { name: '停水的具体范围和时间是什么？' })).toHaveAttribute(
      'href',
      `/bounties/${BOUNTY_ID}`,
    );
    expect(screen.getByTestId('arb-rules')).toHaveTextContent('调解最多 3 次');
    expect(screen.getByTestId('arb-deadline')).toHaveTextContent(
      '当前：双方陈述 · 截止 2026/12/26 10:00（到期没提交陈述的一方视为败诉，自动结案，不再调解）',
    );
    expect(
      within(screen.getByTestId('arb-statement-applicant')).getByText('你还没有提交陈述'),
    ).toBeInTheDocument();
    expect(
      within(screen.getByTestId('arb-statement-respondent')).getByText('陈述期结束后可见'),
    ).toBeInTheDocument();
  });

  it('submits the statement with an Idempotency-Key; the answer replaces the case', async () => {
    const m = signedIn(view({ allowed_actions: ['statement'] }), {
      [STATEMENT]: () => json(200, arbitration({ applicant_statement: STATEMENT_TEXT, allowed_actions: [] })),
    });
    await page();
    type('我的陈述', `  ${STATEMENT_TEXT}  `);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    expect(
      await within(screen.getByTestId('arb-statement-applicant')).findByText(STATEMENT_TEXT),
    ).toBeInTheDocument();
    const [call] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`);
    expect(call!.body).toEqual({ text: STATEMENT_TEXT });
    expect(call!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(screen.queryByTestId('arb-statement-form')).toBeNull();
  });

  it('a statement under 10 characters is refused on the page and nothing is sent', async () => {
    const m = signedIn(view({ allowed_actions: ['statement'] }));
    await page();
    type('我的陈述', '太短了');
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    expect(await screen.findByText('陈述须为 10 到 2000 个字')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`)).toHaveLength(0);
  });

  it('a 5xx keeps the key: the retry replays the first intent', async () => {
    const m = signedIn(view({ allowed_actions: ['statement'] }), {
      [STATEMENT]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
        () => json(200, arbitration({ applicant_statement: STATEMENT_TEXT })),
      ],
    });
    await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('服务暂时不可用。结果未知，请再次提交确认');
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    await waitFor(() => expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`)).toHaveLength(2));
    const [a, b] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`);
    expect(b!.headers.get('Idempotency-Key')).toBe(a!.headers.get('Idempotency-Key'));
  });

  it('CI-C-020 a re-read after a 409 that fails keeps the case with the bar above it', async () => {
    const fail = () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用');
    signedIn([view({ allowed_actions: ['statement'] }), fail], {
      [STATEMENT]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '陈述期已结束'),
    });
    const meta = await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    const bar = await screen.findByTestId('refetch-error', {}, { timeout: 4000 });
    expect(bar).toHaveTextContent('服务暂时不可用');
    expect(bar.compareDocumentPosition(meta) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByTestId('arb-meta')).toBeInTheDocument();
  });

  it('CI-C-020 a re-read after a 409 that answers 404 replaces the case', async () => {
    signedIn([view({ allowed_actions: ['statement'] }), () => apiError(404, 'NOT_FOUND', '内容不存在')], {
      [STATEMENT]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '陈述期已结束'),
    });
    await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    expect(await screen.findByTestId('query-error')).toHaveTextContent('内容不存在');
    expect(screen.queryByTestId('arb-meta')).toBeNull();
    expect(screen.queryByTestId('refetch-error')).toBeNull();
  });

  it('a 409 (the deadline passed) shows the server message and reads the case again', async () => {
    const m = signedIn(
      [
        view({ allowed_actions: ['statement'] }),
        view({ status: 'closed', outcome: 'poster', closed_by: 'default', applicant_defaulted: true }),
      ],
      {
        [STATEMENT]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '陈述期已结束'),
      },
    );
    await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    expect(await screen.findByTestId('arb-result')).toHaveTextContent(
      '接单人没有在期限内提交陈述，视为败诉。赏金退还发起人',
    );
    expect(m.to('GET', `/api/v1/arbitrations/${ARB_ID}`).length).toBeGreaterThanOrEqual(2);
  });

  it('E7 the poster defaulted: the taker wins, the compensation is paid from the hold', async () => {
    signedIn(
      view({
        status: 'closed',
        due_at: null,
        outcome: 'taker',
        closed_by: 'default',
        respondent_defaulted: true,
        applicant_statement: STATEMENT_TEXT,
        compensation: 40,
      }),
    );
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '发起人没有在期限内提交陈述，视为败诉。赏金结算给接单人。从冻结的订单费 20% 中支付补偿 40 积分',
    );
    expect(
      within(screen.getByTestId('arb-statement-respondent')).getByText('没有在期限内提交，视为败诉'),
    ).toBeInTheDocument();
    expect(screen.queryByTestId('arb-deadline')).toBeNull();
  });

  it('E7 both defaulted: decided against the taker', async () => {
    signedIn(
      view({
        status: 'closed',
        outcome: 'poster',
        closed_by: 'default',
        applicant_defaulted: true,
        respondent_defaulted: true,
      }),
    );
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '双方都没有在期限内提交陈述，按接单人败诉处理。',
    );
  });
});

describe('FR-AR-3 mediation (调解)', () => {
  const mediating = (over: Parameters<typeof arbitration>[0] = {}) =>
    view({
      status: 'mediating',
      round: 2,
      rounds: [
        {
          n: 1,
          ratio: 70,
          my_response: 'reject',
          other_response: 'reject',
          deadline: '2026-12-25T02:00:00Z',
        },
        { n: 2, ratio: 60, my_response: null, other_response: 'reject', deadline: '2026-12-27T02:00:00Z' },
      ],
      applicant_statement: STATEMENT_TEXT,
      respondent_statement: '没有写明具体时间段。',
      allowed_actions: ['mediation_accept', 'mediation_reject'],
      ...over,
    });

  it('E8 shows the current round, its ratio, both answers and the deemed-acceptance deadline', async () => {
    signedIn(mediating());
    await page();
    const box = screen.getByTestId('arb-mediation');
    expect(box).toHaveTextContent('第 2 / 3 次调解方案（系统提议）');
    expect(box).toHaveTextContent('接单人分得赏金的 60%，发起人取回 40%');
    expect(box).toHaveTextContent('你：未回应 · 对方：已拒绝');
    expect(screen.getByTestId('arb-deadline')).toHaveTextContent('到期没有回应视为接受本次调解方案');
    expect(
      within(screen.getByTestId('arb-statement-respondent')).getByText('没有写明具体时间段。'),
    ).toBeInTheDocument();
  });

  it('accept sends response accept with a key; a mediated close shows the round and ratio', async () => {
    const m = signedIn(mediating(), {
      [MEDIATION]: () =>
        json(
          200,
          arbitration({
            status: 'closed',
            round: 2,
            rounds: [
              {
                n: 2,
                ratio: 60,
                my_response: 'accept',
                other_response: 'reject',
                deadline: '2026-12-27T02:00:00Z',
              },
            ],
            outcome: 'mediated',
            closed_by: 'mediation',
          }),
        ),
    });
    await page();
    fireEvent.click(screen.getByRole('button', { name: '接受调解' }));
    expect(await screen.findByTestId('arb-result')).toHaveTextContent(
      '按第 2 次调解方案结案：接单人分得赏金的 60%，发起人取回 40%。双方信誉不受影响，不收补偿',
    );
    const [call] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`);
    expect(call!.body).toEqual({ response: 'accept' });
    expect(call!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(screen.queryByTestId('arb-mediation')).toBeNull();
  });

  it('reject sends response reject; while it is in flight a second click sends nothing', async () => {
    const d = deferred();
    const m = signedIn(mediating(), { [MEDIATION]: () => d.promise });
    await page();
    fireEvent.click(screen.getByRole('button', { name: /拒绝，继续仲裁/ }));
    await waitFor(() => expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /拒绝，继续仲裁/ }));
    fireEvent.click(screen.getByRole('button', { name: /接受调解/ }));
    await act(async () =>
      d.resolve(
        json(
          200,
          arbitration({
            status: 'mediating',
            round: 3,
            rounds: [
              { n: 3, ratio: 50, my_response: null, other_response: null, deadline: '2026-12-29T02:00:00Z' },
            ],
            allowed_actions: ['mediation_accept', 'mediation_reject'],
          }),
        ),
      ),
    );
    expect(await screen.findByText('第 3 / 3 次调解方案（系统提议）')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`)).toHaveLength(1);
    expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`)[0]!.body).toEqual({ response: 'reject' });
  });

  it('a 5xx in round 2 keeps the key for round 2 only: the same answer in round 3 gets a new key', async () => {
    const round3 = arbitration({
      status: 'mediating',
      round: 3,
      rounds: [
        { n: 3, ratio: 50, my_response: null, other_response: null, deadline: '2026-12-29T02:00:00Z' },
      ],
      allowed_actions: ['mediation_accept', 'mediation_reject'],
    });
    const m = signedIn([mediating(), () => json(200, round3)], {
      [MEDIATION]: [() => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'), () => json(200, round3)],
    });
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ['Date'] });
    try {
      await page();
      fireEvent.click(screen.getByRole('button', { name: /拒绝，继续仲裁/ }));
      expect(await screen.findByRole('alert')).toHaveTextContent('结果未知');
      // The other side rejected too: the case is read again (stale after 30 s, on focus) and shows round 3.
      vi.setSystemTime(Date.now() + 60_000);
      act(() => {
        focusManager.setFocused(false);
        focusManager.setFocused(true);
      });
      expect(await screen.findByText('第 3 / 3 次调解方案（系统提议）')).toBeInTheDocument();
      fireEvent.click(screen.getByRole('button', { name: /拒绝，继续仲裁/ }));
      await waitFor(() => expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`)).toHaveLength(2));
      const [a, b] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/mediation`);
      expect(b!.body).toEqual({ response: 'reject' });
      expect(b!.headers.get('Idempotency-Key')).not.toBe(a!.headers.get('Idempotency-Key'));
    } finally {
      focusManager.setFocused(undefined);
      vi.useRealTimers();
    }
  });

  it('E8 nobody answered within 48 h: closed as accepted at the current round', async () => {
    signedIn(
      view({
        status: 'closed',
        due_at: null,
        round: 1,
        rounds: [
          { n: 1, ratio: 70, my_response: null, other_response: null, deadline: '2026-12-25T02:00:00Z' },
        ],
        outcome: 'mediated',
        closed_by: 'mediation',
      }),
    );
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '按第 1 次调解方案结案：接单人分得赏金的 70%，发起人取回 30%。双方信誉不受影响，不收补偿，冻结的补偿金解冻。',
    );
    expect(screen.queryByTestId('arb-mediation')).toBeNull();
  });

  it('without the actions in allowed_actions there is no button', async () => {
    signedIn(mediating({ allowed_actions: [] }));
    await page();
    expect(screen.getByTestId('arb-mediation')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '接受调解' })).toBeNull();
  });
});

describe('FR-AR-2 the arbitrators (仲裁组)', () => {
  it('before the close only whether each voted is shown, never a vote or a reason', async () => {
    signedIn(
      view({
        status: 'deciding',
        my_role: 'arbitrator',
        members: [
          member('仲裁员甲', { voted: true }),
          member('仲裁员乙'),
          member('仲裁员丙', { status: 'recused' }),
        ],
      }),
    );
    await page();
    const rows = screen.getAllByTestId('arb-member');
    expect(rows.map((r) => r.textContent)).toEqual(['仲裁员甲 已投票', '仲裁员乙 未投票', '仲裁员丙 已回避']);
    expect(screen.getByTestId('arb-members')).toHaveTextContent(
      '投票互相不可见；结案后，每位仲裁员的投票和理由署名公开。',
    );
  });

  it('after the close each member’s vote and reason are shown with the nickname, as plain text', async () => {
    signedIn(
      view({
        status: 'closed',
        outcome: 'taker',
        closed_by: 'vote',
        compensation: 40,
        members: [
          member('仲裁员甲', { voted: true, vote: 'taker', reason: '<b>公告</b>写明了范围。' }),
          member('仲裁员乙', { voted: true, vote: 'taker', reason: '满足验收标准。' }),
          member('仲裁员丙', { voted: false }),
        ],
      }),
    );
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '仲裁组裁决支持接单人。赏金结算给接单人。从冻结的订单费 20% 中支付补偿 40 积分',
    );
    const rows = screen.getAllByTestId('arb-member');
    expect(rows[0]).toHaveTextContent('仲裁员甲 支持接单人理由：<b>公告</b>写明了范围。');
    expect(rows[0]!.querySelector('b')).toBeNull();
    expect(rows[2]).toHaveTextContent('仲裁员丙 未投票');
  });

  it('an arbitrator votes with the choice and the signed reason; nothing is sent without a choice', async () => {
    const m = signedIn(
      view({ status: 'deciding', my_role: 'arbitrator', allowed_actions: ['vote', 'recuse'] }),
      {
        [VOTE]: () =>
          json(
            200,
            arbitration({
              status: 'deciding',
              my_role: 'arbitrator',
              members: [member('仲裁员甲', { voted: true }), ...MEMBERS.slice(1)],
            }),
          ),
      },
    );
    await page();
    const box = screen.getByTestId('arb-vote');
    type('裁决理由', REASON);
    fireEvent.click(within(box).getByRole('button', { name: '提交裁决' }));
    expect(await within(box).findByText('请选择裁决')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/vote`)).toHaveLength(0);
    fireEvent.click(within(box).getByRole('button', { name: '支持接单人' }));
    fireEvent.click(within(box).getByRole('button', { name: '提交裁决' }));
    await waitFor(() => expect(screen.queryByTestId('arb-vote')).toBeNull());
    const [call] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/vote`);
    expect(call!.body).toEqual({ vote: 'taker', reason: REASON });
    expect(call!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('a 422 field error shows under the reason', async () => {
    signedIn(view({ status: 'deciding', my_role: 'arbitrator', allowed_actions: ['vote'] }), {
      [VOTE]: () =>
        apiError(422, 'VALIDATION_FAILED', '填写的内容不符合要求', {
          details: { fields: [{ field: 'reason', message: '理由过短' }] },
        }),
    });
    await page();
    fireEvent.click(screen.getByRole('button', { name: '支持发起人' }));
    type('裁决理由', REASON);
    fireEvent.click(screen.getByRole('button', { name: '提交裁决' }));
    expect(await screen.findByText('理由过短')).toBeInTheDocument();
  });
});

describe('FR-AR-5 compensation (补偿)', () => {
  it('E9 the arbitrators decide for the taker: the compensation is paid from the hold frozen at publish', async () => {
    signedIn(
      view({
        status: 'closed',
        due_at: null,
        my_role: 'poster',
        outcome: 'taker',
        closed_by: 'vote',
        compensation_hold: 40,
        compensation: 40,
      }),
    );
    await page();
    expect(screen.getByTestId('arb-meta')).toHaveTextContent('补偿金 40 积分（发布悬赏时已冻结）');
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '仲裁组裁决支持接单人。赏金结算给接单人。从冻结的订单费 20% 中支付补偿 40 积分（接单人、3 位仲裁员和平台按比例分得）。',
    );
  });

  it('E9 the poster wins: no compensation, the hold is released', async () => {
    signedIn(view({ status: 'closed', due_at: null, outcome: 'poster', closed_by: 'vote', compensation: 0 }));
    await page();
    const result = screen.getByTestId('arb-result');
    expect(result).toHaveTextContent('仲裁组裁决支持发起人。赏金退还发起人，冻结的补偿金解冻，不收补偿。');
    expect(result).not.toHaveTextContent('支付补偿');
  });
});

describe('FR-AR-6 recusal (回避)', () => {
  it('moving to another case starts fresh: a recusal note does not carry over', async () => {
    const OTHER_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9A02';
    signedIn(view({ status: 'deciding', my_role: 'arbitrator', allowed_actions: ['recuse'] }), {
      [RECUSE]: () => json(200, { ok: true }),
      [`GET /api/v1/arbitrations/${OTHER_ID}`]: () =>
        json(
          200,
          arbitration({ id: OTHER_ID, status: 'deciding', my_role: 'arbitrator', allowed_actions: ['vote'] }),
        ),
    });
    // History: case B, then case A; Back returns to B with the page still mounted.
    render(
      <Providers>
        <MemoryRouter
          initialEntries={[`/arbitrations/${OTHER_ID}`, `/arbitrations/${ARB_ID}`]}
          initialIndex={1}
          future={routerFuture}
        >
          <AppRoutes />
          <Back />
        </MemoryRouter>
      </Providers>,
    );
    await screen.findByTestId('arb-meta');
    type('回避原因', '我和接单人是同事');
    fireEvent.click(within(screen.getByTestId('arb-recuse')).getByRole('button', { name: '申请回避' }));
    fireEvent.click(await screen.findByRole('button', { name: /确\s?认/ }));
    expect(await screen.findByTestId('arb-recused')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('back'));
    expect(await screen.findByTestId('arb-vote')).toBeInTheDocument();
    expect(screen.queryByTestId('arb-recused')).toBeNull();
  });

  it('E10 asks to confirm, sends the reason, then says the case is closed to them', async () => {
    const m = signedIn(
      view({ status: 'deciding', my_role: 'arbitrator', allowed_actions: ['vote', 'recuse'] }),
      {
        [RECUSE]: () => json(200, { ok: true }),
      },
    );
    await page();
    type('回避原因', '我和接单人是同事');
    fireEvent.click(within(screen.getByTestId('arb-recuse')).getByRole('button', { name: '申请回避' }));
    expect(await screen.findByText('回避后不能再进入这个案件，确定回避？')).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/recuse`)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: /确\s?认/ }));
    expect(await screen.findByTestId('arb-recused')).toHaveTextContent('你已回避这个案件');
    const [call] = m.to('POST', `/api/v1/arbitrations/${ARB_ID}/recuse`);
    expect(call!.body).toEqual({ reason: '我和接单人是同事' });
    expect(call!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
  });

  it('a recused arbitrator reading the case gets the server’s 403 message', async () => {
    signedIn(() => apiError(403, 'FORBIDDEN', '你已回避这个案件'));
    renderApp(`/arbitrations/${ARB_ID}`);
    expect(await screen.findByTestId('query-error')).toHaveTextContent('你已回避这个案件');
  });
});

describe('FR-RV-8 a review-dissent case (评审异议仲裁)', () => {
  it('shows the claim, the applicant’s statement only, no mediation step, and no points', async () => {
    signedIn(
      view({
        kind: 'review',
        bounty_id: null,
        claim_id: CLAIM_ID,
        my_role: 'dissenter',
        compensation_hold: 0,
        allowed_actions: ['statement'],
      }),
    );
    expect(await page()).toHaveTextContent('评审异议仲裁 · 你的身份：异议评审员（申请人）');
    expect(screen.getByTestId('arb-meta')).not.toHaveTextContent('补偿金');
    expect(await screen.findByRole('link', { name: detail().claim.title })).toHaveAttribute(
      'href',
      `/claims/${CLAIM_ID}`,
    );
    expect(screen.getByTestId('arb-rules')).toHaveTextContent('没有调解、没有补偿，不涉及任何积分');
    expect(screen.queryByText('调解')).toBeNull();
    expect(screen.queryByTestId('arb-statement-respondent')).toBeNull();
    expect(screen.getByTestId('arb-deadline')).toHaveTextContent('到期没提交陈述视为败诉，异议被驳回');
  });

  it('E64 upheld and dismissed results', async () => {
    signedIn([
      view({
        kind: 'review',
        bounty_id: null,
        claim_id: CLAIM_ID,
        my_role: 'dissenter',
        status: 'closed',
        outcome: 'upheld',
        closed_by: 'vote',
        dissent_decision: 'refuted',
      }),
    ]);
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '异议成立：说法改判为「不实」，重新观察 48 小时。',
    );
  });

  it('E64 the dissenter did not submit: dismissed by default', async () => {
    signedIn(
      view({
        kind: 'review',
        bounty_id: null,
        claim_id: CLAIM_ID,
        my_role: 'dissenter',
        status: 'closed',
        outcome: 'dismissed',
        closed_by: 'default',
        applicant_defaulted: true,
      }),
    );
    await page();
    expect(screen.getByTestId('arb-result')).toHaveTextContent(
      '申请人没有在期限内提交陈述，视为败诉。异议被驳回：原结论不变，重新观察 48 小时。',
    );
  });
});

describe('FR-AR-4 a late answer', () => {
  it('an answer that arrives after an account switch in another tab is dropped (the page stays mounted)', async () => {
    const d = deferred();
    const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    const m = signedIn(view({ allowed_actions: ['statement'] }), {
      'POST /api/v1/auth/refresh': [() => json(200, tokenPair(2)), () => json(200, tokenPair(3, OTHER))],
      [STATEMENT]: () => d.promise,
    });
    await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    await waitFor(() => expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`)).toHaveLength(1));
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('小红')).toBeInTheDocument();
    await act(async () => d.resolve(json(200, arbitration({ applicant_statement: STATEMENT_TEXT }))));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.queryByText(STATEMENT_TEXT)).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('an answer that arrives after a sign-out is dropped', async () => {
    const d = deferred();
    const m = signedIn(view({ allowed_actions: ['statement'] }), { [STATEMENT]: () => d.promise });
    await page();
    type('我的陈述', STATEMENT_TEXT);
    fireEvent.click(screen.getByRole('button', { name: '提交陈述' }));
    await waitFor(() => expect(m.to('POST', `/api/v1/arbitrations/${ARB_ID}/statement`)).toHaveLength(1));
    await act(async () => session.logout());
    await act(async () => d.resolve(json(200, arbitration({ applicant_statement: STATEMENT_TEXT }))));
    expect(await screen.findByText('这个页面需要登录后才能查看。')).toBeInTheDocument();
    expect(screen.queryByText(STATEMENT_TEXT)).toBeNull();
  });
});
