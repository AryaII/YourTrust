import type { components } from '../api/schema';
import { BOUNTY_ID } from './bounties';

type ArbitrationView = components['schemas']['ArbitrationView'];
type ArbMember = components['schemas']['ArbMember'];

export const ARB_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9A01';

export function member(nickname: string, over: Partial<ArbMember> = {}): ArbMember {
  return { nickname, status: 'active', voted: false, vote: null, reason: null, ...over };
}

export const MEMBERS = [member('仲裁员甲'), member('仲裁员乙'), member('仲裁员丙')];

/** A bounty case seen by its taker, waiting for statements (A2 done); override per test. */
export function arbitration(over: Partial<ArbitrationView> = {}): ArbitrationView {
  return {
    id: ARB_ID,
    kind: 'bounty',
    bounty_id: BOUNTY_ID,
    claim_id: null,
    status: 'awaiting_statements',
    round: 0,
    my_role: 'taker',
    due_at: '2026-12-26T02:00:00Z',
    rounds: [],
    members: MEMBERS,
    applicant_statement: null,
    respondent_statement: null,
    applicant_defaulted: false,
    respondent_defaulted: false,
    outcome: null,
    closed_by: null,
    compensation_hold: 40,
    compensation: 0,
    dissent_decision: null,
    allowed_actions: [],
    ...over,
  };
}
