import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Typography } from 'antd';
import { NETWORK_MESSAGE, errorText, type Api, type UiError } from '../api/http';
import type { Credibility } from '../api/types';
import type { SessionState } from '../auth/session';
import { CREDIBILITY_LABEL, CREDIBILITY_LEVELS } from './labels';
import type { DetailState, MyVotes } from './useClaimDetail';

type Intent = Credibility | 'like' | 'dislike' | 'unlike';

const isCredibility = (i: Intent): i is Credibility => i !== 'like' && i !== 'dislike' && i !== 'unlike';

const ROW = { display: 'flex', gap: 8, alignItems: 'center' } as const;

/**
 * The two vote rows of an opened claim card (prototype `Main.dc.html`, 已匹配): 「你觉得它是真的吗？」 with
 * 可信, 部分可信, 不可信 (CI-O-003), and 「喜欢这篇内容吗？」 with 喜欢 and 不喜欢 (CI-O-002). No vote numbers and no
 * percentages, before or after a vote (FR-PL-2).
 *
 * A guest gets the login prompt (trigger `vote`, FR-AC-8) and nothing is sent. A signed-in user's votes and
 * `allowed_actions` come from `getClaim` (`detail`): the rows are offered only when `vote` is allowed; the creator
 * gets a note instead of the credibility buttons (CI-B-003 (1)) and can still like. Pressing the active 喜欢 or
 * 不喜欢 removes it (`removeLike`); pressing the other replaces it. A vote goes out with an `Idempotency-Key` kept for
 * the same request body until it succeeds (one slot, as the website's `useIntentKey`), so a retry after a lost
 * answer is the same request and a change is never a replay. One vote at a time: every button is disabled from the
 * click until the answer; the credibility value already chosen sends nothing. An answer that comes back after a
 * sign-out, an account switch or for another claim is dropped.
 */
export function VoteRows({
  api,
  claimId,
  auth,
  detail,
  onVotes,
  onLoginPrompt,
}: {
  api: Api;
  claimId: string;
  auth: SessionState;
  detail: DetailState;
  /** The server's answer to a vote; `credibility` is true when the credibility vote changed. */
  onVotes: (votes: MyVotes, credibility: boolean) => void;
  onLoginPrompt: () => void;
}) {
  const [busy, setBusy] = useState<Intent | null>(null);
  const [error, setError] = useState<UiError | null>(null);
  const inFlight = useRef(false);
  const slot = useRef<{ body: string; key: string } | null>(null);
  const epoch = useRef(0);
  const userId = auth.status === 'user' ? auth.user.id : null;

  useEffect(() => {
    epoch.current += 1;
    inFlight.current = false;
    slot.current = null;
    setBusy(null);
    setError(null);
  }, [claimId, userId]);

  if (detail.kind === 'missing') return null;
  const d = detail.kind === 'ok' ? detail.detail : null;
  if (d && !(d.allowed_actions ?? []).includes('vote')) return null;
  const creator = d !== null && d.creator.id === userId;
  const mine: MyVotes = d?.my_votes ?? { like: false, credibility: null };
  const current = mine.credibility ?? null;
  const liked = mine.like;
  // An older server sends no `dislike`; the contract says the two are never both true.
  const disliked = !liked && mine.dislike === true;
  // While the session is restored, or the claim is read, nobody knows the current votes yet.
  const waiting = auth.status === 'loading' || (auth.status === 'user' && d === null);

  async function send(intent: Intent) {
    if (auth.status === 'guest') {
      onLoginPrompt(); // FR-AC-8: nothing is sent
      return;
    }
    if (d === null || inFlight.current || intent === current) return;
    inFlight.current = true;
    setBusy(intent);
    setError(null);
    const at = epoch.current;
    let sent: { body: string; key: string } | null = null;
    let request;
    if (intent === 'unlike') {
      request = api.DELETE('/api/v1/claims/{claim_id}/votes/like', { path: { claim_id: claimId } });
    } else {
      const body = isCredibility(intent)
        ? ({ kind: 'credibility', value: intent } as const)
        : ({ kind: 'like', value: intent } as const);
      const text = JSON.stringify(body);
      if (slot.current?.body !== text) slot.current = { body: text, key: crypto.randomUUID() };
      sent = slot.current;
      request = api.POST('/api/v1/claims/{claim_id}/votes', {
        path: { claim_id: claimId },
        headers: { 'Idempotency-Key': sent.key },
        body,
      });
    }
    const r = await request.catch(() => null);
    // Signed out, another account, or another claim meanwhile: this answer belongs to nobody on screen now.
    if (at !== epoch.current) return;
    inFlight.current = false;
    setBusy(null);
    if (!r) {
      setError({ code: 'NETWORK', message: NETWORK_MESSAGE });
      return;
    }
    if (r.error) {
      // LOGIN_REQUIRED: the session handler already shows the login prompt.
      if (r.error.code !== 'LOGIN_REQUIRED') setError(r.error);
      return;
    }
    if (sent !== null && slot.current === sent) slot.current = null;
    onVotes(r.data, isCredibility(intent));
  }

  const off = (intent: Intent, also = false) => waiting || (busy !== null && busy !== intent && !also);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
      {creator ? (
        <Typography.Text type="secondary">发起人不能给自己的说法投可信度票</Typography.Text>
      ) : (
        <div data-testid="credibility-vote" style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
          <Typography.Text strong>你觉得它是真的吗？</Typography.Text>
          <>
            <div style={ROW}>
              {CREDIBILITY_LEVELS.map(({ value, label }) => (
                <Button
                  key={value}
                  style={{ flex: '1 0 auto' }}
                  type={current === value ? 'primary' : 'default'}
                  aria-pressed={current === value}
                  loading={busy === value}
                  disabled={off(value)}
                  onClick={() => void send(value)}
                >
                  {label}
                </Button>
              ))}
            </div>
            {current && (
              <Typography.Text type="secondary">你投了：{CREDIBILITY_LABEL[current]}</Typography.Text>
            )}
          </>
        </div>
      )}
      <div data-testid="like-vote" style={ROW}>
        <Typography.Text strong style={{ flex: 1 }}>
          喜欢这篇内容吗？
        </Typography.Text>
        <Button
          type={liked ? 'primary' : 'default'}
          aria-pressed={liked}
          loading={busy === 'like' || (busy === 'unlike' && liked)}
          disabled={off('like', busy === 'unlike' && liked)}
          onClick={() => void send(liked ? 'unlike' : 'like')}
        >
          喜欢
        </Button>
        <Button
          type={disliked ? 'primary' : 'default'}
          aria-pressed={disliked}
          loading={busy === 'dislike' || (busy === 'unlike' && disliked)}
          disabled={off('dislike', busy === 'unlike' && disliked)}
          onClick={() => void send(disliked ? 'unlike' : 'dislike')}
        >
          不喜欢
        </Button>
      </div>
      {error && <Alert type="error" showIcon message={errorText(error)} />}
    </div>
  );
}
