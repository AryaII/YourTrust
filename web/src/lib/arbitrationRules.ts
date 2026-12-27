import type { components } from '../api/schema';
import { charLength } from './claimRules';

export type ArbitrationView = components['schemas']['ArbitrationView'];
export type ArbMember = components['schemas']['ArbMember'];
export type ArbRound = components['schemas']['ArbRound'];
export type ArbVote = components['schemas']['ArbVoteRequest']['vote'];
type Status = ArbitrationView['status'];

export const arbitrationKey = (id: string) => ['arbitrations', id] as const;

/** `StatementRequest.text` 10–2000, `ArbVoteRequest.reason` 10–1000, `RecuseRequest.reason` 5–500 (trimmed, code points). */
export const STATEMENT = { min: 10, max: 2000, empty: '请写下你的陈述', name: '陈述' } as const;
export const VOTE_REASON = { min: 10, max: 1000, empty: '请写明裁决理由', name: '裁决理由' } as const;
export const RECUSE_REASON = { min: 5, max: 500, empty: '请说明回避原因', name: '回避原因' } as const;
export type TextRule = { min: number; max: number; empty: string; name: string };

/** The page check before sending; null when the server would accept the length (it checks again). */
export function textError(raw: string, rule: TextRule): string | null {
  const n = charLength(raw.trim());
  if (n === 0) return rule.empty;
  if (n < rule.min || n > rule.max) return `${rule.name}须为 ${rule.min} 到 ${rule.max} 个字`;
  return null;
}

export const KIND_LABEL: Record<ArbitrationView['kind'], string> = {
  bounty: '悬赏仲裁',
  review: '评审异议仲裁',
};

export const ROLE_LABEL: Record<ArbitrationView['my_role'], string> = {
  poster: '发起人',
  taker: '接单人',
  dissenter: '异议评审员（申请人）',
  arbitrator: '仲裁员',
};

/** The steps of the case (state machine §2); kind `review` has no mediation (§2.1). */
export function steps(kind: ArbitrationView['kind']): { status: Status; title: string }[] {
  return [
    { status: 'accepted', title: '已受理' },
    { status: 'awaiting_statements', title: kind === 'bounty' ? '双方陈述' : '申请人陈述' },
    ...(kind === 'bounty' ? [{ status: 'mediating' as const, title: '调解' }] : []),
    { status: 'deciding', title: '仲裁组裁决' },
    { status: 'closed', title: '已结案' },
  ];
}

/** What the deadline of the current step means (A3d/R3d E7/E64, A4 E8). */
export function deadlineNote(v: Pick<ArbitrationView, 'status' | 'kind'>): string {
  if (v.status === 'awaiting_statements')
    return v.kind === 'bounty'
      ? '到期没提交陈述的一方视为败诉，自动结案，不再调解'
      : '到期没提交陈述视为败诉，异议被驳回';
  if (v.status === 'mediating') return '到期没有回应视为接受本次调解方案';
  if (v.status === 'deciding') return '仲裁员投票期限';
  return '';
}

/** The rules box, per kind (FR-AR-1…5, CI-022; FR-RV-8). */
export const RULES: Record<ArbitrationView['kind'], string> = {
  bounty:
    '① 双方各提交一次陈述；48 小时内没提交的一方视为败诉，自动结案。② 调解最多 3 次，接单人分得赏金的 70%、60%、50%，任一方接受即按该比例结案；48 小时没回应视为接受。③ 3 次调解都被双方拒绝后，由 3 名仲裁员裁决，2 票一致结案。④ 发起人败诉且双方都没有接受调解时，从发布悬赏时冻结的订单费 20% 中支付补偿：10% 给接单人，9% 由 3 位仲裁员平分，1% 归平台；其他结果下冻结额退回发起人。',
  review:
    '① 只有申请人提交陈述；48 小时内没提交视为败诉，异议被驳回。② 没有调解、没有补偿，不涉及任何积分。③ 3 名仲裁员 2 票一致：支持异议则说法改判为申请人的结论，驳回异议则原结论不变，两种结果都重新观察 48 小时；仲裁期间观察期暂停。',
};

export const VOTE_CHOICES: Record<ArbitrationView['kind'], { value: ArbVote; label: string }[]> = {
  bounty: [
    { value: 'taker', label: '支持接单人' },
    { value: 'poster', label: '支持发起人' },
  ],
  review: [
    { value: 'uphold', label: '支持异议' },
    { value: 'dismiss', label: '驳回异议' },
  ],
};

export const VOTE_LABEL: Record<ArbVote, string> = {
  taker: '支持接单人',
  poster: '支持发起人',
  uphold: '支持异议',
  dismiss: '驳回异议',
};

const DECISION: Record<'supported' | 'refuted', string> = { supported: '属实', refuted: '不实' };

/** The current mediation round (`round` n of `rounds`), or null. */
export function currentRound(v: Pick<ArbitrationView, 'round' | 'rounds'>): ArbRound | null {
  return v.rounds.find((r) => r.n === v.round) ?? null;
}

export const ratioText = (ratio: number) => `接单人分得赏金的 ${ratio}%，发起人取回 ${100 - ratio}%`;

/** The result line of a closed case, from `outcome`, `closed_by` and the default flags. Empty while open. */
export function outcomeText(v: ArbitrationView): string {
  if (v.status !== 'closed' || !v.outcome) return '';
  const byDefault = v.closed_by === 'default';
  switch (v.outcome) {
    case 'taker': {
      const head = byDefault ? '发起人没有在期限内提交陈述，视为败诉。' : '仲裁组裁决支持接单人。';
      const comp =
        v.compensation > 0
          ? `从冻结的订单费 20% 中支付补偿 ${v.compensation} 积分（接单人、3 位仲裁员和平台按比例分得）。`
          : '';
      return `${head}赏金结算给接单人。${comp}`;
    }
    case 'poster': {
      const head = !byDefault
        ? '仲裁组裁决支持发起人。'
        : v.applicant_defaulted && v.respondent_defaulted
          ? '双方都没有在期限内提交陈述，按接单人败诉处理。'
          : '接单人没有在期限内提交陈述，视为败诉。';
      return `${head}赏金退还发起人，冻结的补偿金解冻，不收补偿。`;
    }
    case 'mediated': {
      const r = currentRound(v);
      return `按第 ${v.round} 次调解方案结案${r ? `：${ratioText(r.ratio)}` : ''}。双方信誉不受影响，不收补偿，冻结的补偿金解冻。`;
    }
    case 'upheld':
      return `异议成立：说法改判为「${v.dissent_decision ? DECISION[v.dissent_decision] : '申请人的结论'}」，重新观察 48 小时。`;
    case 'dismissed':
      return `${byDefault ? '申请人没有在期限内提交陈述，视为败诉。' : ''}异议被驳回：原结论不变，重新观察 48 小时。`;
  }
}
