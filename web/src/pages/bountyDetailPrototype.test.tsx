import { fireEvent, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { progressPath, stateText, takeCondition, waitText } from '../components/bounty/bountyProgress';
import { BOUNTY_ID, submission, viewOf } from '../test/bounties';
import { CLAIM_ID } from '../test/claims';
import { json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { USER, rememberSession } from '../test/users';

type TimelineItem = components['schemas']['BountyTimelineItem'];
type BountyDetail = components['schemas']['BountyDetail'];
type Reputation = components['schemas']['Reputation'];

beforeEach(resetAll);

const PATH = `/bounties/${BOUNTY_ID}`;
const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

async function show(d: BountyDetail) {
  signedIn({ [DETAIL]: () => json(200, d) });
  renderApp(PATH);
  return screen.findByTestId('bounty-state');
}

function item(
  from: TimelineItem['from_status'],
  to: TimelineItem['to_status'],
  reason: string,
  at: string,
): TimelineItem {
  return { from_status: from, to_status: to, reason, actor_type: 'user', created_at: at };
}

/** The step titles in order, and the title of the step that is highlighted as the current one. */
function steps() {
  const bar = screen.getByTestId('bounty-steps');
  const titles = Array.from(bar.querySelectorAll('.ant-steps-item-title')).map((e) => e.textContent);
  const current = bar.querySelector('.ant-steps-item-active .ant-steps-item-title')?.textContent;
  return { titles, current };
}

const HAPPY = ['待接单', '进行中', 'AI 初审', '待验收', '已完成'];

describe(
  'FR-BT-3 bounty page as the prototype (Detail.dc.html, DetailTaker.dc.html)',
  { timeout: 20_000 },
  () => {
    it('the poster: the role banner, the claim title as the heading, 「悬赏 N 积分（已冻结）· 关联说法」, the criteria, the facts', async () => {
      await show(viewOf('open', 'poster', ['cancel']));
      expect(screen.getByTestId('role-banner')).toHaveTextContent(
        '你正在以【发起人】视角查看，只能执行发起人自己的动作',
      );
      const head = screen.getByTestId('bounty-detail');
      expect(within(head).getByRole('heading', { level: 1 })).toHaveTextContent('悬赏说法第 1 条');
      expect(head).toHaveTextContent('悬赏 100 积分（已冻结）· 关联说法：悬赏说法第 1 条');
      expect(within(head).getByRole('link', { name: '悬赏说法第 1 条' })).toHaveAttribute(
        'href',
        `/claims/${CLAIM_ID}`,
      );
      expect(head).toHaveTextContent('验收标准：找到原始研究并说明样本量');
      expect(screen.getByTestId('role-note')).toHaveTextContent('你是发起人');
      expect(screen.getByTestId('bounty-facts')).toHaveTextContent(
        /健康.*真人核实.*发起人 悬赏人乙.*接单人 暂无.*截止 .*信誉门槛 20 分.*发布于 .*补偿金 20 积分（冻结中）/,
      );
    });

    it('the prototype order: banner, header, progress, the state panel, 操作记录', async () => {
      await show(
        viewOf('open', 'poster', ['cancel'], {
          timeline: [item(null, 'open', 'published', '2026-12-22T08:00:00Z')],
        }),
      );
      const ids = ['role-banner', 'bounty-detail', 'bounty-steps', 'bounty-state', 'bounty-timeline'];
      const nodes = ids.map((id) => screen.getByTestId(id));
      for (let i = 1; i < nodes.length; i += 1) {
        expect(
          nodes[i - 1]!.compareDocumentPosition(nodes[i]!) & Node.DOCUMENT_POSITION_FOLLOWING,
        ).toBeTruthy();
      }
      // The actions sit inside the state panel, under its title and sentence.
      const panel = screen.getByTestId('bounty-state');
      expect(within(panel).getByTestId('bounty-status')).toHaveTextContent('待接单');
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '悬赏已发布，积分已冻结。截止前无人接单会自动退款。',
      );
      expect(within(panel).getByRole('button', { name: /取\s*消\s*悬\s*赏/ })).toBeInTheDocument();
    });

    it('the progress bar: 待接单 → 进行中 → AI 初审 → 待验收 → 已完成, the current state highlighted', async () => {
      await show(viewOf('ai_precheck', 'taker', [], { submissions: [submission(1)] }));
      expect(steps()).toEqual({ titles: HAPPY, current: 'AI 初审' });
    });

    it('the taker: their banner, their sentence, and the submitted evidence inside the panel', async () => {
      const panel = await show(
        viewOf('ai_precheck', 'taker', [], { submissions: [submission(1)], submission_count: 1 }),
      );
      expect(screen.getByTestId('role-banner')).toHaveTextContent(
        '你正在以【接单人】视角查看，只能执行接单人自己的动作',
      );
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        'AI 正在初审你提交的证据，最多退回 2 次；第 3 次仍不合格，悬赏会重新开放。',
      );
      expect(within(panel).getByTestId('submissions')).toHaveTextContent('提交的证据（1 次）');
      expect(within(panel).getByTestId('submission')).toHaveTextContent('第 1 次的证据');
    });

    it('nothing to do: 「现在轮到…，你暂时没有可执行的动作」 names the side whose turn it is', async () => {
      const panel = await show(viewOf('in_progress', 'poster', []));
      expect(within(panel).getByTestId('wait-text')).toHaveTextContent(
        '现在轮到接单人，你暂时没有可执行的动作',
      );
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '接单人正在核实。截止前未提交证据会自动退款。',
      );
    });

    it('the poster rejects with the prototype wording of the reason box (the flow is unchanged)', async () => {
      await show(
        viewOf('pending_acceptance', 'poster', ['accept', 'reject'], {
          submissions: [submission(1, { precheck_status: 'pass' })],
          due_at: '2026-12-25T08:00:00Z',
        }),
      );
      expect(screen.queryByTestId('wait-text')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: '验收不通过' }));
      const form = screen.getByTestId('reject-form');
      expect(form).toHaveTextContent('如果验收不通过，请写明原因（接单人会看到）');
      expect(within(form).getByLabelText('不通过原因')).toHaveAttribute(
        'placeholder',
        '说明证据哪里不满足验收标准，10 到 500 个字',
      );
    });

    it('rejected: 「发起人不通过的原因：…」 in the panel, and 验收不通过 is a step before the end', async () => {
      const panel = await show(
        viewOf('rejected', 'taker', ['accept_result', 'request_arbitration'], {
          reject_reason: '样本量没有写明',
          due_at: '2026-12-26T08:00:00Z',
        }),
      );
      expect(within(panel).getByTestId('reject-reason')).toHaveTextContent(
        '发起人不通过的原因：样本量没有写明',
      );
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '发起人验收不通过。你可以接受结果（赏金退还发起人），或申请仲裁。',
      );
      expect(steps()).toEqual({
        // From here it can still end as 已完成 or 已退款 (B12): the last step reads 结束.
        titles: [...HAPPY.slice(0, 4), '验收不通过', '结束'],
        current: '验收不通过',
      });
    });

    it('in arbitration: the rules with the frozen hold, the link 「去仲裁页陈述或查看调解方案」, no wait text', async () => {
      const ARB = '01HZ8K3M5Q7R9T1V3X5Z7B9A01';
      const panel = await show(viewOf('arbitrating', 'poster', [], { arbitration_id: ARB }));
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '调解最多 3 次，48 小时内未回应视为接受调解，未提交陈述视为败诉。发起人败诉且双方没有接受调解时，冻结的补偿金 20 积分按赔付时的规则分给接单人、仲裁员和平台。',
      );
      expect(within(panel).getByRole('link', { name: '去仲裁页陈述或查看调解方案' })).toHaveAttribute(
        'href',
        `/arbitrations/${ARB}`,
      );
      expect(screen.queryByTestId('wait-text')).toBeNull();
      expect(steps().titles).toEqual([...HAPPY.slice(0, 4), '验收不通过', '仲裁中', '结束']);
    });

    it('after the arbitration ended the link reads 「查看仲裁」 (no statements any more)', async () => {
      const ARB = '01HZ8K3M5Q7R9T1V3X5Z7B9A01';
      const panel = await show(
        viewOf('refunded', 'taker', [], { arbitration_id: ARB, hold_state: 'released' }),
      );
      expect(within(panel).getByRole('link', { name: '查看仲裁' })).toHaveAttribute(
        'href',
        `/arbitrations/${ARB}`,
      );
      expect(within(panel).queryByText('去仲裁页陈述或查看调解方案')).toBeNull();
    });

    it('a party with no submission yet reads 「还没有提交」, as before; a submission replaces it', async () => {
      const panel = await show(viewOf('in_progress', 'poster', []));
      expect(within(panel).getByTestId('no-submissions')).toHaveTextContent('还没有提交');
      expect(within(panel).queryByTestId('submissions')).toBeNull();
    });

    it('ended: the steps it went through, then the end state; 「（已处理）」; 操作记录 from the timeline', async () => {
      const panel = await show(
        viewOf(
          'cancelled',
          'poster',
          [],
          {
            hold_state: 'released',
            timeline: [
              item(null, 'open', 'published', '2026-12-22T08:00:00Z'),
              item('open', 'cancelled', 'cancelled', '2026-12-22T09:00:00Z'),
            ],
          },
          {},
        ),
      );
      expect(steps()).toEqual({ titles: ['待接单', '已取消'], current: '已取消' });
      expect(screen.getByTestId('bounty-detail')).toHaveTextContent('悬赏 100 积分（已处理）');
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '你取消了悬赏，赏金和补偿金已退还，发布费不退。',
      );
      const log = screen.getByTestId('bounty-timeline');
      expect(log).toHaveTextContent('操作记录');
      expect(
        within(log)
          .getAllByTestId('timeline-item')
          .map((e) => e.textContent),
      ).toEqual(['发布，进入「待接单」 2026/12/22 16:00', '发起人取消，进入「已取消」 2026/12/22 17:00']);
    });

    it('anyone else: no banner and no role; the open sentence and 接单; outside 待接单 the card only', async () => {
      const panel = await show(viewOf('open', 'other', ['take']));
      expect(screen.queryByTestId('role-banner')).toBeNull();
      expect(screen.queryByTestId('role-note')).toBeNull();
      expect(within(panel).getByTestId('state-text')).toHaveTextContent(
        '这条悬赏还没有人接单。接单后需要在截止时间前提交证据。',
      );
      expect(within(panel).getByRole('button', { name: /接\s*单/ })).toBeInTheDocument();
    });

    it('a former taker after a reopen (B8: `other`, no `take`) is not told they can take it', async () => {
      const panel = await show(viewOf('open', 'other', []));
      expect(within(panel).getByTestId('state-text')).toHaveTextContent('这条悬赏正在等待接单人。');
      expect(within(panel).getByTestId('state-text')).not.toHaveTextContent('接单后');
      expect(within(panel).queryByRole('button', { name: /接\s*单/ })).toBeNull();
    });
  },
);

