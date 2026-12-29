import type { components } from '../api/schema';

type BountyDetail = components['schemas']['BountyDetail'];
type ServiceRating = components['schemas']['ServiceRating'];

/**
 * 互评 (FR-BT-8, CI-O-008), read from `BountyDetail` alone, as the description of `rateBounty` says:
 * - `none`: not a party, or the bounty is not completed (`rating_closes_at` null or absent, as on a server without
 *   FR-BT-8): no card.
 * - `open`: the window is open and the caller has not rated: the form.
 * - `rated`: the caller has rated (shown during the window and after it).
 * - `closed`: the window is over and the caller did not rate: no form.
 */
export type RatingState = 'none' | 'open' | 'rated' | 'closed';

export function ratingState(d: BountyDetail, now: number = Date.now()): RatingState {
  if (d.my_role === 'other' || d.bounty.status !== 'completed') return 'none';
  const closes = d.rating_closes_at ? Date.parse(d.rating_closes_at) : Number.NaN;
  if (d.my_rating) return 'rated';
  if (Number.isNaN(closes)) return 'none';
  return closes > now ? 'open' : 'closed';
}

/** Whether the window is still open (the other party may still rate, so a hidden rating may come). */
export function windowOpen(d: BountyDetail, now: number = Date.now()): boolean {
  const closes = d.rating_closes_at ? Date.parse(d.rating_closes_at) : Number.NaN;
  return !Number.isNaN(closes) && closes > now;
}

export const RATING_TITLE = '验收后评价回访';
/** The prototype's sentence after a rating; `stars` is 1 to 5. */
export const ratedText = (stars: number) => `已评价 ${stars} 星，谢谢反馈。`;
export const RATING_NEEDS_STAR = '请先打分';
export const RATING_COMMENT_MAX = 500;
/** Until the other party's rating may be seen (CI-O-008 (3)). */
export const THEIRS_HIDDEN = '对方的评价在双方都评价后，或评价期结束后显示。';
/** The window is closed and the other party sent nothing. */
export const THEIRS_NONE = '对方没有在评价期内评价。';
/** UTrust AI as taker rates nobody (`rateBounty`). */
export const AI_RATES_NOBODY = 'UTrust AI 不评价发起人。';

/** 「接单人：周记者」 / 「发起人：林同学」: who the caller rates. */
export function otherParty(d: BountyDetail): string {
  if (d.my_role === 'poster') return `接单人：${d.taker?.nickname ?? 'UTrust AI'}`;
  return `发起人：${d.bounty.poster.nickname}`;
}

/** 「4 星」 plus the comment when there is one. */
export function ratingLine(r: ServiceRating): string {
  return r.comment ? `${r.stars} 星：${r.comment}` : `${r.stars} 星`;
}

/** 服务评价 on the public profile: 「4.6 / 5（12 单）」, only when `count` is above 0 (absent = none). */
export function serviceRatingText(
  s: components['schemas']['ServiceRatingSummary'] | undefined,
): string | null {
  if (!s || s.count <= 0 || s.average === undefined) return null;
  return `${s.average.toFixed(1)} / 5（${s.count} 单）`;
}
