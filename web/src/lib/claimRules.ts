import type { components } from '../api/schema';
import { checkUrlInput } from './urlInput';

type ClaimStats = components['schemas']['ClaimStats'];

/** The hot list holds the top 100 claims, 20 per page, so at most 5 pages (spec 13.2 热点首页). */
export const HOT_MAX_PAGE = 5;

/** `?page=` of a list: a positive integer, else 1; capped at `max`. */
export function pageParam(raw: string | null, max = Number.MAX_SAFE_INTEGER): number {
  const n = Number(raw);
  return Number.isInteger(n) && n >= 1 ? Math.min(n, max) : 1;
}

export type CredibilityShare = { credible: number; partly: number; notCredible: number; total: number };

/**
 * The credibility bar has three parts (CI-O-003): each count ÷ the sum of the three, 0 % each when the sum is 0.
 * `partly_credible_count` absent (an older server) counts as 0. Whole percentages that always add up to 100
 * (largest remainder). A part with at least one vote never shows 0 %, so no part shows 100 % while another has
 * votes: a percentage never contradicts the vote numbers beside it. Likes are not part of it.
 */
export function credibilityPercent(s: ClaimStats): CredibilityShare {
  const parts = [s.credible_count, s.partly_credible_count ?? 0, s.not_credible_count].map((n, order) => ({
    n: Math.max(0, n),
    order,
    pct: 0,
    rest: 0,
  }));
  const total = parts.reduce((sum, p) => sum + p.n, 0);
  if (total === 0) return { credible: 0, partly: 0, notCredible: 0, total };
  for (const p of parts) {
    p.pct = Math.floor((p.n * 100) / total);
    p.rest = (p.n * 100) % total;
  }
  let left = 100 - parts.reduce((sum, p) => sum + p.pct, 0); // 0, 1 or 2
  for (const p of [...parts].sort((a, b) => b.rest - a.rest || a.order - b.order)) {
    if (left === 0) break;
    p.pct++;
    left--;
  }
  // A part with votes that rounded down to 0 % takes 1 point from the largest part (at least 34 %).
  for (const p of parts) {
    if (p.n > 0 && p.pct === 0) {
      const largest = parts.reduce((a, b) => (b.pct > a.pct ? b : a));
      largest.pct--;
      p.pct = 1;
    }
  }
  const [credible, partly, notCredible] = parts.map((p) => p.pct) as [number, number, number];
  return { credible, partly, notCredible, total };
}

/**
 * Percentage of the like bar: `like_count` ÷ `participant_count`, the people who cast any vote on the claim
 * (CI-C-002 (1)). `null` when nobody has voted, so the page shows no number. It never reads the credibility
 * counts. A first vote of any kind by a new person does raise `participant_count`: that is the owner's chosen
 * base, not a coupling made here.
 */
export function likePercent(s: ClaimStats): number | null {
  if (s.participant_count <= 0) return null;
  if (s.like_count <= 0) return 0;
  if (s.like_count >= s.participant_count) return 100;
  // Some but not all liked: never show 0% next to 「1 人喜欢」 nor 100% while someone did not like it.
  return Math.min(99, Math.max(1, Math.round((s.like_count * 100) / s.participant_count)));
}

/**
 * The like bar (CI-O-002): `like_count` ÷ (`like_count` + `dislike_count`), 0 % when both are 0. The share is
 * kept within 1..99 while both counts are positive, so the % never contradicts the two numbers beside it.
 * `null` when the server sends no `dislike_count` (an older server): the page then shows the
 * `participant_count` bar of {@link likePercent}.
 */
export function likeShare(s: ClaimStats): { like: number; likes: number; dislikes: number } | null {
  if (typeof s.dislike_count !== 'number') return null;
  const likes = Math.max(0, s.like_count);
  const dislikes = Math.max(0, s.dislike_count);
  const total = likes + dislikes;
  let like: number;
  if (likes === 0) like = 0;
  else if (dislikes === 0) like = 100;
  else like = Math.min(99, Math.max(1, Math.round((likes * 100) / total)));
  return { like, likes, dislikes };
}

/** Length in characters (code points), as JSON Schema `maxLength` counts. */
export function charLength(s: string): number {
  return Array.from(s).length;
}

/** `searchClaims` `q` is at most 100 characters (api/openapi.yaml). */
export const MAX_KEYWORD_LENGTH = 100;

/** The first `max` characters (code points, so a surrogate pair is never split). */
export function firstChars(s: string, max: number): string {
  return Array.from(s).slice(0, max).join('');
}

export const TITLE_MIN = 5;
export const TITLE_MAX = 120;

/** Spec 13.2 说法标题: 5 to 120 characters (code points, as the server counts) after trimming. */
export function titleError(raw: string): string | null {
  const t = raw.trim();
  if (!t) return '请填写说法标题';
  const n = charLength(t);
  if (n < TITLE_MIN || n > TITLE_MAX) return `标题需要 ${TITLE_MIN} 到 ${TITLE_MAX} 个字`;
  return null;
}

/** Spec 13.2 网址（可选）: empty, or http/https and at most 2048 characters. */
export function sourceUrlError(raw: string): string | null {
  const t = raw.trim();
  if (!t) return null;
  const c = checkUrlInput(t);
  return c.ok ? null : c.message;
}

/** Link to the create-claim page, with the draft title and URL carried over. */
export function createClaimHref(draft: { title?: string; sourceUrl?: string } = {}): string {
  const p = new URLSearchParams();
  if (draft.title) p.set('title', draft.title);
  if (draft.sourceUrl) p.set('source_url', draft.sourceUrl);
  const q = p.toString();
  return q ? `/claims/new?${q}` : '/claims/new';
}