describe('FR-BT-4 FR-BT-6 FR-BT-7 the per-state rules of the bounty page', () => {
  const T = (
    from: TimelineItem['from_status'],
    to: TimelineItem['to_status'],
    reason: string,
    at = '2026-12-23T08:00:00Z',
  ) => item(from, to, reason, at);

  it('progressPath: an ended bounty shows the path to the state it ended from', () => {
    expect(progressPath('refunded', [T('rejected', 'refunded', 'result_accepted')])).toEqual([
      'open',
      'in_progress',
      'ai_precheck',
      'pending_acceptance',
      'rejected',
      'refunded',
    ]);
    expect(progressPath('refunded', [T('in_progress', 'refunded', 'deadline_missed')])).toEqual([
      'open',
      'in_progress',
      'refunded',
    ]);
    expect(progressPath('completed', [T('arbitrating', 'completed', 'arbitrated')])).toEqual([
      'open',
      'in_progress',
      'ai_precheck',
      'pending_acceptance',
      'rejected',
      'arbitrating',
      'completed',
    ]);
    // Without a timeline item: 已完成 comes from 待验收, the other two ends from 待接单.
    expect(progressPath('completed', [])).toEqual([
      ...['open', 'in_progress', 'ai_precheck', 'pending_acceptance'],
      'completed',
    ]);
    expect(progressPath('refunded', [])).toEqual(['open', 'refunded']);
    // The newest entry wins: reopened once (B8), then refunded at the deadline from 进行中.
    expect(
      progressPath('refunded', [
        T('open', 'refunded', 'no_taker', '2026-12-20T00:00:00Z'),
        T('in_progress', 'refunded', 'deadline_missed', '2026-12-24T00:00:00Z'),
      ]),
    ).toEqual(['open', 'in_progress', 'refunded']);
    // A send-back (B7) then the deadline: AI 初审 was visited although the end came from 进行中.
    expect(
      progressPath('refunded', [
        T(null, 'open', 'published', '2026-12-20T00:00:00Z'),
        T('open', 'in_progress', 'taken', '2026-12-20T01:00:00Z'),
        T('in_progress', 'ai_precheck', 'submitted', '2026-12-21T00:00:00Z'),
        T('ai_precheck', 'in_progress', 'precheck_failed', '2026-12-21T00:05:00Z'),
        T('in_progress', 'refunded', 'deadline_missed', '2026-12-24T00:00:00Z'),
      ]),
    ).toEqual(['open', 'in_progress', 'ai_precheck', 'refunded']);
    // Reopened (B8), then cancelled: the steps before the reopen stay, once each.
    expect(
      progressPath('cancelled', [
        T(null, 'open', 'published', '2026-12-20T00:00:00Z'),
        T('open', 'in_progress', 'taken', '2026-12-20T01:00:00Z'),
        T('in_progress', 'ai_precheck', 'submitted', '2026-12-21T00:00:00Z'),
        T('ai_precheck', 'open', 'reopened', '2026-12-21T00:05:00Z'),
        T('open', 'cancelled', 'cancelled', '2026-12-22T00:00:00Z'),
      ]),
    ).toEqual(['open', 'in_progress', 'ai_precheck', 'cancelled']);
    expect(progressPath('rejected', [])).toEqual([
      'open',
      'in_progress',
      'ai_precheck',
      'pending_acceptance',
      'rejected',
      'end',
    ]);
  });

  it("waitText: never on the viewer's own turn (after the deadline nothing is guessed), never for others", () => {
    expect(waitText(viewOf('in_progress', 'taker', []))).toBeNull();
    expect(waitText(viewOf('ai_precheck', 'poster', []))).toBe('现在轮到系统，你暂时没有可执行的动作');
    expect(waitText(viewOf('pending_acceptance', 'taker', []))).toBe(
      '现在轮到发起人，你暂时没有可执行的动作',
    );
    expect(waitText(viewOf('rejected', 'poster', []))).toBe('现在轮到接单人，你暂时没有可执行的动作');
    expect(waitText(viewOf('in_progress', 'other', []))).toBeNull();
    expect(waitText(viewOf('completed', 'poster', []))).toBeNull();
    // `rate` has no button on this page, so it does not count as something to do.
    expect(waitText(viewOf('in_progress', 'poster', ['rate']))).toBe(
      '现在轮到接单人，你暂时没有可执行的动作',
    );
  });

  it('stateText: refunds say why; a UTrust AI bounty mentions no hold and no arbitration', () => {
    const refunded = (reason: string, role: 'poster' | 'taker') =>
      stateText(viewOf('refunded', role, [], { timeline: [T('rejected', 'refunded', reason)] }));
    expect(refunded('result_accepted', 'poster')).toBe('接单人接受了验收结果，赏金已退还。');
    expect(refunded('result_accepted', 'taker')).toBe('你接受了验收结果，赏金已退还给发起人。');
    // B12 by the system: the taker did not reply, so nobody "accepted" anything.
    expect(refunded('auto_result_accepted', 'poster')).toBe(
      '接单人 48 小时内未回应，视为接受验收结果，赏金已退还。',
    );
    expect(refunded('auto_result_accepted', 'taker')).toBe(
      '你 48 小时内未回应，视为接受验收结果，赏金已退还给发起人。',
    );
    expect(refunded('arbitrated', 'poster')).toBe('仲裁支持发起人，赏金已退还。');
    expect(refunded('no_taker', 'poster')).toBe('截止时间到，无人接单，赏金已自动退还（发布费不退）。');
    expect(refunded('deadline_missed', 'taker')).toBe('截止时间到，未提交证据，悬赏已结束。');
    expect(refunded('forced', 'taker')).toBe('赏金已退还给发起人。');

    const ai = { mode: 'ai' as const };
    expect(stateText(viewOf('rejected', 'taker', [], { hold_state: 'none', compensation_hold: 0 }, ai))).toBe(
      '发起人验收不通过。你可以接受结果（赏金退还发起人）。',
    );
    expect(
      stateText(viewOf('cancelled', 'poster', [], { hold_state: 'none', compensation_hold: 0 }, ai)),
    ).toBe('你取消了悬赏，赏金已退还，发布费不退。');
    expect(stateText(viewOf('arbitrating', 'taker', [], { hold_state: 'none', compensation_hold: 0 }))).toBe(
      '调解最多 3 次，48 小时内未回应视为接受调解，未提交陈述视为败诉。',
    );
  });

  it('stateText: completed by mediation, by acceptance, and after the poster lost (the hold consumed)', () => {
    expect(
      stateText(viewOf('completed', 'poster', [], { timeline: [T('arbitrating', 'completed', 'mediated')] })),
    ).toBe('调解结案，赏金按调解方案分配，没有额外补偿。');
    expect(stateText(viewOf('completed', 'taker', [], { hold_state: 'released' }))).toBe(
      '悬赏已结算，赏金已到账。',
    );
    expect(
      stateText(
        viewOf('completed', 'poster', [], {
          hold_state: 'consumed',
          timeline: [T('arbitrating', 'completed', 'arbitrated')],
        }),
      ),
    ).toBe(
      '悬赏已结算，赏金已支付给接单人。仲裁中发起人败诉，补偿金 20 积分已按规则分给接单人、仲裁员和平台。',
    );
    expect(stateText(viewOf('in_progress', 'other', []))).toBeNull();
  });
});

