import type { components } from '../../api/schema';
import type { BountyStatus } from '../../lib/bountyLabels';
import { formatTime } from '../../lib/time';

type BountyDetail = components['schemas']['BountyDetail'];
type TimelineItem = components['schemas']['BountyTimelineItem'];
type Role = BountyDetail['my_role'];

/**
 * The per-state texts of the bounty page, laid out as the owner's prototype (`docs/prototype/Detail.dc.html`,
 * `DetailTaker.dc.html`): the progress bar, one sentence for the viewer's side, and whose turn it is. Every fact
 * comes from the contract (`docs/state-machines.md` §1, spec 13.4); where the prototype differs (a separate
 * 「已退回」 state, a reopen after the 2nd failed precheck, 「已结算 / 已撤销 / 已到期」) the contract wins
 * (CI-D-007).
 */

/** The happy path, and the two states that a rejection adds before the end. */
const FLOW: BountyStatus[] = ['open', 'in_progress', 'ai_precheck', 'pending_acceptance'];
const ORDER: BountyStatus[] = [...FLOW, 'rejected', 'arbitrating'];
const TERMINAL: BountyStatus[] = ['completed', 'refunded', 'cancelled'];

export function isTerminal(s: BountyStatus): boolean {
  return TERMINAL.includes(s);
}

/** The newest timeline item that entered `status` (created_at order; the array order breaks ties). */
export function enteredBy(status: BountyStatus, timeline: readonly TimelineItem[]): TimelineItem | null {
  let found: TimelineItem | null = null;
  for (const t of timeline) {
    if (t.to_status === status && (found === null || t.created_at >= found.created_at)) found = t;
  }
  return found;
}

/** A step of the progress bar: a state, or 「结束」 while the end can still be 已完成 or 已退款. */
export type ProgressStep = BountyStatus | 'end';

/**
 * The steps of the progress bar. Open: 待接单 → 进行中 → AI 初审 → 待验收 → 已完成; once 验收不通过 (and 仲裁中) is
 * reached they are inserted and the last step reads 「结束」, because the bounty can still end as 已完成 (B14, B16)
 * or 已退款 (B12, B15). Ended: the states up to the one it ended from (the timeline's `from_status`) plus every other
 * state the timeline shows it went through, in the order of the flow (a send-back B7 or a reopen B8 does not
 * repeat a step), then the end state. A bounty cancelled while 待接单 shows no step it never reached.
 */
export function progressPath(status: BountyStatus, timeline: readonly TimelineItem[]): ProgressStep[] {
  if (!isTerminal(status)) {
    const path: ProgressStep[] = [...FLOW];
    if (status === 'rejected' || status === 'arbitrating') path.push('rejected');
    if (status === 'arbitrating') path.push('arbitrating');
    path.push(path.length > FLOW.length ? 'end' : 'completed');
    return path;
  }
  const seen = new Set<BountyStatus>();
  for (const t of timeline) {
    seen.add(t.to_status);
    if (t.from_status) seen.add(t.from_status);
  }
  const from =
    enteredBy(status, timeline)?.from_status ?? (status === 'completed' ? 'pending_acceptance' : 'open');
  const upTo = Math.max(0, ORDER.indexOf(from));
  return [...ORDER.filter((s, i) => i <= upTo || seen.has(s)), status];
}

const PARTY_LABEL = { poster: '发起人', taker: '接单人' } as const;

/** 「你正在以【发起人】视角查看，只能执行发起人自己的动作」; null for anyone else. */
export function roleBanner(role: Role): string | null {
  if (role === 'other') return null;
  const who = PARTY_LABEL[role];
  return `你正在以【${who}】视角查看，只能执行${who}自己的动作`;
}

/** Who acts next in each open state (spec 13.4 状态与权限); 仲裁中 is decided on the arbitration page. */
const TURN: Partial<Record<BountyStatus, 'poster' | 'taker' | 'system'>> = {
  open: 'taker',
  in_progress: 'taker',
  ai_precheck: 'system',
  pending_acceptance: 'poster',
  rejected: 'taker',
};
const TURN_LABEL = { poster: '发起人', taker: '接单人', system: '系统' } as const;

/** The actions that are buttons on this page (`rate` has none yet). */
const PAGE_ACTIONS: BountyDetail['allowed_actions'] = [
  'take',
  'submit',
  'accept',
  'reject',
  'cancel',
  'accept_result',
  'request_arbitration',
];

/**
 * 「现在轮到接单人，你暂时没有可执行的动作」 for the poster or the taker when the server allows them nothing and it
 * is the other side's (or the system's) turn. Null when they have an action, when it is their own turn (after
 * the deadline, for example: nothing is guessed), in 仲裁中, at the end, and for anyone else.
 */
export function waitText(d: BountyDetail): string | null {
  if (d.my_role === 'other') return null;
  if (d.allowed_actions.some((a) => PAGE_ACTIONS.includes(a))) return null;
  // An AI bounty that the poster rejected waits for the no-reply refund, not for UTrust AI (CI-024): `stateText`
  // says so, and 「现在轮到接单人」 would promise a reply that never comes.
  if (d.bounty.mode === 'ai' && d.bounty.status === 'rejected') return null;
  const turn = TURN[d.bounty.status];
  if (!turn || turn === d.my_role) return null;
  return `现在轮到${TURN_LABEL[turn]}，你暂时没有可执行的动作`;
}

/** The prototype's 「悬赏 200 积分（已冻结）」: frozen until the bounty ends. */
export function pointState(status: BountyStatus): string {
  return isTerminal(status) ? '已处理' : '已冻结';
}

/**
 * One sentence for the viewer's side in the current state. The amounts are the contract's (`reward`,
 * `compensation_hold`); how the hold is split when the poster loses is decided at payout (conventions §3), so it is
 * not computed here. Null for anyone else outside 待接单 (they see the card only).
 */
