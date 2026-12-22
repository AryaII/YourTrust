import type { ClaimSummary, Evidence, LookupCandidate, Schemas } from '../api/types';

/** Same labels as web/src/lib/claimLabels.ts (spec 13.2). */
export const DOMAIN_LABEL: Record<Schemas['Domain'], string> = {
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

export const VERDICT_STATE_LABEL: Record<ClaimSummary['verdict_state'], string> = {
  no_verdict: '尚无定论',
  in_review: '评审中',
  provisional: '暂定',
  final: '定论',
};

export const VERDICT_LABEL: Record<NonNullable<ClaimSummary['verdict']>, string> = {
  supported: '属实',
  refuted: '不实',
};

export function verdictText(c: Pick<ClaimSummary, 'verdict_state' | 'verdict'>): string {
  const state = VERDICT_STATE_LABEL[c.verdict_state];
  return c.verdict && c.verdict_state !== 'no_verdict' ? `${state}：${VERDICT_LABEL[c.verdict]}` : state;
}

export const STANCE_LABEL: Record<Evidence['stance'], string> = { support: '支持', refute: '反驳' };

/** 13.1: every candidate names its basis. */
export const BASIS_LABEL: Record<LookupCandidate['basis'], string> = {
  title: '标题相似',
  snippet: '片段相似',
};

/** 13.1: a card title longer than 40 characters is cut with an ellipsis. */
export const CARD_TITLE_MAX = 40;
export function cardTitle(title: string): string {
  const chars = Array.from(title);
  return chars.length > CARD_TITLE_MAX ? `${chars.slice(0, CARD_TITLE_MAX).join('')}…` : title;
}

export function isHttpUrl(s: string | null | undefined): s is string {
  return !!s && /^https?:\/\//i.test(s);
}