describe('FR-BT-3 接单条件 before taking (CI-D-007 (4), DetailTaker.dc.html)', { timeout: 20_000 }, () => {
  /** The fixture claim is in 健康 (health); the fixture threshold is 20. */
  async function showAs(d: BountyDetail, reputation: Reputation[]) {
    rememberSession();
    mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2, { ...USER, reputation })),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
      [DETAIL]: () => json(200, d),
    });
    renderApp(PATH);
    await screen.findByTestId('bounty-state');
  }

  const condition = () => screen.queryByTestId('take-condition');

  it('满足: a reader whose score in the domain reaches the threshold (score = threshold counts)', async () => {
    await showAs(viewOf('open', 'other', ['take']), [
      { domain: 'health', score: 20 },
      { domain: 'finance', score: 90 },
    ]);
    expect(condition()).toHaveTextContent('接单条件：健康领域信誉 20，门槛 20，满足');
  });

  it('不满足: below the threshold; the score of another domain does not count, a missing domain is 0', async () => {
    await showAs(viewOf('open', 'other', ['take']), [{ domain: 'finance', score: 90 }]);
    expect(condition()).toHaveTextContent('接单条件：健康领域信誉 0，门槛 20，不满足');
  });

  it('not shown to the poster', async () => {
    await showAs(viewOf('open', 'poster', ['cancel']), [{ domain: 'health', score: 50 }]);
    expect(condition()).toBeNull();
  });

  it('not shown when the threshold is 0', async () => {
    await showAs(viewOf('open', 'other', ['take'], {}, { min_reputation: 0 }), [
      { domain: 'health', score: 50 },
    ]);
    expect(condition()).toBeNull();
  });

  it('not shown for a mode=ai bounty', async () => {
    await showAs(viewOf('open', 'other', [], {}, { mode: 'ai' }), [{ domain: 'health', score: 50 }]);
    expect(condition()).toBeNull();
  });

  it('not shown after taking: the taker, or a bounty that is no longer open', async () => {
    await showAs(viewOf('in_progress', 'taker', ['submit']), [{ domain: 'health', score: 50 }]);
    expect(condition()).toBeNull();
    expect(
      takeCondition(viewOf('in_progress', 'other', []), true, [{ domain: 'health', score: 50 }], '健康领域'),
    ).toBeNull();
  });

  it('not shown to a guest: the page is login only, and the rule itself returns nothing without a session', async () => {
    mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp(PATH);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(condition()).toBeNull();
    expect(takeCondition(viewOf('open', 'other', ['take']), false, undefined, '健康领域')).toBeNull();
  });
});

