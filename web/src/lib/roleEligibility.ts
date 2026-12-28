import type { components } from '../api/schema';
import { DOMAIN_LABEL } from './claimLabels';

export type EligibilityDetail = components['schemas']['RoleEligibilityDetail'];
type RoleCondition = components['schemas']['RoleCondition'];

/** Query key prefix of `getRoleEligibility`; the user id follows. */
export const ELIGIBILITY_KEY = ['settings', 'eligibility'] as const;

/** The PRD's two reviewer conditions that wait for certification and moderation (CI-O-005 (1), deferred row 46). */
export const REVIEWER_POSTPONED = ['实名认证', '近 30 天无被删内容或限制账号'] as const;
export const MSG_POSTPONED = '认证功能上线后生效';

/**
 * One condition in words, with the numbers the server gives (CI-O-005 (2)): 「已开通评审员」,
 * 「领域信誉 ≥ 60，目前最高 70（健康）」, 「完成 5 次评审，目前 2 次」. An unknown requirement keeps its numbers.
 */
export function conditionText(c: RoleCondition): string {
  const now = (unit: string) => (c.current === undefined ? '' : `，目前 ${c.current}${unit}`);
  switch (c.requirement) {
    case 'reviewer':
      return '已开通评审员';
    case 'reputation': {
      const domain = c.domain ? `（${DOMAIN_LABEL[c.domain]}）` : '';
      const current = c.current === undefined ? '' : `，目前最高 ${c.current}${domain}`;
      return `领域信誉 ≥ ${c.required ?? '-'}${current}`;
    }
    case 'reviews':
      return `完成 ${c.required ?? '-'} 次评审${now(' 次')}`;
    default:
      return c.required === undefined ? '其他条件' : `其他条件：需要 ${c.required}${now('')}`;
  }
}
