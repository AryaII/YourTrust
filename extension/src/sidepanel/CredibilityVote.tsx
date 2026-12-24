import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Space, Typography } from 'antd';
import { NETWORK_MESSAGE, errorText, type Api, type UiError } from '../api/http';
import type { Credibility } from '../api/types';
import type { SessionState } from '../auth/session';
import { CREDIBILITY_LEVELS, CREDIBILITY_LABEL } from './labels';

type Mine =
  | { kind: 'unknown' } // guest, or the claim is still being read
  | { kind: 'hidden' } // no `vote` in allowed_actions, or the claim could not be read
  | { kind: 'creator' }
  | { kind: 'ok'; value: Credibility | null };

/**
 * 「你觉得它是真的吗？」 on an opened claim card (prototype `Main.dc.html`, CI-O-003): 可信, 部分可信, 不可信. No
 * vote numbers and no percentages, before or after the vote (FR-PL-2).
 *
 * A guest gets the login prompt (trigger `vote`, FR-AC-8) and nothing is sent. A signed-in user's current vote
 * and `allowed_actions` come from `getClaim`; the buttons are offered only when `vote` is allowed, and the creator
 * gets a note instead (a creator cannot cast a credibility vote, CI-B-003 (1)). A vote goes out with an
 * `Idempotency-Key` that is kept while the user retries the same value and replaced when another value is chosen
 * (one slot), so a retry after a lost answer is the same request and a change is never a replay. An answer that
 * comes back after a sign-out or an account switch is dropped. All buttons are disabled from the click until the answer, and clicking the value already chosen sends
 * nothing.
 */
export function CredibilityVote({
  api,
  claimId,
  auth,
  onLoginPrompt,
}: {
  api: Api;
  claimId: string;
  auth: SessionState;
  onLoginPrompt: () => void;
}) {
  const [mine, setMine] = useState<Mine>({ kind: 'unknown' });
  const [busy, setBusy] = useState<Credibility | null>(null);
  const [error, setError] = useState<UiError | null>(null);
  const inFlight = useRef(false);
  // One slot, as the website's `useIntentKey`: the key belongs to one value until that vote succeeds; another value
  // gets a new key. A per-value store would replay an old answer: 可信 applied but answer lost → 不可信 succeeds →
  // 可信 again with the first key returns the stored result and changes nothing (review finding 1).
  const slot = useRef<{ value: Credibility; key: string } | null>(null);
  // Bumped when the user or the claim changes; a late answer from before is dropped (review finding 2).
  const epoch = useRef(0);
  const userId = auth.status === 'user' ? auth.user.id : null;

  useEffect(() => {
    epoch.current += 1;
    inFlight.current = false;
    slot.current = null;
    setBusy(null);
    setMine({ kind: 'unknown' });
    setError(null);
    if (!userId) return;
    let live = true;
    api
      .GET('/api/v1/claims/{claim_id}', { path: { claim_id: claimId } })
      .then((r) => {
        if (!live) return;
        if (r.error) setMine({ kind: 'hidden' });
        else if (r.data.creator.id === userId) setMine({ kind: 'creator' });
        else if (!(r.data.allowed_actions ?? []).includes('vote')) setMine({ kind: 'hidden' });
        else setMine({ kind: 'ok', value: r.data.my_votes?.credibility ?? null });
      })
      .catch(() => {
        if (live) setMine({ kind: 'hidden' });
      });
    return () => {
      live = false;
    };
  }, [api, claimId, userId]);

  if (mine.kind === 'hidden') return null;
  if (mine.kind === 'creator')
    return <Typography.Text type="secondary">发起人不能给自己的说法投可信度票</Typography.Text>;

  const current = mine.kind === 'ok' ? mine.value : null;
  // While the session is restored, or the claim is read, nobody knows the current vote yet.
  const waiting = auth.status === 'loading' || (auth.status === 'user' && mine.kind !== 'ok');

  async function vote(value: Credibility) {
    if (auth.status === 'guest') {
      onLoginPrompt(); // FR-AC-8: nothing is sent
      return;
    }
    if (mine.kind !== 'ok' || inFlight.current || value === current) return;
    inFlight.current = true;
    setBusy(value);
    setError(null);
    if (slot.current?.value !== value) slot.current = { value, key: crypto.randomUUID() };
    const sent = slot.current;
    const at = epoch.current;
    const r = await api
      .POST('/api/v1/claims/{claim_id}/votes', {
        path: { claim_id: claimId },
        headers: { 'Idempotency-Key': sent.key },
        body: { kind: 'credibility', value },
      })
      .catch(() => null);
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
    if (slot.current === sent) slot.current = null;
    setMine({ kind: 'ok', value: r.data.credibility ?? null });
  }

  return (
    <Space direction="vertical" size={4} style={{ width: '100%' }} data-testid="credibility-vote">
      <Typography.Text strong>你觉得它是真的吗？</Typography.Text>
      <Space wrap size={8}>
        {CREDIBILITY_LEVELS.map(({ value, label }) => (
          <Button
            key={value}
            type={current === value ? 'primary' : 'default'}
            aria-pressed={current === value}
            loading={busy === value}
            disabled={waiting || (busy !== null && busy !== value)}
            onClick={() => void vote(value)}
          >
            {label}
          </Button>
        ))}
      </Space>
      {current && <Typography.Text type="secondary">你投了：{CREDIBILITY_LABEL[current]}</Typography.Text>}
      {error && <Alert type="error" showIcon message={errorText(error)} />}
    </Space>
  );
}
