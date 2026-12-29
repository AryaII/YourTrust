import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useRef, useState } from 'react';
import { api } from '../../api/client';
import { errorText, networkError, toUiError, type UiError } from '../../api/errors';
import type { components } from '../../api/schema';
import { reputationShortfall } from '../../lib/bountyRules';
import { useIntentKey } from '../../lib/intentKey';

type SubmitRequest = components['schemas']['SubmitRequest'];
type RatingRequest = components['schemas']['RatingRequest'];

export type BountyAction =
  | { kind: 'take' }
  | { kind: 'cancel' }
  | { kind: 'accept' }
  | { kind: 'reject'; body: { reason: string } }
  | { kind: 'accept_result' }
  | { kind: 'request_arbitration' }
  | { kind: 'submit'; body: SubmitRequest }
  | { kind: 'rate'; body: RatingRequest };

export type ActionKind = BountyAction['kind'];

export interface ActionFailure {
  error: UiError;
  /** The text to show: the server message, or for E50 how many points are missing. */
  text: string;
}

export type ActionResult = { ok: true } | { ok: false; failure: ActionFailure };

/** Bounty detail query key; every action re-reads it. */
export const bountyKey = (id: string) => ['bounties', id, 'detail'] as const;

/**
 * Runs one bounty action (take, cancel, submit, accept, reject, accept result, request arbitration, rate) with an
 * `Idempotency-Key` (docs/conventions.md §6) and one request at a time: a second click while one is in flight
 * sends nothing.
 *
 * The key is kept for a retry only when no definitive answer came (network error, 5xx, `REQUEST_IN_PROGRESS`),
 * so the retry can never act twice. A definitive answer (success, or a 4xx such as E51) ends the intent: the
 * server stores the answer under its key, and a later click is a new intent that must not get the old answer
 * replayed.
 *
 * After a success, a 404 or any 409 (E49 「已被接走」, E53, E55: the other side or the 48-hour job came first) the
 * bounty is read again, so the page shows the state that won. A success also re-reads the hall and the wallet,
 * since most actions move points.
 */
export function useBountyAction(bountyId: string) {
  const qc = useQueryClient();
  const keys = useIntentKey();
  const inFlight = useRef(false);
  const [busy, setBusy] = useState<ActionKind | null>(null);

  const run = useCallback(
    async (action: BountyAction): Promise<ActionResult> => {
      if (inFlight.current) return { ok: false, failure: busyFailure() };
      inFlight.current = true;
      setBusy(action.kind);
      const key = keys.keyFor({ action: action.kind, body: 'body' in action ? action.body : null });
      const params = { path: { bounty_id: bountyId }, header: { 'Idempotency-Key': key } };
      try {
        let r: { data?: unknown; error?: unknown; response: Response };
        switch (action.kind) {
          case 'take':
            r = await api.POST('/api/v1/bounties/{bounty_id}/take', { params });
            break;
          case 'cancel':
            r = await api.POST('/api/v1/bounties/{bounty_id}/cancel', { params });
            break;
          case 'accept':
            r = await api.POST('/api/v1/bounties/{bounty_id}/accept', { params });
            break;
          case 'reject':
            r = await api.POST('/api/v1/bounties/{bounty_id}/reject', { params, body: action.body });
            break;
          case 'accept_result':
            r = await api.POST('/api/v1/bounties/{bounty_id}/accept-result', { params });
            break;
          case 'request_arbitration':
            r = await api.POST('/api/v1/bounties/{bounty_id}/arbitration', { params });
            break;
          case 'submit':
            r = await api.POST('/api/v1/bounties/{bounty_id}/submit', { params, body: action.body });
            break;
          case 'rate':
            r = await api.POST('/api/v1/bounties/{bounty_id}/ratings', { params, body: action.body });
            break;
        }
        if (r.data !== undefined) {
          keys.done();
          // `['bounties']` covers this detail (`bountyKey`) and the hall lists.
          void qc.invalidateQueries({ queryKey: ['bounties'] });
          void qc.invalidateQueries({ queryKey: ['wallet'] });
          return { ok: true };
        }
        const error = toUiError(r.error, r.response);
        const status = r.response.status;
        if (status < 500 && error.code !== 'REQUEST_IN_PROGRESS') keys.done();
        // The hall lists too (`['bounties']` covers `bountyKey`): a 409 means this bounty's state changed.
        if (status === 409 || status === 404) void qc.invalidateQueries({ queryKey: ['bounties'] });
        const details = (r.error as { details?: unknown } | undefined)?.details;
        const text =
          (error.code === 'REPUTATION_TOO_LOW' ? reputationShortfall(details) : null) ?? errorText(error);
        return { ok: false, failure: { error, text } };
      } catch {
        const error = networkError();
        return { ok: false, failure: { error, text: error.message } };
      } finally {
        inFlight.current = false;
        setBusy(null);
      }
    },
    [bountyId, keys, qc],
  );

  return { run, busy };
}

function busyFailure(): ActionFailure {
  return {
    error: { code: 'REQUEST_IN_PROGRESS', message: '请求正在处理，请稍候', fields: [] },
    text: '',
  };
}