export function stateText(d: BountyDetail): string | null {
  const { status, mode } = d.bounty;
  const role = d.my_role;
  const poster = role === 'poster';
  const hold = d.hold_state !== 'none' && d.compensation_hold > 0 ? d.compensation_hold : 0;
  const reason = enteredBy(status, d.timeline)?.reason;

  if (role === 'other') {
    if (status !== 'open') return null;
    // A former taker after a reopen (B8) is `other` without `take` (excluded): promise nothing to them.
    return d.allowed_actions.includes('take')
      ? '这条悬赏还没有人接单。接单后需要在截止时间前提交证据。'
      : '这条悬赏正在等待接单人。';
  }
  switch (status) {
    case 'open':
      // A reopen (B8) clears the taker, so only the poster is a party here.
      return '悬赏已发布，积分已冻结。截止前无人接单会自动退款。';
    case 'in_progress':
      return poster
        ? '接单人正在核实。截止前未提交证据会自动退款。'
        : '请在截止时间前提交证据，证据需满足验收标准。';
    case 'ai_precheck':
      return poster
        ? 'AI 正在检查证据是否满足验收标准，只给初审意见。'
        : 'AI 正在初审你提交的证据，最多退回 2 次；第 3 次仍不合格，悬赏会重新开放。';
    case 'pending_acceptance':
      return poster
        ? '请在 48 小时内验收：通过，或写明原因后不通过。超时未验收会自动通过并结算。'
        : '等待发起人验收。48 小时内未验收会自动通过并结算。';
    case 'rejected':
      // UTrust AI neither accepts the result nor requests arbitration (CI-024): the 48 h no-reply scan (B12,
      // `auto_result_accepted`) refunds the reward, at `due_at` when the answer carries it.
      if (mode === 'ai')
        return poster
          ? `你已驳回验收。UTrust AI 不会回应，也不会申请仲裁；${
              d.due_at ? `${formatTime(d.due_at)} 后` : '驳回 48 小时后'
            }赏金会自动退还给你（发布费不退），你不需要再操作。`
          : '发起人验收不通过。你可以接受结果（赏金退还发起人）。';
      return poster
        ? '你已驳回验收，等待接单人回应。接单人可以接受结果，或申请仲裁。'
        : '发起人验收不通过。你可以接受结果（赏金退还发起人），或申请仲裁。';
    case 'arbitrating':
      return (
        '调解最多 3 次，48 小时内未回应视为接受调解，未提交陈述视为败诉。' +
        (hold
          ? `发起人败诉且双方没有接受调解时，冻结的补偿金 ${hold} 积分按赔付时的规则分给接单人、仲裁员和平台。`
          : '')
      );
    case 'completed': {
      if (reason === 'mediated') return '调解结案，赏金按调解方案分配，没有额外补偿。';
      const base = poster ? '悬赏已结算，赏金已支付给接单人。' : '悬赏已结算，赏金已到账。';
      return d.hold_state === 'consumed'
        ? `${base}仲裁中发起人败诉，补偿金 ${d.compensation_hold} 积分已按规则分给接单人、仲裁员和平台。`
        : base;
    }
    case 'cancelled':
      return poster
        ? `你取消了悬赏，赏金${hold ? '和补偿金' : ''}已退还，发布费不退。`
        : '发起人取消了这条悬赏。';
    case 'refunded':
      switch (reason) {
        case 'no_taker':
          return '截止时间到，无人接单，赏金已自动退还（发布费不退）。';
        case 'deadline_missed':
          return poster
            ? '截止时间到，接单人未提交证据，赏金已自动退还（发布费不退）。'
            : '截止时间到，未提交证据，悬赏已结束。';
        case 'result_accepted':
          return poster ? '接单人接受了验收结果，赏金已退还。' : '你接受了验收结果，赏金已退还给发起人。';
        case 'auto_result_accepted':
          return poster
            ? '接单人 48 小时内未回应，视为接受验收结果，赏金已退还。'
            : '你 48 小时内未回应，视为接受验收结果，赏金已退还给发起人。';
        case 'arbitrated':
          return poster ? '仲裁支持发起人，赏金已退还。' : '仲裁支持发起人，赏金已退还给发起人。';
        default:
          return poster ? '赏金已退还。' : '赏金已退还给发起人。';
      }
  }
}

type Reputation = components['schemas']['Reputation'];

/**
 * The prototype's 「接单条件：<领域>信誉 N，门槛 M，满足 / 不满足」 (CI-D-007 (4), owner 2026-12-26): shown to a
 * signed-in reader who could take the bounty, before taking (`open`, neither poster nor taker), for `mode=human`
 * with a threshold above 0. N is the reader's score in the claim's domain from the profile read at sign-in
 * (`UserMe.reputation`; a domain without an entry counts as 0). 满足 means N ≥ M, the rule of E50 (below the
 * threshold is refused). It is a hint: the server decides when the reader takes (E50), so a stale score only
 * changes the hint. Returns null when the line is not shown.
 */
export function takeCondition(
  d: BountyDetail,
  signedIn: boolean,
  reputation: readonly Reputation[] | undefined,
  domainLabel: string,
): string | null {
  const b = d.bounty;
  if (!signedIn || d.my_role !== 'other' || b.status !== 'open' || b.mode !== 'human') return null;
  if (b.min_reputation <= 0) return null;
  const score = reputation?.find((r) => r.domain === b.claim.domain)?.score ?? 0;
  const ok = score >= b.min_reputation;
  return `接单条件：${domainLabel}信誉 ${score}，门槛 ${b.min_reputation}，${ok ? '满足' : '不满足'}`;
}
