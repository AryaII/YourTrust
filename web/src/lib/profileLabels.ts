import type { BountyStatus } from './bountyLabels';
import type { components } from '../api/schema';
import { DOMAIN_LABEL } from './claimLabels';

type Reputation = components['schemas']['Reputation'];

/**
 * 仲裁 in the header opens this own-only view (`?tab=arb`, 我担任仲裁员的案件): not in the tab row, because the
 * prototype's target screen (`ArbitrationPanel.dc.html`) is not in `docs/prototype/` (CI-C-017 (4)).
 */
export const ARB_VIEW = 'arb' as const;

/**
 * The tabs of the profile page, in the order of the prototype `docs/prototype/Profile.dc.html`. Only 「公开主页」 is
 * shown on another user's page or to a guest; the others are the owner's own (「仅自己可见」, FR-AC-7).
 */
export type ProfileTab =
  | 'pub'
  | 'created'
  | 'records'
  | 'favs'
  | 'notice'
  | 'mine'
  | 'shop'
  | typeof ARB_VIEW;

export const PROFILE_TABS: readonly { id: ProfileTab; label: string }[] = [
  { id: 'pub', label: '公开主页' },
  { id: 'created', label: '我发起的（仅自己可见）' },
  { id: 'records', label: '我的记录（仅自己可见）' },
  { id: 'favs', label: '我的收藏（仅自己可见）' },
  { id: 'notice', label: '通知（仅自己可见）' },
  { id: 'mine', label: '我的账户（仅自己可见）' },
  { id: 'shop', label: '积分商城（仅自己可见）' },
];

/** The tabs whose content is built now (CI-O-004); the others show one line 「即将开放」. */
export const BUILT_TABS: readonly ProfileTab[] = [
  'pub',
  'created',
  'records',
  'favs',
  'notice',
  'mine',
  'shop',
  ARB_VIEW,
];

export const SOON_TEXT = '即将开放';

/** `?tab=` of the address, own keys only; anything else is 「公开主页」. */
export function tabParam(raw: string | null, own: boolean): ProfileTab {
  if (!own || raw === null) return 'pub';
  if (raw === ARB_VIEW) return ARB_VIEW;
  return PROFILE_TABS.some((t) => t.id === raw) ? (raw as ProfileTab) : 'pub';
}

/**
 * 分领域核实信誉: one row per domain that has a score, highest first. A domain without an entry, or with 0 (the
 * floor, the same as no score), is not listed, as 我的核实信誉 of the hall does.
 */
export function scoredDomains(reputation: readonly Reputation[]): Reputation[] {
  return reputation.filter((r) => r.score > 0).sort((a, b) => b.score - a.score);
}

/**
 * The five steps of a bounty row (prototype: 待接单 → 进行中 → AI 初审 → 待验收 → 已结算; the end state is called
 * 已完成 in the contract, CI-D-007). The steps are the happy path only: 验收不通过 and 仲裁中 come after 待验收, so
 * they fill four steps; an ended bounty fills all five.
 */
export const PROFILE_FLOW: readonly BountyStatus[] = [
  'open',
  'in_progress',
  'ai_precheck',
  'pending_acceptance',
  'completed',
];

export const PROFILE_FLOW_TEXT = '待接单 → 进行中 → AI 初审 → 待验收 → 已完成';

const FILLED: Record<BountyStatus, number> = {
  open: 1,
  in_progress: 2,
  ai_precheck: 3,
  pending_acceptance: 4,
  rejected: 4,
  arbitrating: 4,
  completed: 5,
  refunded: 5,
  cancelled: 5,
};

/**
 * How many of the five steps are filled, and whether the bar is the muted one: a bounty that ended as 已退款 or
 * 已取消 did not reach 已完成, so its full bar is drawn muted (the row's 「当前：…」 names the state). The list
 * carries no timeline, so how far such a bounty got is not guessed.
 */
export function progressFill(status: BountyStatus): { filled: number; muted: boolean } {
  return { filled: FILLED[status], muted: status === 'refunded' || status === 'cancelled' };
}

/** `ArbitrationView.status` in words, for the rows of 我参与的仲裁 and 我担任仲裁员的案件; unknown values as sent. */
export const ARB_STATUS_LABEL: Record<string, string> = {
  accepted: '已受理',
  awaiting_statements: '陈述中',
  mediating: '调解中',
  deciding: '裁决中',
  closed: '已结案',
};

const CERT_LABEL: Record<string, string> = {
  real_name: '实名认证',
  domain: '领域认证',
  media: '媒体从业认证',
};

type CertDetail = NonNullable<components['schemas']['PublicProfile']['certification_details']>[number];

/**
 * 「认证：……」 of the header (CI-B-025 (2)): from `certification_details`, a domain certification with its domain
 * (「领域认证：健康」); the deprecated `certifications` only when a server does not send the details yet. An unknown
 * type is shown as sent; none is 「暂无」.
 */
export function certificationText(p: {
  certifications: readonly string[];
  certification_details?: readonly CertDetail[];
}): string {
  const items = p.certification_details
    ? p.certification_details.map((c) => {
        const label = CERT_LABEL[c.type] ?? c.type;
        return c.type === 'domain' && c.domain ? `${label}：${DOMAIN_LABEL[c.domain] ?? c.domain}` : label;
      })
    : p.certifications.map((t) => CERT_LABEL[t] ?? t);
  return `认证：${items.length ? items.join(' · ') : '暂无'}`;
}