describe('FR-BT-11 a rejected UTrust AI bounty waits for the no-reply refund (CI-024, owner 2027-01-02)', () => {
  const ai = { mode: 'ai' as const };
  const noHold = { hold_state: 'none' as const, compensation_hold: 0 };

  it('stateText: UTrust AI does not reply; the reward comes back automatically at due_at', () => {
    expect(
      stateText(viewOf('rejected', 'poster', [], { ...noHold, due_at: '2026-12-25T08:00:00Z' }, ai)),
    ).toBe(
      '你已驳回验收。UTrust AI 不会回应，也不会申请仲裁；2026/12/25 16:00 后赏金会自动退还给你（发布费不退），你不需要再操作。',
    );
    // without the time in the answer: the rule's 48 hours
    expect(stateText(viewOf('rejected', 'poster', [], { ...noHold, due_at: null }, ai))).toBe(
      '你已驳回验收。UTrust AI 不会回应，也不会申请仲裁；驳回 48 小时后赏金会自动退还给你（发布费不退），你不需要再操作。',
    );
    // a human bounty is unchanged: the taker can still reply
    expect(stateText(viewOf('rejected', 'poster', []))).toBe(
      '你已驳回验收，等待接单人回应。接单人可以接受结果，或申请仲裁。',
    );
  });

  it('waitText: no 「现在轮到接单人」 for an AI bounty in 验收不通过; a human bounty keeps it', () => {
    expect(waitText(viewOf('rejected', 'poster', [], noHold, ai))).toBeNull();
    expect(waitText(viewOf('rejected', 'poster', []))).toBe('现在轮到接单人，你暂时没有可执行的动作');
  });

  it('the page: the poster reads the refund line and no turn line', async () => {
    const panel = await show(
      viewOf('rejected', 'poster', [], { ...noHold, due_at: '2026-12-25T08:00:00Z' }, ai),
    );
    expect(within(panel).getByTestId('state-text')).toHaveTextContent(
      'UTrust AI 不会回应，也不会申请仲裁；2026/12/25 16:00 后赏金会自动退还给你',
    );
    expect(screen.queryByTestId('wait-text')).toBeNull();
    expect(panel).not.toHaveTextContent('等待接单人回应');
  });
});
