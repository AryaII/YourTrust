import { useEffect, useState } from 'react';
import type { Api } from '../api/http';
import type { Schemas } from '../api/types';

export type AiSummary = Schemas['AiSummary'];

/** CI-B-013 (2): automatic retries after a 503 with `Retry-After`, per request (the retry button starts again)… */
export const SUMMARY_MAX_RETRIES = 5;
/** …and never more often than once a second, whatever `Retry-After` says. */
export const SUMMARY_MIN_RETRY_MS = 1000;

export type SummaryStatus =
  | 'off' // not asked: no vote yet, a guest, or the server said 403 (E58)
  | 'loading'
  | 'generating' // 503 AI_UNAVAILABLE with Retry-After: being made, asked again after that many seconds
  | 'unavailable' // retries used up, a 503 without Retry-After (the model is down), or any other failure (E57)
  | 'ok';

export interface SummaryState {
  status: SummaryStatus;
  /** The last summary read for this claim; it stays on screen while a newer one is being made or cannot be had. */
  data?: AiSummary;
}

/**
 * The AI summary of one claim in the panel (FR-PL-3, spec 13.1), the same rules as the website's `useAiSummary`:
 * only after the caller's credibility vote (`enabled`), never for a guest. `generation` changes when the vote
 * changes, so the summary is asked again. `retry()` is the 「重试」 button: it starts again with a full set of
 * automatic retries.
 */
export function useAiSummary(
  api: Api,
  claimId: string,
  enabled: boolean,
  generation: number,
): SummaryState & { retry: () => void } {
  const [state, setState] = useState<SummaryState>({ status: 'off' });
  const [manual, setManual] = useState(0);

  useEffect(() => {
    if (!enabled) {
      setState({ status: 'off' });
      return;
    }
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let failures = 0;
    setState((s) => ({ status: 'loading', data: s.data }));
    const ask = async () => {
      const r = await api
        .GET('/api/v1/claims/{claim_id}/ai-summary', { path: { claim_id: claimId } })
        .catch(() => null);
      if (!live) return;
      if (r?.data) {
        setState({ status: 'ok', data: r.data });
        return;
      }
      const e = r?.error;
      if (e?.status === 403) {
        setState({ status: 'off' }); // E58: nothing is shown
        return;
      }
      const beingMade = e?.status === 503 && e.code === 'AI_UNAVAILABLE' && e.retryAfter !== undefined;
      if (beingMade && failures < SUMMARY_MAX_RETRIES) {
        failures += 1;
        setState((s) => ({ status: 'generating', data: s.data }));
        timer = setTimeout(() => void ask(), Math.max(SUMMARY_MIN_RETRY_MS, e.retryAfter! * 1000));
        return;
      }
      setState((s) => ({ status: 'unavailable', data: s.data }));
    };
    void ask();
    return () => {
      live = false;
      if (timer !== undefined) clearTimeout(timer);
    };
  }, [api, claimId, enabled, generation, manual]);

  return { ...state, retry: () => setManual((n) => n + 1) };
}
