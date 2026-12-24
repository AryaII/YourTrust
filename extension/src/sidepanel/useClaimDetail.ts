import { useCallback, useEffect, useState } from 'react';
import type { Api } from '../api/http';
import type { Schemas } from '../api/types';

export type ClaimDetail = Schemas['ClaimDetail'];
export type MyVotes = Schemas['MyVotes'];

export type DetailState =
  | { kind: 'none' } // a guest: nothing is read (FR-AC-8)
  | { kind: 'loading' }
  | { kind: 'missing' } // the claim could not be read
  | { kind: 'ok'; detail: ClaimDetail };

/**
 * `getClaim` for one opened card of a signed-in user: the own votes, `allowed_actions`, the creator and
 * `ai_summary_available`. One read per card serves the vote rows, the AI summary and the links. `setVotes` puts the
 * answer of a vote into the detail; a caller must drop answers from before a user or claim change itself.
 */
export function useClaimDetail(api: Api, claimId: string, userId: string | null) {
  const [state, setState] = useState<DetailState>({ kind: userId ? 'loading' : 'none' });

  useEffect(() => {
    if (!userId) {
      setState({ kind: 'none' });
      return;
    }
    setState({ kind: 'loading' });
    let live = true;
    api
      .GET('/api/v1/claims/{claim_id}', { path: { claim_id: claimId } })
      .then((r) => {
        if (live) setState(r.error ? { kind: 'missing' } : { kind: 'ok', detail: r.data });
      })
      .catch(() => {
        if (live) setState({ kind: 'missing' });
      });
    return () => {
      live = false;
    };
  }, [api, claimId, userId]);

  const setVotes = useCallback(
    (votes: MyVotes) =>
      setState((s) => (s.kind === 'ok' ? { kind: 'ok', detail: { ...s.detail, my_votes: votes } } : s)),
    [],
  );

  return [state, setVotes] as const;
}
