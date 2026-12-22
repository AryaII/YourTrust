import type { components } from '../api/schema';
import { CLAIM_ID } from './claims';

type BountySummary = components['schemas']['BountySummary'];
type BountyDetail = components['schemas']['BountyDetail'];
type LedgerEntryView = components['schemas']['LedgerEntryView'];
type TopupOrder = components['schemas']['TopupOrder'];

/** Test data shaped like the contract (api/openapi.yaml). */
export const BOUNTY_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9B01';
export const POSTER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9P01', nickname: '悬赏人乙' };

export function bounty(n: number, over: Partial<BountySummary> = {}): BountySummary {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9B${String(n).padStart(2, '0')}`,
    claim: { id: CLAIM_ID, title: `悬赏说法第 ${n} 条`, domain: 'health' },
    reward: 100 * n,
    mode: 'human',
    status: 'open',
    deadline: '2026-12-25T08:00:00Z',
    min_reputation: 20,
    poster: POSTER,
    created_at: '2026-12-22T08:00:00Z',
    ...over,
  };
}

export function bountyDetail(b: BountySummary): BountyDetail {
  return {
    bounty: b,
    my_role: 'poster',
    acceptance_criteria: '找到原始研究并说明样本量',
    taker: null,
    submissions: [],
    submission_count: 0,
    reject_reason: null,
    due_at: null,
    ai_precheck_skipped: false,
    timeline: [],
    arbitration_id: null,
    compensation_hold: b.mode === 'human' ? Math.floor((b.reward * 20) / 100) : 0,
    hold_state: b.mode === 'human' ? 'held' : 'none',
    allowed_actions: ['cancel'],
  };
}

export function ledgerEntry(n: number, over: Partial<LedgerEntryView> = {}): LedgerEntryView {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9L${String(n).padStart(2, '0')}`,
    txn_id: `01HZ8K3M5Q7R9T1V3X5Z7B9T${String(n).padStart(2, '0')}`,
    biz_type: 'topup',
    ref_type: 'topup_order',
    ref_id: `01HZ8K3M5Q7R9T1V3X5Z7B9O${String(n).padStart(2, '0')}`,
    account_kind: 'available',
    direction: 'credit',
    amount: 1000,
    description: `充值 ${n}`,
    created_at: '2026-12-22T09:00:00Z',
    ...over,
  };
}

export const ORDER_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9O01';

export function topupOrder(over: Partial<TopupOrder> = {}): TopupOrder {
  return {
    id: ORDER_ID,
    amount_cny: 100,
    points: 1000,
    status: 'pending',
    pay_url: `/mock-gateway/topup/${ORDER_ID}`,
    expires_at: '2026-12-22T10:30:00Z',
    ...over,
  };
}

type Submission = components['schemas']['Submission'];

export const TAKER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9K01', nickname: '接单人丙' };

export function submission(seq: number, over: Partial<Submission> = {}): Submission {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9S${String(seq).padStart(2, '0')}`,
    seq,
    evidence: [{ stance: 'support', body: `第 ${seq} 次的证据`, source_url: 'https://example.com/study' }],
    note: null,
    precheck_status: 'pending',
    precheck_reasons: [],
    created_at: '2026-12-23T08:00:00Z',
    ...over,
  };
}

/** A detail as one viewer sees it: `bountyDetail` with the bounty's state, the role and the allowed actions. */
export function viewOf(
  status: BountySummary['status'],
  my_role: BountyDetail['my_role'],
  allowed_actions: BountyDetail['allowed_actions'],
  over: Partial<BountyDetail> = {},
  b: Partial<BountySummary> = {},
): BountyDetail {
  return {
    ...bountyDetail(bounty(1, { status, ...b })),
    my_role,
    allowed_actions,
    taker: status === 'open' ? null : TAKER,
    ...over,
  };
}
