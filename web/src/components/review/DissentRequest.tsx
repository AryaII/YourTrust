import { Alert, Button, Popconfirm, Space, Typography } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { api, session } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import { useSession } from '../../auth/useSession';
import { useIntentKey } from '../../lib/intentKey';
import { assignedKey } from '../../lib/reviewRules';
import { formatTime } from '../../lib/time';

/** Shown after a 5xx or a network error: the key is kept, so pressing again cannot open a second case. */
export const DISSENT_UNKNOWN = '结果未知，请再按一次确认（同一个申请只会受理一次）';

export const DISSENT_CONFIRM =
  '申请后由 3 名仲裁员（不含本评审团和说法作者）裁决，裁决前说法的观察期暂停。你要在 48 小时内提交陈述，否则视为驳回。无论结果如何，说法都重新观察 48 小时。每个评审团只能申请一次，不涉及积分。确定申请？';

/**
 * 申请异议仲裁 (FR-RV-8, E63): the button of the lone reviewer of a 2:1 panel (supported vs refuted, either
 * direction). Shown only where the server says it would succeed now: `ReviewTask.can_request_arbitration` on the
 * review page, `request_review_arbitration` in the claim's `allowed_actions` on the claim page.
 *
 * - One request at a time; the `Idempotency-Key` is kept only when no definitive answer came (5xx, network error,
 *   `REQUEST_IN_PROGRESS`), so pressing again cannot open a second case (docs/conventions.md §6).
 * - 201: the page goes to the new case (`/arbitrations/:id`), where the applicant writes the statement, unless
 *   the reader has left the page meanwhile (then only the list and the claim are read again).
 * - The claim page has no case id (`ClaimDetail`), so after `ARBITRATION_ALREADY_REQUESTED` there it shows only the
 *   server's message; the review page's row links the case (CI-C-015).
 * - 4xx (E63 `DISSENT_WINDOW_CLOSED`, `ARBITRATION_ALREADY_REQUESTED`, `FORBIDDEN`, ...): the server's message,
 *   and the review list and the claim are read again, so the button goes away (or the case link appears); the
 *   message stays after the button has gone (`offered` false), so the parent keeps this component mounted.
 * - An answer that arrives after a sign-out or an account switch is dropped.
 */
export function DissentRequest({
  claimId,
  offered,
  dissentUntil,
}: {
  claimId: string;
  /** The server's word that the request would succeed now; false hides the button but keeps a refusal shown. */
  offered: boolean;
  dissentUntil?: string | null;
}) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const keys = useIntentKey();
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ owner: string | null; text: string } | null>(null);
  const owner = useSession().user?.id ?? null;
  // The current location, read when an answer arrives; null once this box is gone.
  const location = useLocation();
  const here = useRef<string | null>(location.key);
  useEffect(() => {
    here.current = location.key;
    return () => {
      here.current = null;
    };
  }, [location.key]);

  const reread = () => {
    void qc.invalidateQueries({ queryKey: assignedKey });
    void qc.invalidateQueries({ queryKey: ['claims', claimId] });
  };

  const request = async () => {
    if (inFlight.current) return;
    const by = session.getState().user?.id ?? null;
    const same = () => (session.getState().user?.id ?? null) === by;
    const from = here.current;
    inFlight.current = true;
    setBusy(true);
    setError(null);
    try {
      const r = await api.POST('/api/v1/claims/{claim_id}/review-arbitration', {
        params: {
          path: { claim_id: claimId },
          header: { 'Idempotency-Key': keys.keyFor({ by, claimId }) },
        },
      });
      if (!same()) return;
      if (r.data !== undefined) {
        keys.done();
        reread();
        // Only from the page the reader pressed on (review 1): a reader who went elsewhere stays there.
        if (here.current === from) navigate(`/arbitrations/${r.data.id}`);
        return;
      }
      const e = toUiError(r.error, r.response);
      const status = e.status ?? r.response.status;
      if (status >= 500 || e.code === 'REQUEST_IN_PROGRESS') {
        setError({ owner: by, text: `${errorText(e)}。${DISSENT_UNKNOWN}` });
        return;
      }
      keys.done();
      if (status === 403 || status === 404 || status === 409) reread();
      setError({ owner: by, text: errorText(e) });
    } catch {
      if (same()) setError({ owner: by, text: `${networkError().message}。${DISSENT_UNKNOWN}` });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  const shown = error && error.owner === owner ? error : null;
  if (!offered && !shown) return null;
  return (
    <Space direction="vertical" size={6} style={{ width: '100%' }} data-testid="dissent-request">
      {offered && (
        <>
          <Typography.Text type="secondary">
            {dissentUntil
              ? `这次评审是 2:1，你是唯一持不同结论的评审员，可以在 ${formatTime(dissentUntil)} 前申请异议仲裁。`
              : '这次评审是 2:1，你是唯一持不同结论的评审员，可以申请异议仲裁。'}
          </Typography.Text>
          <Popconfirm
            title={<div style={{ maxWidth: 320 }}>{DISSENT_CONFIRM}</div>}
            okText="确定申请"
            cancelText="再想想"
            disabled={busy}
            onConfirm={() => void request()}
          >
            <Button loading={busy} style={{ alignSelf: 'flex-start' }}>
              申请异议仲裁
            </Button>
          </Popconfirm>
        </>
      )}
      {shown && <Alert type="error" showIcon message={shown.text} data-testid="dissent-error" />}
    </Space>
  );
}
