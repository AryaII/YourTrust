import type { components } from '../api/schema';
import { charLength } from './claimRules';

export type ReviewDecision = components['schemas']['ReviewVoteRequest']['decision'];

/** `ReviewVoteRequest.reason`: 10 to 500 characters after trimming (code points, as the server counts). */
export const REASON_MIN = 10;
export const REASON_MAX = 500;

/**
 * The three choices of the review page, in the order of the criterion line above them (CI-B-018 (3)). The words
 * match the claim page's 评审记录 (`DECISION_LABEL`), so a reviewer reads the same word in both places.
 */
export const DECISIONS: readonly { value: ReviewDecision; label: string }[] = [
  { value: 'supported', label: '属实' },
  { value: 'refuted', label: '不实' },
  { value: 'insufficient', label: '证据不足' },
];

/**
 * The criterion reviewers judge by (CI-B-018 (3): the exact words are agent C's). It names the C1 condition of
 * FR-RV-3 (an authoritative first-hand source and at least 2 independent pieces of evidence).
 */
export const REVIEW_CRITERION =
  '评审标准：有权威一手来源，且至少 2 条独立证据指向同一结论时，选「属实」或「不实」；否则选「证据不足」。';

/** The page check before `voteReview`; null when the server would accept it (it checks again). */
export function decisionError(d: ReviewDecision | null): string | null {
  return d ? null : '请选择结论';
}

export function reasonError(raw: string): string | null {
  const n = charLength(raw.trim());
  if (n === 0) return '请写明评审理由';
  if (n < REASON_MIN || n > REASON_MAX) return `评审理由须为 ${REASON_MIN} 到 ${REASON_MAX} 个字`;
  return null;
}

export interface ReviewDraft {
  decision: ReviewDecision | null;
  reason: string;
}

/**
 * The drafts and the `Idempotency-Key`s of one user's review tasks, kept by the page so that switching to another
 * task and back keeps both (conventions §6: the same task, choice and reason reuse the key until a definitive
 * answer, so a retry after an unknown result replays it instead of getting 409). One store per signed-in user.
 */
export class ReviewDrafts {
  private drafts = new Map<string, ReviewDraft>();
  private keys = new Map<string, { body: string; key: string }>();

  constructor(private readonly newKey: () => string) {}

  get(taskId: string): ReviewDraft {
    return this.drafts.get(taskId) ?? { decision: null, reason: '' };
  }

  set(taskId: string, d: ReviewDraft): void {
    this.drafts.set(taskId, d);
  }

  keyFor(taskId: string, body: unknown): string {
    const text = JSON.stringify(body);
    const cur = this.keys.get(taskId);
    if (cur?.body === text) return cur.key;
    const key = this.newKey();
    this.keys.set(taskId, { body: text, key });
    return key;
  }

  /** A definitive answer: the intent is over (and after a success the draft too). */
  done(taskId: string, voted = false): void {
    this.keys.delete(taskId);
    if (voted) this.drafts.delete(taskId);
  }
}

/** Every list of my review tasks (`listAssignedReviews`, open and closed, any page). */
export const assignedKey = ['reviews', 'assigned'] as const;

/** The panel rule (FR-RV-1, FR-RV-3 C2/C3) and hidden votes, under the title (prototype 「评审组：……」). */
export const PANEL_RULE =
  '评审组共 3 人，各自独立投票，评审结束前互不可见。三票投完后，有两人选同一结论（属实或不实）就形成暂定结论，否则保持「尚无定论」。';
