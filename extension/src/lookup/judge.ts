import type { Api, UiError } from '../api/http';
import type { LookupCandidate, Schemas } from '../api/types';

export type JudgeRequest = Schemas['JudgeRequest'];
export type JudgeVerdict = NonNullable<Schemas['JudgeResponse']['verdict']>;

/** FR-PL-6: the AI looks at the first 3 candidates only. */
export const JUDGE_CANDIDATES = 3;
/**
 * The server waits 8 s for ai-service (`judgeSameClaim`); the panel gives up 2 s later, so a server timeout arrives
 * as `result: timeout` and only a lost answer ends here. Either way the button reads 「暂不可用」 (E15).
 */
export const JUDGE_TIMEOUT_MS = 10_000;

/** E15: AI timeout or budget used up. Manual confirmation is not affected. */
export const MSG_JUDGE_UNAVAILABLE = '暂不可用';
export const MSG_JUDGE_DIFFERENT = '都不是同一说法';
export const MSG_JUDGE_UNSURE = 'AI 无法确定，请自己判断';
export const judgeSameText = (n: number) => `可能是第 ${n} 条`;

export type JudgeOutcome =
  /** ok: `sameId` is set only for `same`, and only when it names one of the candidates that were sent. */
  | { kind: 'ok'; verdict: JudgeVerdict; sameId: string | null; reason: string | null }
  /** E15, and every answer that says "the AI could not be asked": 503, 5xx, network, no answer in time. */
  | { kind: 'unavailable'; result: 'timeout' | 'unavailable' }
  /**
   * A refusal the user can act on (400, 401 UNAUTHENTICATED after a failed refresh, 403 ACCOUNT_BANNED, 429): shown,
   * and the button can be used again.
   */
  | { kind: 'error'; error: UiError }
  /** 401 LOGIN_REQUIRED: the session hook has opened the login prompt; nothing is shown here. */
  | { kind: 'login' };

/**
 * The request for the candidates as the panel shows them (rank order): the first 3, with the lookup's title and
 * snippet, and the lookup's `url_hash` when it gave one (ai-service caches the answer by it, CI-B-022 (1)).
 */
export function judgeRequest(
  shown: readonly LookupCandidate[],
  page: { title?: string; snippet?: string; urlHash?: string | null },
): JudgeRequest {
  return {
    candidate_ids: shown.slice(0, JUDGE_CANDIDATES).map((c) => c.claim.id),
    ...(page.title ? { title: page.title } : {}),
    ...(page.snippet ? { snippet: page.snippet } : {}),
    ...(page.urlHash ? { url_hash: page.urlHash } : {}),
  };
}

/**
 * Calls `judgeSameClaim` and maps every answer to what the panel shows (FR-PL-6, E15, CI-D-011 (1)). The AI's answer
 * is advice: nothing is bound here.
 */
export async function runJudge(
  api: Api,
  body: JudgeRequest,
  limitMs = JUDGE_TIMEOUT_MS,
): Promise<JudgeOutcome> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<'late'>((resolve) => {
    timer = setTimeout(() => resolve('late'), limitMs);
  });
  const r = await Promise.race([api.POST('/api/v1/claims/lookup/judge', { body }), late]);
  clearTimeout(timer);
  if (r === 'late') return { kind: 'unavailable', result: 'timeout' };
  if (r.error) {
    const { code, status } = r.error;
    if (code === 'LOGIN_REQUIRED') return { kind: 'login' };
    if (code === 'NETWORK' || status === undefined || status >= 500)
      return { kind: 'unavailable', result: 'unavailable' };
    return { kind: 'error', error: r.error };
  }
  const d = r.data;
  if (d.result !== 'ok') return { kind: 'unavailable', result: d.result };
  const reason = d.reason?.trim() ? d.reason.trim() : null;
  const sameId = d.same_claim_id ?? null;
  // `verdict` is always present with ok (CI-D-011 (1)); a `same` that names no candidate that was sent, or an answer
  // without a verdict, cannot point at a row, so the user decides.
  if (d.verdict === 'same' && sameId !== null && body.candidate_ids.includes(sameId))
    return { kind: 'ok', verdict: 'same', sameId, reason };
  if (d.verdict === 'different') return { kind: 'ok', verdict: 'different', sameId: null, reason };
  return { kind: 'ok', verdict: 'unsure', sameId: null, reason };
}
