import { useQuery } from '@tanstack/react-query';
import { api } from '../../api/client';
import { asUiError, unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { useSession } from '../../auth/useSession';

type ClaimDetail = components['schemas']['ClaimDetail'];

/** CI-B-013 (2): automatic retries after a 503 with `Retry-After`, per request (the retry button starts again)… */
const MAX_RETRIES = 5;
/** …and never more often than once a second, whatever `Retry-After` says. */
const MIN_RETRY_MS = 1000;

/**
 * A 503 `AI_UNAVAILABLE` with `Retry-After` means "being made, ask again in N seconds" (the first reader after
 * a vote always gets it). Without the header the model is down; any other failure will not change on its own.
 */
export function isBeingMade(error: unknown): boolean {
  if (error === null || error === undefined) return false;
  const e = asUiError(error);
  return e.status === 503 && e.code === 'AI_UNAVAILABLE' && e.retryAfter !== undefined;
}

function retry(failures: number, error: unknown): boolean {
  return isBeingMade(error) && failures < MAX_RETRIES;
}

function retryDelay(_failures: number, error: unknown): number {
  return Math.max(MIN_RETRY_MS, (asUiError(error).retryAfter ?? 0) * 1000);
}

/**
 * The AI summary query (FR-PL-3, spec 13.1): only after the caller's credibility vote. Before that (and for every
 * guest) nothing is requested (E58). While the server makes the summary (503 `AI_UNAVAILABLE` with `Retry-After`)
 * it asks again after that many seconds (at least 1), at most MAX_RETRIES times (CI-B-013 (2)). The claim page
 * holds the query, because the evidence list shows the numbers of the summary's references too (CI-C-008 (9)).
 */
export function useAiSummary(claimId: string, detail: ClaimDetail | undefined) {
  const { status } = useSession();
  // A guest never asks: the endpoint needs a token, and a 401 would open the login prompt.
  const voted =
    detail !== undefined &&
    status === 'user' &&
    (Boolean(detail.my_votes?.credibility) || detail.ai_summary_available);
  const q = useQuery({
    queryKey: ['claims', claimId, 'ai-summary'],
    queryFn: () =>
      unwrap(api.GET('/api/v1/claims/{claim_id}/ai-summary', { params: { path: { claim_id: claimId } } })),
    enabled: voted,
    retry,
    retryDelay,
    staleTime: 60_000,
  });
  return { voted, q };
}

export type AiSummaryQuery = ReturnType<typeof useAiSummary>;
