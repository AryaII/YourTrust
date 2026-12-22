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
