import type { components } from '../api/schema';

export type Domain = components['schemas']['Domain'];
export type ClaimSummary = components['schemas']['ClaimSummary'];

/** Domain list of spec 13.2 (9 values), labels from the `Domain` enum description. Order is the spec's order. */
export const DOMAIN_LABEL: Record<Domain, string> = {
  livelihood: '民生',
  health: '健康',
  technology: '科技',
  finance: '财经',
  education: '教育',
  culture_sports: '文体',
  politics: '政治',
  rule_of_law: '法治',
  other: '其他',
};

/** Claim verdict states (docs/state-machines.md; spec 13.2 状态表). */
export const VERDICT_STATE_LABEL: Record<ClaimSummary['verdict_state'], string> = {
  no_verdict: '尚无定论',
  in_review: '评审中',
  provisional: '暂定',
  final: '定论',
};

export type Credibility = NonNullable<components['schemas']['MyVotes']['credibility']>;

/** The three credibility values (CI-O-003), in the order of the prototype: 可信, 部分可信, 不可信. */
export const CREDIBILITY_LEVELS: readonly { value: Credibility; label: string }[] = [
  { value: 'credible', label: '可信' },
  { value: 'partly_credible', label: '部分可信' },
  { value: 'not_credible', label: '不可信' },
];

export const CREDIBILITY_LABEL: Record<Credibility, string> = {
  credible: '可信',
  partly_credible: '部分可信',
  not_credible: '不可信',
};

export const VERDICT_LABEL: Record<NonNullable<ClaimSummary['verdict']>, string> = {
  supported: '属实',
  refuted: '不实',
};

/** One line for a claim's state: 「暂定：属实」, 「尚无定论」. */
export function verdictText(c: Pick<ClaimSummary, 'verdict_state' | 'verdict'>): string {
  const state = VERDICT_STATE_LABEL[c.verdict_state];
  return c.verdict && c.verdict_state !== 'no_verdict' ? `${state}：${VERDICT_LABEL[c.verdict]}` : state;
}
