import type { components } from '../api/schema';

export type BountyStatus = components['schemas']['BountySummary']['status'];

/** Bounty states with the spec's names (spec 13.4 状态与权限; docs/state-machines.md). */
export const BOUNTY_STATUS_LABEL: Record<BountyStatus, string> = {
  open: '待接单',
  in_progress: '进行中',
  ai_precheck: 'AI 初审',
  pending_acceptance: '待验收',
  rejected: '验收不通过',
  arbitrating: '仲裁中',
  completed: '已完成',
  refunded: '已退款',
  cancelled: '已取消',
};

export const BOUNTY_STATUS_COLOR: Partial<Record<BountyStatus, string>> = {
  open: 'green',
  in_progress: 'blue',
  ai_precheck: 'purple',
  pending_acceptance: 'gold',
  rejected: 'red',
  arbitrating: 'volcano',
};

export const MODE_LABEL: Record<'human' | 'ai', string> = {
  human: '真人核实',
  ai: 'UTrust AI 核实',
};

/** Spec 13.4 悬赏卡片: a title over 40 characters ends with an ellipsis (code points, never a split pair). */
export const CARD_TITLE_MAX = 40;
export function cardTitle(title: string): string {
  const chars = Array.from(title);
  return chars.length > CARD_TITLE_MAX ? `${chars.slice(0, CARD_TITLE_MAX).join('')}…` : title;
}

/** The state chips of 悬赏广场 (prototype `Plaza.dc.html`), with the spec's state names. */
export const HALL_STATUS_CHIPS: readonly BountyStatus[] = [
  'open',
  'in_progress',
  'pending_acceptance',
  'completed',
];
/** The states the prototype has no chip for: a 「其他状态」 picker, since spec 13.4 filters by any state. */
export const HALL_OTHER_STATUSES: readonly BountyStatus[] = (
  Object.keys(BOUNTY_STATUS_LABEL) as BountyStatus[]
).filter((s) => !HALL_STATUS_CHIPS.includes(s));

const HOUR_MS = 60 * 60 * 1000;

/**
 * The time part of a hall row (prototype `Plaza.dc.html`): while a deadline runs (待接单, 进行中) how long is left,
 * in whole hours under 48 hours and in whole days from there, rounded down so it never promises more time than
 * there is; 「等待发起人验收」 while 待验收; nothing in the other states (the state tag says it).
 */
export function hallTimeText(status: BountyStatus, deadline: string, nowMs: number): string | null {
  if (status === 'pending_acceptance') return '等待发起人验收';
  if (status !== 'open' && status !== 'in_progress') return null;
  const left = new Date(deadline).getTime() - nowMs;
  if (Number.isNaN(left)) return null;
  if (left <= 0) return '已过截止时间';
  const hours = Math.floor(left / HOUR_MS);
  if (hours < 1) return '不到 1 小时截止';
  return hours < 48 ? `剩 ${hours} 小时截止` : `剩 ${Math.floor(hours / 24)} 天截止`;
}

/** Who verifies, and the reputation a human taker needs (FR-BT-3, spec 13.4 门槛). */
export function hallRuleText(mode: 'human' | 'ai', minReputation: number, domainLabel: string): string {
  if (mode === 'ai') return '由 UTrust AI 核实';
  return minReputation > 0 ? `由真人核实，需要 ${domainLabel} 领域信誉 ≥ ${minReputation}` : '由真人核实';
}

type AiProcess = components['schemas']['AiProcess'];

/** Why the UTrust AI verifier dropped a source (FR-BT-11), in the words of the owner's Update (2026-12-28, 2). */
export const DROP_REASON_LABEL: Record<AiProcess['sources_dropped'][number]['reason'], string> = {
  unreachable: '无法打开',
  irrelevant: '与问题无关',
  not_grounded: '内容对不上',
  duplicate: '重复',
  low_quality: '质量低',
};

/** How the verifier's run ended (`AiProcess.stopped_by`). */
export const STOPPED_BY_LABEL: Record<AiProcess['stopped_by'], string> = {
  finished: '正常完成',
  step_limit: '达到步数上限后停止',
  budget: '达到费用上限后停止',
  timeout: '超时停止',
};

/** A reason or an ending the page does not know yet (a server newer than this page) still reads as words. */
export const dropReasonText = (r: string) =>
  (DROP_REASON_LABEL as Record<string, string | undefined>)[r] ?? '其他原因';
export const stoppedByText = (s: string) =>
  (STOPPED_BY_LABEL as Record<string, string | undefined>)[s] ?? '已结束';

/** `sources_dropped` holds at most 20 entries (`maxItems`): a full list may have been cut. */
export const DROPPED_MAX = 20;

/**
 * How many sources were dropped (CI-C-018). `sources_dropped_total` when the server sends it (never below the
 * list's length); without it the list's length, and a full list (20) reads 「至少 20 个」.
 */
export function droppedCount(p: Pick<AiProcess, 'sources_dropped' | 'sources_dropped_total'>): {
  n: number;
  atLeast: boolean;
} {
  const listed = p.sources_dropped.length;
  if (typeof p.sources_dropped_total === 'number')
    return { n: Math.max(p.sources_dropped_total, listed), atLeast: false };
  return { n: listed, atLeast: listed >= DROPPED_MAX };
}

export function droppedText(p: Pick<AiProcess, 'sources_dropped' | 'sources_dropped_total'>): string {
  const { n, atLeast } = droppedCount(p);
  return atLeast ? `至少 ${n} 个` : `${n} 个`;
}

/** `duration_ms` in words: 「不到 1 秒」, 「42 秒」, 「2 分 5 秒」 (whole seconds, rounded down). */
export function durationText(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 1) return '不到 1 秒';
  if (s < 60) return `${s} 秒`;
  const rest = s % 60;
  return rest === 0 ? `${Math.floor(s / 60)} 分` : `${Math.floor(s / 60)} 分 ${rest} 秒`;
}
