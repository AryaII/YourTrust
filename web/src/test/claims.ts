import type { components } from '../api/schema';
import { USER } from './fetchMock';

type ClaimSummary = components['schemas']['ClaimSummary'];
type ClaimDetail = components['schemas']['ClaimDetail'];
type Evidence = components['schemas']['Evidence'];
type Comment = components['schemas']['Comment'];

/** Test data shaped like the contract (api/openapi.yaml). Ids are ULID-like. */
export const CLAIM_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9C01';
export const CREATOR = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9U01', nickname: '发起人甲' };

export function claim(n: number, over: Partial<ClaimSummary> = {}): ClaimSummary {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9C${String(n).padStart(2, '0')}`,
    title: `说法标题第 ${n} 条`,
    domain: 'health',
    status: 'normal',
    verdict_state: 'no_verdict',
    verdict: null,
    vote_count: 40 + n,
    evidence_count: n,
    comment_count: 2 * n,
    hot_score: 100 - n,
    last_activity_at: '2026-12-21T08:00:00Z',
    created_at: '2026-12-20T08:00:00Z',
    ...over,
  };
}

export function page<T>(items: T[], p = 1, hasMore = false, total: number | null = null) {
  return { items, page: p, page_size: 20, total, has_more: hasMore };
}

export function detail(over: Partial<ClaimDetail> = {}): ClaimDetail {
  return {
    claim: claim(1, { id: CLAIM_ID, title: '喝咖啡会导致骨质疏松', evidence_count: 2, comment_count: 1 }),
    creator: CREATOR,
    sources_count: 1,
    stats: null,
    my_votes: null,
    ai_summary_available: false,
    allowed_actions: [],
    ...over,
  };
}

export function evidence(n: number, over: Partial<Evidence> = {}): Evidence {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9E${String(n).padStart(2, '0')}`,
    claim_id: CLAIM_ID,
    author: { id: USER.id, nickname: USER.nickname },
    stance: 'support',
    body: `证据说明 ${n}`,
    source_url: `https://example.com/report/${n}`,
    materials: [],
    status: 'active',
    tips_total: 0,
    created_at: '2026-12-21T09:00:00Z',
    ...over,
  };
}

export function comment(n: number, over: Partial<Comment> = {}): Comment {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9M${String(n).padStart(2, '0')}`,
    claim_id: CLAIM_ID,
    user: { id: USER.id, nickname: USER.nickname },
    body: `评论内容 ${n}`,
    created_at: '2026-12-21T10:00:00Z',
    ...over,
  };
}
